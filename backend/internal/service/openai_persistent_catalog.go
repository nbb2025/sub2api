package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
)

const (
	persistentAstraModel         = "gpt-6.3-astra"
	OpenAIResponsesModesExtraKey = "openai_responses_modes"
	// RelayHub verification is time limited. Do not keep advertising an old
	// observation indefinitely when the administrator stops refreshing it.
	responsesModesTTL = 24 * time.Hour
)

// OpenAIResponsesModes reports only the public Responses wire contract.
// Neither Codex's disabled effort nor a model's effort list is evidence.
type OpenAIResponsesModes struct {
	Model      string    `json:"model"`
	Verified   bool      `json:"verified"`
	Persistent bool      `json:"persistent"`
	ObservedAt time.Time `json:"observed_at"`
}

type responsesModesObservation struct {
	OpenAIResponsesModes
	Scope   string `json:"scope"`
	Version string `json:"version,omitempty"`
}

// Bind an observation to this account and its saved upstream routing. The
// identity is used only in memory. Keep the private scope out of API responses.
func responsesModesScope(account *Account) string {
	identity := upstreamBillingProbeIdentity(account)
	identity["id"] = account.ID
	identity["model_mapping"] = account.GetModelMapping()
	identity["passthrough"] = account.IsOpenAIPassthroughEnabled()
	identity["passthrough_filter"] = account.IsOpenAIPassthroughModelFilterEnabled()
	identity["protocol"] = account.GetCredential("api_protocol")
	identity["endpoint_capabilities"] = account.Credentials[openAIEndpointCapabilitiesCredentialKey]
	identity["responses_mode"] = account.Extra[openai_compat.ExtraKeyResponsesMode]
	identity["responses_supported"] = account.Extra[openai_compat.ExtraKeyResponsesSupported]
	data, err := json.Marshal(identity)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Only the public API documents experimental.persistent + the hosted clock.
// https://developers.openai.com/api/docs/guides/persistent-reasoning
func officialPersistentEndpoint(account *Account) bool {
	endpoint, err := url.Parse(account.GetOpenAIBaseURL())
	if err != nil || endpoint.Scheme != "https" || !strings.EqualFold(endpoint.Hostname(), "api.openai.com") ||
		(endpoint.Port() != "" && endpoint.Port() != "443") || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return false
	}
	path := strings.TrimRight(endpoint.EscapedPath(), "/")
	return path == "" || path == "/v1"
}

func nativePersistentAccount(account *Account) bool {
	return account != nil && account.IsOpenAIApiKey() && !account.IsShadow() && strings.TrimSpace(account.GetOpenAIProtocolAPIKey()) != "" &&
		account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityResponses) &&
		account.Extra[openai_compat.ExtraKeyResponsesSupported] != false &&
		resolveUpstreamProtocol(account, APIProtocolResponses, persistentAstraModel, nil) == APIProtocolResponses
}

func accountSupportsPersistent(account *Account, now time.Time) bool {
	if !nativePersistentAccount(account) {
		return false
	}
	official := officialPersistentEndpoint(account)
	raw, ok := account.Extra[OpenAIResponsesModesExtraKey]
	if !official && !ok {
		return false
	}
	if metadata, ok := account.GetUpstreamModelMetadata(persistentAstraModel); ok && metadata.Reasoning != nil && !*metadata.Reasoning {
		return false
	}
	if official {
		return true
	}
	body, err := json.Marshal(raw)
	var observation responsesModesObservation
	if err != nil || json.Unmarshal(body, &observation) != nil || observation.Model != persistentAstraModel ||
		!observation.Verified || !observation.Persistent || observation.ObservedAt.After(now) ||
		now.Sub(observation.ObservedAt) >= responsesModesTTL {
		return false
	}
	return observation.Scope != "" && observation.Scope == responsesModesScope(account)
}

