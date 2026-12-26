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
