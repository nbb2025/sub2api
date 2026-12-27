//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func persistentTestAccount(id int64, baseURL string) Account {
	return Account{
		ID: id, Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"api_key": "fixture-only", "base_url": baseURL},
		Extra:       map[string]any{"openai_responses_supported": true},
	}
}

func persistentTestKey() *APIKey {
	group := &Group{ID: 123, Platform: PlatformOpenAI, Status: StatusActive}
	return &APIKey{Status: StatusActive, Group: group, GroupID: &group.ID}
}

func TestOpenAIPersistentCataloguePolicy(t *testing.T) {
	const model = persistentAstraModel
	official := func() Account { return persistentTestAccount(1, "https://api.openai.com/v1") }
	for _, tc := range []struct {
		name   string
		change func(*APIKey, *Account)
		want   bool
	}{
		{"official", func(*APIKey, *Account) {}, true},
		{"default official", func(_ *APIKey, a *Account) { delete(a.Credentials, "base_url") }, true},
		{"proxy without evidence", func(_ *APIKey, a *Account) { a.Credentials["base_url"] = "https://api.openai.com.example/v1" }, false},
		{"untrusted path", func(_ *APIKey, a *Account) { a.Credentials["base_url"] = "https://api.openai.com/custom/v1" }, false},
		{"non TLS", func(_ *APIKey, a *Account) { a.Credentials["base_url"] = "http://api.openai.com/v1" }, false},
		{"subscription", func(_ *APIKey, a *Account) { a.Type = AccountTypeOAuth }, false},
		{"missing credential", func(_ *APIKey, a *Account) { delete(a.Credentials, "api_key") }, false},
		{"hydrated policy", func(k *APIKey, a *Account) { a.Groups = []*Group{{ID: k.Group.ID, RequireOAuthOnly: true}} }, false},
		{"shadow", func(_ *APIKey, a *Account) { a.ParentAccountID = &a.ID }, false},
		{"chat bridge", func(_ *APIKey, a *Account) { a.Extra["openai_responses_mode"] = "force_chat_completions" }, false},
		{"negative probe", func(_ *APIKey, a *Account) {
			a.Extra["openai_responses_supported"] = false
			a.Extra["openai_responses_mode"] = "force_responses"
		}, false},
		{"no text", func(_ *APIKey, a *Account) {
			a.Credentials[openAIEndpointCapabilitiesCredentialKey] = []any{"embeddings"}
		}, false},
		{"mapped away", func(_ *APIKey, a *Account) { a.Credentials["model_mapping"] = map[string]any{model: "gpt-6.2-astra"} }, false},
		{"passthrough ignores stale target", func(_ *APIKey, a *Account) {
			a.Credentials["model_mapping"] = map[string]any{model: "other"}
			a.Extra["openai_passthrough"] = true
		}, true},
		{"narrower reasoning metadata", func(_ *APIKey, a *Account) {
			no := false
			a.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{model: {Reasoning: &no}}})
		}, false},
		{"CLI effort is insufficient", func(_ *APIKey, a *Account) {
			a.Credentials["base_url"] = "https://relay.example"
			a.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{model: {SupportedReasoningLevels: []string{"persistent", "disabled"}}}})
		}, false},
		{"cap max", func(k *APIKey, _ *Account) { k.Group.MaxReasoningEffort = "max" }, false},
		{"cap deny", func(k *APIKey, _ *Account) {
			k.Group.MaxReasoningEffort = "high"
			k.Group.MaxReasoningEffortOverLimit = "deny"
		}, false},
		{"subscription only", func(k *APIKey, _ *Account) { k.Group.RequireOAuthOnly = true }, false},
		{"needs privacy", func(k *APIKey, _ *Account) { k.Group.RequirePrivacySet = true }, false},
		{"allowlist", func(k *APIKey, _ *Account) {
			k.Group.ModelAllowlist = GroupModelAllowlist{Enabled: true, Models: []string{"other"}}
		}, false},
		{"wrong group", func(k *APIKey, _ *Account) { id := int64(66); k.GroupID = &id }, false},
		{"disabled", func(k *APIKey, _ *Account) { k.Status = StatusAPIKeyDisabled }, false},
		{"expired", func(k *APIKey, _ *Account) { stamp := time.Now().Add(-time.Hour); k.ExpiresAt = &stamp }, false},
		{"quota exhausted", func(k *APIKey, _ *Account) { k.Quota, k.QuotaUsed = 1, 1 }, false},
		{"different platform", func(k *APIKey, _ *Account) { k.Group.Platform = PlatformComposite }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key, account := persistentTestKey(), official()
			tc.change(key, &account)
			s := &GatewayService{accountRepo: &countingCodexModelsAccountRepo{accounts: []Account{account}}}
			got := s.OpenAIPersistentModels(t.Context(), key, []string{model, "gpt-6.2-astra", "gpt-6.3-astra-preview", "gpt-6.3-astra-max"})
			require.Equal(t, tc.want, got[model])
			delete(got, model)
			require.Empty(t, got)
		})
	}
}

