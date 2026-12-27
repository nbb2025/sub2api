package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestThinkingCatalogCodexLevels(t *testing.T) {
	const pro = `["medium","high","xhigh"]`
	const claude = `["low","medium","high","xhigh","max"]`
	for _, tc := range []struct{ model, levels, defaultLevel string }{
		{"gpt-5.5-pro", pro, "high"},
		{"gpt-5.5-pro-2026-04-23", pro, "high"},
		{"openai/gpt-5.5-pro", pro, "high"},
		{"gpt-5.5", `["low","medium","high","xhigh"]`, "medium"},
		{"claude-sonnet-5-6", claude, "medium"},
		{"claude-opus-5-6", claude, "medium"},
	} {
		t.Run(tc.model, func(t *testing.T) {
			body, err := BuildCodexModelsManifest([]string{tc.model})
			require.NoError(t, err)
			model := gjson.GetBytes(body, "models.0")
			require.Equal(t, tc.levels, model.Get("supported_reasoning_levels.#.effort").Raw)
			require.Equal(t, tc.defaultLevel, model.Get("default_reasoning_level").String())
		})
	}
	require.Nil(t, CatalogThinkingLevels("gpt-5.5-pro-test", nil))
	require.Nil(t, CatalogThinkingLevels("claude-sonnet-5-60", nil))
}

func TestThinkingCatalogHonorsGroupAndAccount(t *testing.T) {
	group := &Group{Platform: PlatformOpenAI, MaxReasoningEffort: "high", ReasoningEffortMappings: []ReasoningEffortMapping{
		{From: "high", To: "deny", MatchType: "exact", Model: "gpt-5.5-pro"},
	}}
	require.Equal(t, []string{"medium"}, CatalogThinkingLevels("gpt-5.5-pro", group))
	require.Equal(t, []string{"medium", "high"}, CatalogThinkingLevels("gpt-5.5-pro-2026-04-23", group))
	body, err := buildCodexModelsManifestForAccounts(PlatformOpenAI, []string{"gpt-5.5-pro"}, nil, group, nil, true)
	require.NoError(t, err)
	require.Equal(t, `["medium"]`, gjson.GetBytes(body, "models.0.supported_reasoning_levels.#.effort").Raw)
	require.Equal(t, "medium", gjson.GetBytes(body, "models.0.default_reasoning_level").String())

	raw := []byte(`{"models":[{"slug":"gpt-5.5-pro","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium","extra":42},{"effort":"xhigh"}],"default_reasoning_level":"low","unknown":"kept","base_instructions":"private"}]}`)
	ordinary, err := standardOpenAIModelsBody(raw, true)
	require.NoError(t, err)
	require.Equal(t, `["medium","xhigh"]`, gjson.GetBytes(ordinary, "data.0.thinking_levels").Raw)
	require.NotContains(t, string(ordinary), "private")
	filtered, changed, err := filterPublicOpenAIModelsBody(raw, nil, group, true)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, `["medium"]`, gjson.GetBytes(filtered, "models.0.supported_reasoning_levels.#.effort").Raw)
	require.Equal(t, int64(42), gjson.GetBytes(filtered, "models.0.supported_reasoning_levels.0.extra").Int())
	require.Equal(t, "kept", gjson.GetBytes(filtered, "models.0.unknown").String())
	require.Equal(t, "medium", gjson.GetBytes(filtered, "models.0.default_reasoning_level").String())
	require.Equal(t, "low", gjson.GetBytes(raw, "models.0.default_reasoning_level").String())
	again, changed, err := filterPublicOpenAIModelsBody(filtered, nil, group, true)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, filtered, again)
}

