package service

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
)

// SyncOpenAIResponsesModes is an explicit, capability-only variant of model
// sync for compatible API-key gateways. It never updates model membership,
// pricing or registry metadata. Private discovery results stay account-local.
func (s *AccountTestService) SyncOpenAIResponsesModes(ctx context.Context, account *Account) (*UpstreamModelCatalog, error) {
	if s == nil || s.accountRepo == nil || s.httpUpstream == nil {
		return nil, newUpstreamModelSyncConfigError("Account test service is not configured", nil)
	}
	if !nativePersistentAccount(account) || account.ID <= 0 || isOfficialOpenAIModelsBaseURL(account.GetOpenAIBaseURL()) {
		return nil, newUpstreamModelSyncUnsupportedError("Requires a saved third-party OpenAI API key account using Responses", nil)
	}
	req, err := s.buildOpenAIUpstreamModelsRequest(WithHTTPUpstreamRedirectsDisabled(ctx), account)
	if err != nil {
		return nil, err
	}
	query := req.URL.Query()
	query.Set("include", "responses_modes")
	req.URL.RawQuery = query.Encode()
	now := time.Now().UTC()
	body, err := s.readUpstreamModelsResponse(req, account)
	if err != nil {
		return nil, err
	}
	observation := parseResponsesModesObservation(body, now)
	observation.Scope = responsesModesScope(account)
	if observation.Scope == "" {
		return nil, newUpstreamModelSyncConfigError("Unable to identify the saved upstream", nil)
	}
	// An explicit negative, missing Astra entry, malformed declaration or
	// unverified result replaces any previous positive, even without a complete
	// context-window/effort snapshot.
	updates := map[string]any{OpenAIResponsesModesExtraKey: observation}
	if err := s.accountRepo.UpdateExtra(ctx, account.ID, updates); err != nil {
		return nil, newUpstreamModelSyncInternalError("Failed to save Responses capabilities", err)
	}
	return &UpstreamModelCatalog{Models: []string{}, ResponsesModes: &observation.OpenAIResponsesModes}, nil
}

func parseResponsesModesObservation(body []byte, now time.Time) responsesModesObservation {
	result := responsesModesObservation{OpenAIResponsesModes: OpenAIResponsesModes{Model: persistentAstraModel, ObservedAt: now}}
	envelope, entries, err := modelCatalogEntries(body, "data")
	if err != nil {
		return result
	}
	version, versioned := envelope["responses_modes_version"]
	if versioned {
		var value string
		if json.Unmarshal(version, &value) != nil || len(value) != 64 || strings.ToLower(value) != value {
			return result
		}
		if _, err := hex.DecodeString(value); err != nil {
			return result
		}
		result.Version = value
	}
	var selected map[string]json.RawMessage
	for _, raw := range entries {
		var entry map[string]json.RawMessage
		var id string
		if json.Unmarshal(raw, &entry) != nil || json.Unmarshal(entry["id"], &id) != nil || id != persistentAstraModel {
			continue
		}
		if selected != nil {
			return result
		}
		selected = entry
	}
	if selected == nil || string(selected["reasoning"]) == "false" || string(selected["supports_thinking"]) == "false" {
		return result
	}
	if verified, present := selected["verified"]; present && string(verified) != "true" {
		return result
	}
	direct, declared := selected["supports_persistent"]
	modes, nested := selected["responses_modes"]
	if nested || versioned {
		// RelayHub's public and Codex modes are independently verified.
		// A bare flag must never override an unverified versioned response.
		var capabilities map[string]json.RawMessage
		if !versioned || json.Unmarshal(modes, &capabilities) != nil || string(capabilities["verified"]) != "true" {
			return result
		}
		result.Verified = true
		result.Persistent = string(capabilities["persistent"]) == "true" && (!declared || string(direct) == "true")
		return result
	}
	result.Verified = string(direct) == "true" || string(direct) == "false"
	result.Persistent = string(direct) == "true"
	return result
}