func TestOpenAIPersistentIntersectsWholePoolAfterChannelAndAccountMapping(t *testing.T) {
	key := persistentTestKey()
	key.Group.ModelRoutingEnabled = true
	key.Group.ModelRouting = map[string][]int64{"public": {1}}
	official := persistentTestAccount(1, "https://api.openai.com")
	official.Credentials["model_mapping"] = map[string]any{"route-*": persistentAstraModel}
	channel := Channel{ID: 4, Status: StatusActive, GroupIDs: []int64{key.Group.ID},
		ModelMapping:   map[string]map[string]string{PlatformOpenAI: {"public": "route-a"}},
		RestrictModels: true, BillingModelSource: BillingModelSourceUpstream,
		ModelPricing: []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{persistentAstraModel}}},
	}
	repo := &countingCodexModelsAccountRepo{accounts: []Account{official}}
	s := &GatewayService{accountRepo: repo}
	read := func() bool {
		s.channelService = newTestChannelService(makeStandardRepo(channel, map[int64]string{key.Group.ID: PlatformOpenAI}))
		return s.OpenAIPersistentModels(t.Context(), key, []string{"public"})["public"]
	}
	require.True(t, read())
	require.Equal(t, key.GroupID, repo.groupID)
	require.Equal(t, []string{PlatformOpenAI}, repo.platforms)
	channel.ModelPricing[0].Models = []string{"other"}
	require.False(t, read(), "upstream pricing restriction")
	channel.ModelPricing[0].Models = []string{persistentAstraModel}
	relay := persistentTestAccount(2, "https://relay.example")
	relay.Credentials["model_mapping"] = map[string]any{"route-a": persistentAstraModel}
	cooldown := time.Now().Add(time.Hour)
	relay.RateLimitResetAt = &cooldown
	repo.accounts = append(repo.accounts, relay)
	require.False(t, read(), "temporary cooldown and preference must not remove failover")
	repo.accounts[1].Schedulable = false
	require.True(t, read(), "persistently disabled account cannot take traffic")
	repo.accounts[1].Schedulable = true
	repo.accounts[1].Credentials["model_mapping"] = map[string]any{"other": persistentAstraModel}
	require.True(t, read(), "different model")
	repo.accounts[1].Credentials["model_mapping"] = map[string]any{"route-a": "other"}
	channel.RestrictModels = false
	require.False(t, read(), "conflicting target")
	repo.accounts = repo.accounts[:1]
	repo.groupID = nil // The recorder only assigns this field on scoped lookups.
	s.cfg = &config.Config{RunMode: config.RunModeSimple}
	require.True(t, read())
	require.Nil(t, repo.groupID)
	require.True(t, repo.includeGrouped)
	repo.availabilityErr = errors.New("cannot confirm whole pool")
	require.False(t, read())
}

func TestOpenAIPersistentPinnedListVetoAndETag(t *testing.T) {
	key := persistentTestKey()
	a := persistentTestAccount(1, "https://api.openai.com")
	key.Group.CodexModelsManifestConfig = GroupCodexModelsManifestConfig{Enabled: true, AccountIDs: []int64{a.ID}}
	calls := 0
	s := newCodexModelsAPIKeyTestService(&codexModelsHTTPUpstreamStub{do: func(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
		calls++
		return ordinaryModelsUpstreamResponse(`{"data":[{"id":"gpt-6.3-astra","supports_persistent":true,"tag":"keep"},{"id":"other","supports_persistent":true}]}`), nil
	}})
	candidates := map[int64][]Account{key.Group.ID: {a}}
	s.accountRepo = splitCodexModelsAccountRepo{all: candidates, catalog: candidates}
	fetch := func(etag string) *OpenAIModelsResponse {
		r, _, err := s.FetchPinnedOpenAIModelsListForKey(t.Context(), key, 1, etag)
		require.NoError(t, err)
		return r
	}
	yes := fetch("")
	require.True(t, gjson.GetBytes(yes.Body, "data.0.supports_persistent").Bool())
	require.False(t, gjson.GetBytes(yes.Body, "data.1.supports_persistent").Exists())
	require.True(t, fetch(yes.ETag).NotModified)
	key.Group.MaxReasoningEffort = "max"
	no := fetch(yes.ETag)
	require.False(t, no.NotModified)
	require.NotEqual(t, yes.ETag, no.ETag)
	require.NotContains(t, string(no.Body), "supports_persistent")
	require.Equal(t, "keep", gjson.GetBytes(no.Body, "data.0.tag").String())
	key.Group.MaxReasoningEffort = ""
	candidates[key.Group.ID] = append(candidates[key.Group.ID], persistentTestAccount(2, "https://other.example"))
	require.NotContains(t, string(fetch("").Body), "supports_persistent")
	require.Equal(t, 1, calls, "no additional upstream capability request")
}

func TestOpenAIPersistentWirePreservesOnlyRequestedMode(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			req := map[string]any{"model": "public", "input": "hello", "store": false}
			if enabled {
				req["tools"] = []any{map[string]string{"type": "clock"}}
				req["reasoning"] = map[string]any{"experimental": map[string]any{"persistent": map[string]string{"deadline": "24h"}}}
			}
			body, err := json.Marshal(req)
			require.NoError(t, err)
			up := &httpUpstreamRecorder{resp: ordinaryModelsUpstreamResponse(`{"id":"resp_fixture","model":"gpt-6.3-astra","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)}
			up.resp.Header.Set("Content-Type", "application/json")
			s := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: up}
			account := rawGPT56ResponsesAPIKeyAccount("public", persistentAstraModel)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(body)))
			SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
			result, err := s.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.Len(t, up.requests, 1)
			require.Equal(t, persistentAstraModel, gjson.GetBytes(up.lastBody, "model").String())
			require.False(t, gjson.GetBytes(up.lastBody, "reasoning.effort").Exists())
			if enabled {
				require.Equal(t, "clock", gjson.GetBytes(up.lastBody, "tools.0.type").String())
				require.Equal(t, "24h", gjson.GetBytes(up.lastBody, "reasoning.experimental.persistent.deadline").String())
				require.NotNil(t, result.ReasoningEffort)
				require.Equal(t, ReasoningEffortPersistent, *result.ReasoningEffort)
			} else {
				require.False(t, gjson.GetBytes(up.lastBody, "reasoning.experimental.persistent").Exists())
				require.False(t, gjson.GetBytes(up.lastBody, "tools").Exists())
			}
		})
	}
}