func TestThinkingCatalogExplicitNegativeAndNarrowerMetadata(t *testing.T) {
	for _, tc := range []struct{ metadata, want string }{
		{`{"thinking_levels":[]}`, `[]`},
		{`{"reasoning":false}`, `[]`},
		{`{"supports_thinking":false}`, `[]`},
		{`{"supported_reasoning_levels":["low","xhigh"],"thinking_levels":["high","xhigh","max"]}`, `["xhigh"]`},
	} {
		var entry map[string]json.RawMessage
		require.NoError(t, json.Unmarshal([]byte(tc.metadata), &entry))
		levels, err := json.Marshal(upstreamThinkingLevels("gpt-5.5-pro", entry))
		require.NoError(t, err)
		require.JSONEq(t, tc.want, string(levels))
		entry["id"] = json.RawMessage(`"gpt-5.5-pro"`)
		body, err := json.Marshal(map[string]any{"data": []any{entry}})
		require.NoError(t, err)
		converted := convertOpenAIModelListToCodexManifest(body)
		require.JSONEq(t, tc.want, gjson.GetBytes(converted, "models.0.supported_reasoning_levels.#.effort").Raw)
	}
}
func TestThinkingCatalogGPTProFixedLevels(t *testing.T) {
	const pro = `["medium","high","xhigh"]`
	for _, tc := range []struct{ id, levels, fallback string }{
		{"gpt-5-pro", `["high"]`, "high"},
		{"gpt-5-pro-2025-10-06", `["high"]`, "high"},
		{"gpt-5.2-pro", pro, "medium"},
		{"gpt-5.2-pro-2025-12-11", pro, "medium"},
		{"openai/gpt-5.4-pro", pro, "medium"},
		{"gpt-5.4-pro-2026-03-05", pro, "medium"},
		{"gpt-5.5-pro", pro, "high"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			b, err := json.Marshal(CatalogThinkingLevels(tc.id, nil))
			require.NoError(t, err)
			require.JSONEq(t, tc.levels, string(b))
			body, err := BuildCodexModelsManifest([]string{tc.id})
			require.NoError(t, err)
			require.JSONEq(t, tc.levels, gjson.GetBytes(body, "models.0.supported_reasoning_levels.#.effort").Raw)
			require.Equal(t, tc.fallback, gjson.GetBytes(body, "models.0.default_reasoning_level").String())
			require.Equal(t, []string{}, CatalogThinkingLevels(tc.id, &Group{MaxReasoningEffort: "low"}))
		})
	}
	for _, id := range []string{"gpt-5.2", "gpt-5.4", "gpt-5.4-pro-foo", "gpt-6.3-astra"} {
		require.Nil(t, CatalogThinkingLevels(id, nil), id)
	}
}

func TestThinkingCatalogCodexBoundedGPT(t *testing.T) {
	for _, tc := range []struct{ id, cap, want, defaultLevel string }{
		{"gpt-5.2-pro", "high", `["medium","high"]`, "medium"},
		{"gpt-5.4-pro", "low", `[]`, ""},
		{"gpt-5.4", "low", `["low"]`, "low"},
		{"gpt-6.2-sol", "medium", `["low","medium"]`, "low"},
		{"gpt-6.3-astra", "minimal", `[]`, ""},
		{"gpt-6.3-astra", "low", `["low"]`, "low"},
		{"gpt-6.3-astra", "xhigh", `["low","medium","high","xhigh","ultra"]`, "low"},
		{"gpt-6.3-astra", "max", `["low","medium","high","xhigh","max","ultra"]`, "low"},
		{"gpt-6.3-astra", "", `["low","medium","high","xhigh","max","ultra","persistent"]`, "low"},
	} {
		t.Run(tc.id+"_"+tc.cap, func(t *testing.T) {
			group := &Group{Platform: PlatformOpenAI, MaxReasoningEffort: tc.cap}
			body, err := buildCodexModelsManifestForAccounts(PlatformOpenAI, []string{tc.id}, nil, group, nil, true)
			require.NoError(t, err)
			require.JSONEq(t, tc.want, gjson.GetBytes(body, "models.0.supported_reasoning_levels.#.effort").Raw)
			require.Equal(t, tc.defaultLevel, gjson.GetBytes(body, "models.0.default_reasoning_level").String())
			require.Equal(t, tc.defaultLevel != "", gjson.GetBytes(body, "models.0.default_reasoning_level").Exists())
		})
	}
}

func TestThinkingCatalogCodexBoundedGPTAlias(t *testing.T) {
	group := &Group{Platform: PlatformOpenAI, MaxReasoningEffort: "max", ReasoningEffortMappings: []ReasoningEffortMapping{
		{From: "xhigh", To: "deny", MatchType: "exact", Model: "public"},
	}}
	account := rawGPT56ResponsesAPIKeyAccount("public", "gpt-6.3-astra")
	raw := []byte(`{"models":[{"slug":"public","multi_agent_reasoning_effort":"xhigh","default_reasoning_level":"xhigh","supported_reasoning_levels":[{"effort":"medium","ext":20},{"effort":"xhigh"},{"effort":"ultra"},{"effort":"persistent"}]}]}`)
	filtered, changed, err := filterPublicOpenAIModelsBody(raw, []Account{*account}, group, true)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, `["medium"]`, gjson.GetBytes(filtered, "models.0.supported_reasoning_levels.#.effort").Raw)
	require.Equal(t, "medium", gjson.GetBytes(filtered, "models.0.default_reasoning_level").String())
	require.Equal(t, int64(20), gjson.GetBytes(filtered, "models.0.supported_reasoning_levels.0.ext").Int())
	again, changed, err := filterPublicOpenAIModelsBody(filtered, []Account{*account}, group, true)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, filtered, again)
}