// OpenAIPersistentModels is a read-only catalogue projection. The scheduler
// can fail over to accounts outside discovery pins and routing preferences, so
// every eligible route must preserve the same public protocol.
func (s *GatewayService) OpenAIPersistentModels(ctx context.Context, key *APIKey, ids []string) map[string]bool {
	if s == nil {
		return nil
	}
	return persistentModelsForKey(ctx, key, ids, s.accountRepo, s.channelService, s.cfg.UsesSharedSimpleModePool())
}

func persistentModelsForKey(ctx context.Context, key *APIKey, ids []string, repo AccountRepository, channels *ChannelService, shared bool) map[string]bool {
	if len(ids) == 0 || repo == nil || key == nil || key.Group == nil || key.GroupID == nil || *key.GroupID != key.Group.ID ||
		!key.IsActive() || key.IsExpired() || key.IsQuotaExhausted() {
		return nil
	}
	group := key.Group
	if group.ID <= 0 || group.Platform != PlatformOpenAI || !group.IsActive() || group.RequireOAuthOnly || strings.TrimSpace(group.MaxReasoningEffort) != "" {
		return nil
	}
	var channel *channelLookup
	var err error
	if channels != nil {
		channel, err = channels.lookupGroupChannel(ctx, group.ID)
		if err != nil {
			return nil
		}
	}
	groupID := key.GroupID
	if shared {
		groupID = nil
	}
	// A temporary cooldown must never make an incompatible pool appear safe.
	// One local lookup per list, never a probe, registry lookup or upstream GET.
	accounts, err := repo.ListModelAvailabilityCandidates(ctx, groupID, []string{PlatformOpenAI}, shared)
	if err != nil || len(accounts) == 0 {
		return nil
	}
	return persistentModelsForAccounts(ctx, group, ids, accounts, channel)
}

func persistentModelsForAccounts(ctx context.Context, group *Group, ids []string, accounts []Account, channel *channelLookup) map[string]bool {
	now := time.Now()
	supported := make(map[string]bool)
	checked := make(map[int]bool)
	// Some authentication projections omit the binding-only OAuth policy.
	// An explicit restriction on the hydrated group is also authoritative.
	for i := range accounts {
		for _, bound := range accounts[i].Groups {
			if bound != nil && bound.ID == group.ID && (bound.RequireOAuthOnly || strings.TrimSpace(bound.MaxReasoningEffort) != "") {
				return nil
			}
		}
		accounts[i].PrepareSharedSnapshot()
	}
	for _, id := range ids {
		if id == "" || strings.Contains(id, "*") || !group.ModelAllowlist.Allows(id) || canonicalReasoningEffortFromModelSuffix(id) != "" {
			continue
		}
		forward := id
		if channel != nil {
			if !allowsChannelListingModel(channel, group.ID, PlatformOpenAI, id) {
				continue
			}
			forward = resolveMappingForPlatform(channel, group.ID, PlatformOpenAI, id).MappedModel
		}
		available := false
		for i := range accounts {
			account := &accounts[i]
			if !account.IsOpenAI() || !isPinnedCodexModelsAccountUsable(account) ||
				(group.RequirePrivacySet && !account.IsPrivacySet()) ||
				!account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityChatCompletions) ||
				!supportsOpenAIRequestModel(account, forward, false) {
				continue
			}
			target := resolveOpenAIAccountUpstreamModelForRequest(account, forward, false)
			if channel != nil && channel.channel.BillingModelSource == BillingModelSourceUpstream &&
				checkRestrictedForPlatform(channel, group.ID, PlatformOpenAI, target) {
				continue
			}
			if target != persistentAstraModel {
				available = false
				break
			}
			if _, ok := checked[i]; !ok {
				checked[i] = accountSupportsPersistent(account, now)
			}
			if !checked[i] {
				available = false
				break
			}
			available = available || isOpenAICompatibleAccountEligibleForRequest(ctx, account, PlatformOpenAI, forward, false, OpenAIEndpointCapabilityResponses)
		}
		if available {
			supported[id] = true
		}
	}
	return supported
}
