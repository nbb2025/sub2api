//go:build unit

package service

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOpenAIPersistentSyncStrictEvidence(t *testing.T) {
	const id = `"id":"gpt-6.3-astra"`
	version := `"responses_modes_version":"` + strings.Repeat("af", 32) + `",`
	for _, tc := range []struct {
		name, envelope, fields string
		want                   bool
	}{
		{"verified relay", version, id + `,"responses_modes":{"verified":true,"persistent":true,"codex_persistent":false}`, true},
		{"codex only", version, id + `,"responses_modes":{"verified":true,"persistent":false,"codex_persistent":true}`, false},
		{"unverified", version, id + `,"responses_modes":{"verified":false,"persistent":true},"supports_persistent":true`, false},
		{"no version", "", id + `,"responses_modes":{"verified":true,"persistent":true}`, false},
		{"invalid version", `"responses_modes_version":"invalid",`, id + `,"responses_modes":{"verified":true,"persistent":true}`, false},
		{"missing mode", version, id + `,"supports_persistent":true`, false},
		{"string is not a boolean", version, id + `,"responses_modes":{"verified":true,"persistent":"true"}`, false},
		{"direct contract", "", id + `,"supports_persistent":true`, true},
		{"direct unverified", "", id + `,"supports_persistent":true,"verified":false`, false},
		{"direct denial", "", id + `,"supports_persistent":false`, false},
		{"conflicting denial", version, id + `,"responses_modes":{"verified":true,"persistent":true},"supports_persistent":false`, false},
		{"wrong shape", "", id + `,"supports_persistent":1`, false},
		{"reasoning blocked", "", id + `,"supports_persistent":true,"reasoning":false`, false},
		{"explicit unsupported thinking", "", id + `,"supports_persistent":true,"supports_thinking":false`, false},
		{"Codex metadata", "", id + `,"supported_reasoning_levels":["persistent","disabled"]`, false},
		{"unrelated", "", `"id":"gpt-6.2-astra","supports_persistent":true`, false},
		{"duplicate", "", id + `,"supports_persistent":true},{` + id + `,"supports_persistent":false`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{` + tc.envelope + `"data":[{` + tc.fields + `}]}`
			observed := parseResponsesModesObservation([]byte(body), time.Now())
			require.Equal(t, tc.want, observed.Verified && observed.Persistent)
		})
	}
}

func TestOpenAIPersistentSyncIsScopedRevocableAndMetadataOnly(t *testing.T) {
	account := persistentTestAccount(10, "https://relay.example/v1")
	account.Credentials["model_mapping"] = map[string]any{"alias": persistentAstraModel}
	account.Credentials[credKeyHeaderOverrideEnabled] = true
	account.Credentials[credKeyHeaderOverrides] = map[string]any{"x-forwarded-route": "fixture-route"}
	repo := &upstreamModelMetadataRepoStub{}
	version := strings.Repeat("84", 32)
	verified := `{"responses_modes_version":"` + version + `","data":[{"id":"gpt-6.3-astra","owned_by":"relay-hub","responses_modes":{"verified":true,"exact_efforts":[],"multi_agent_efforts":[],"persistent":true,"codex_persistent":false}}]}`
	up := &httpUpstreamRecorder{responses: []*http.Response{ordinaryModelsUpstreamResponse(verified), ordinaryModelsUpstreamResponse(strings.Replace(verified, `"verified":true`, `"verified":false`, 1))}}
	s := &AccountTestService{accountRepo: repo, httpUpstream: up, cfg: upstreamModelSyncTestConfig()}
	sync := func(expected bool) responsesModesObservation {
		result, err := s.SyncOpenAIResponsesModes(t.Context(), &account)
		require.NoError(t, err)
		require.Empty(t, result.Models)
		require.Empty(t, result.Metadata)
		require.Equal(t, expected, result.ResponsesModes.Persistent)
		require.Equal(t, account.ID, repo.accountID)
		require.Len(t, repo.updates, 1, "never replace existing metadata, pricing or whitelist")
		snapshot := repo.updates[OpenAIResponsesModesExtraKey].(responsesModesObservation)
		require.NotEmpty(t, snapshot.Scope)
		require.Equal(t, version, snapshot.Version)
		encoded, err := json.Marshal(result)
		require.NoError(t, err)
		require.NotContains(t, string(encoded), snapshot.Scope)
		require.NotContains(t, string(encoded), snapshot.Version)
		persisted, err := json.Marshal(snapshot)
		require.NoError(t, err)
		for _, private := range []string{"fixture-only", "fixture-route", "relay.example", "alias", "authorization"} {
			require.NotContains(t, string(persisted), private)
		}
		var stored map[string]any
		require.NoError(t, json.Unmarshal(persisted, &stored))
		account.Extra[OpenAIResponsesModesExtraKey] = stored
		return snapshot
	}
	require.False(t, accountSupportsPersistent(&account, time.Now()))
	snapshot := sync(true)
	require.Len(t, up.requests, 1)
	require.Equal(t, http.MethodGet, up.requests[0].Method)
	require.Equal(t, "https://relay.example/v1/models?include=responses_modes", up.requests[0].URL.String())
	require.True(t, accountSupportsPersistent(&account, time.Now()))
	require.False(t, accountSupportsPersistent(&account, snapshot.ObservedAt.Add(responsesModesTTL)))
	require.False(t, accountSupportsPersistent(&account, snapshot.ObservedAt.Add(-time.Second)))
	for _, field := range []string{"api_key", "base_url", "model_mapping", credKeyHeaderOverrides} {
		old := account.Credentials[field]
		account.Credentials[field] = "changed"
		require.False(t, accountSupportsPersistent(&account, time.Now()), field)
		account.Credentials[field] = old
	}
	account.ID++
	require.False(t, accountSupportsPersistent(&account, time.Now()))
	account.ID--
	account.Extra["openai_passthrough"] = true
	require.False(t, accountSupportsPersistent(&account, time.Now()))
	delete(account.Extra, "openai_passthrough")
	require.True(t, accountSupportsPersistent(&account, time.Now()))
	sync(false)
	require.False(t, accountSupportsPersistent(&account, time.Now()))
	require.Len(t, up.requests, 2)
}

func TestOpenAIPersistentSyncSkipsInapplicableUpstreams(t *testing.T) {
	up := &httpUpstreamRecorder{}
	repo := &upstreamModelMetadataRepoStub{}
	s := &AccountTestService{accountRepo: repo, httpUpstream: up, cfg: upstreamModelSyncTestConfig()}
	for _, change := range []func(*Account){
		func(a *Account) { a.Credentials["base_url"] = "https://api.openai.com" },
		func(a *Account) { a.Type = AccountTypeOAuth },
		func(a *Account) { a.Extra["openai_responses_mode"] = "force_chat_completions" },
		func(a *Account) { a.Platform = PlatformAnthropic },
		func(a *Account) { a.ID = 0 },
	} {
		a := persistentTestAccount(1, "https://relay.example")
		change(&a)
		_, err := s.SyncOpenAIResponsesModes(t.Context(), &a)
		require.Error(t, err)
	}
	require.Empty(t, up.requests)
	require.Empty(t, repo.updates)
}

func TestOpenAIPersistentObservationCannotBeSetByAccountForm(t *testing.T) {
	a := persistentTestAccount(5, "https://relay.example")
	a.Extra[OpenAIResponsesModesExtraKey] = "from database"
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{a.ID: &a}}
	s := &adminServiceImpl{accountRepo: repo}
	updated, err := s.UpdateAccount(t.Context(), a.ID, &UpdateAccountInput{Extra: map[string]any{OpenAIResponsesModesExtraKey: "stale form"}})
	require.NoError(t, err)
	require.Equal(t, "from database", updated.Extra[OpenAIResponsesModesExtraKey])
	duplicate, err := duplicateAccountExtra(updated.Extra)
	require.NoError(t, err)
	require.NotContains(t, duplicate, OpenAIResponsesModesExtraKey)
	updated, err = s.UpdateAccount(t.Context(), a.ID, &UpdateAccountInput{Credentials: map[string]any{"api_key": "replacement", "base_url": "https://relay.example"}})
	require.NoError(t, err)
	require.NotContains(t, updated.Extra, OpenAIResponsesModesExtraKey)
	require.NoError(t, s.UpdateAccountExtra(t.Context(), a.ID, map[string]any{OpenAIResponsesModesExtraKey: "injected", "other": 1}))
	require.NotContains(t, repo.accounts[a.ID].Extra, OpenAIResponsesModesExtraKey)
}
