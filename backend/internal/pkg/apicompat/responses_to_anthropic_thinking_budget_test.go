package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// #6569: Manual budgets must be lower than max_tokens. Keep the legacy
// Messages-provider matrix and exercise the same caps on Opus 4.6 below.
func TestResponsesToAnthropicRequestKeepsMaxTokensAboveThinkingBudget(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	tests := []struct {
		name          string
		effort        string
		maxOutput     *int
		wantBudget    int
		wantMaxTokens int
	}{
		{name: "medium default fits", effort: "medium", wantBudget: 4096, wantMaxTokens: 8192},
		{name: "high default is raised", effort: "high", wantBudget: 10240, wantMaxTokens: 11240},
		{name: "high 8192 is raised", effort: "high", maxOutput: intPtr(8192), wantBudget: 10240, wantMaxTokens: 11240},
		{name: "high 10000 is raised", effort: "high", maxOutput: intPtr(10000), wantBudget: 10240, wantMaxTokens: 11240},
		{name: "high equal to budget is raised", effort: "high", maxOutput: intPtr(10240), wantBudget: 10240, wantMaxTokens: 11240},
		{name: "high 12000 already fits", effort: "high", maxOutput: intPtr(12000), wantBudget: 10240, wantMaxTokens: 12000},
		{name: "xhigh default is raised", effort: "xhigh", wantBudget: 32768, wantMaxTokens: 33768},
		{name: "xhigh 32000 is raised", effort: "xhigh", maxOutput: intPtr(32000), wantBudget: 32768, wantMaxTokens: 33768},
		{name: "xhigh 64000 already fits", effort: "xhigh", maxOutput: intPtr(64000), wantBudget: 32768, wantMaxTokens: 64000},
		{name: "max default is raised", effort: "max", wantBudget: 32768, wantMaxTokens: 33768},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := ResponsesToAnthropicRequest(&ResponsesRequest{
				Model:           "third-party-messages",
				Input:           json.RawMessage(`"hi"`),
				MaxOutputTokens: tt.maxOutput,
				Reasoning:       &ResponsesReasoning{Effort: tt.effort},
			})

			require.NoError(t, err)
			require.NotNil(t, out.Thinking)
			require.Equal(t, "enabled", out.Thinking.Type)
			require.Equal(t, tt.wantBudget, out.Thinking.BudgetTokens)
			require.Equal(t, tt.wantMaxTokens, out.MaxTokens)
			require.Greater(t, out.MaxTokens, out.Thinking.BudgetTokens)

			// Claude 4.6 supports adaptive mode. It needs no manual budget
			// and must not turn xhigh into the costlier max.
			out, err = ResponsesToAnthropicRequest(&ResponsesRequest{
				Model: "claude-opus-4-6", Input: json.RawMessage(`"hi"`),
				MaxOutputTokens: tt.maxOutput, Reasoning: &ResponsesReasoning{Effort: tt.effort},
			})
			if tt.effort == "xhigh" {
				require.ErrorContains(t, err, "reasoning effort")
				return
			}
			require.NoError(t, err)
			require.Equal(t, "adaptive", out.Thinking.Type)
			require.Zero(t, out.Thinking.BudgetTokens)
			require.Equal(t, tt.effort, out.OutputConfig.Effort)
			if tt.maxOutput == nil {
				require.Equal(t, 8192, out.MaxTokens)
			} else {
				require.Equal(t, *tt.maxOutput, out.MaxTokens)
			}
		})
	}
}

func TestResponsesToAnthropicRequestLeavesMaxTokensWithoutEnabledThinking(t *testing.T) {
	low, err := ResponsesToAnthropicRequest(&ResponsesRequest{
		Model: "claude-opus-4-6", Input: json.RawMessage(`"hi"`), Reasoning: &ResponsesReasoning{Effort: "low"},
	})
	require.NoError(t, err)
	require.Nil(t, low.Thinking)
	require.Equal(t, 8192, low.MaxTokens)

	noReasoning, err := ResponsesToAnthropicRequest(&ResponsesRequest{Model: "claude-opus-4-6", Input: json.RawMessage(`"hi"`)})
	require.NoError(t, err)
	require.Nil(t, noReasoning.Thinking)
	require.Equal(t, 8192, noReasoning.MaxTokens)
}

func TestEnsureMaxTokensAboveThinkingBudgetIgnoresNonEnabledThinking(t *testing.T) {
	adaptive := &AnthropicRequest{MaxTokens: 8192, Thinking: &AnthropicThinking{Type: "adaptive", BudgetTokens: 10240}}
	ensureMaxTokensAboveThinkingBudget(adaptive)
	require.Equal(t, 8192, adaptive.MaxTokens)

	ensureMaxTokensAboveThinkingBudget(nil)
	noThinking := &AnthropicRequest{MaxTokens: 100}
	ensureMaxTokensAboveThinkingBudget(noThinking)
	require.Equal(t, 100, noThinking.MaxTokens)
}

func TestResponsesToAnthropicClaudeExplicitReasoningCaps(t *testing.T) {
	for _, model := range []string{"claude-opus-4-7", "anthropic/claude-opus-4.8", "claude-opus-5", "claude-sonnet-5", "claude-opus-5-6", "claude-fable-5-1", "claude-mythos-5"} {
		for _, cap := range []int{1, 32, 512, 1024, 1025, 8192, 32000} {
			out, err := ResponsesToAnthropicRequest(&ResponsesRequest{
				Model: model, Input: json.RawMessage(`"hi"`), MaxOutputTokens: &cap, Reasoning: &ResponsesReasoning{Effort: "xhigh"},
			})
			require.NoError(t, err, model)
			require.Equal(t, cap, out.MaxTokens, model)
			require.Equal(t, "adaptive", out.Thinking.Type, model)
			require.Zero(t, out.Thinking.BudgetTokens, model)
			require.Equal(t, "xhigh", out.OutputConfig.Effort, model)
		}
	}
	for _, cap := range []int{1, 512, 1024, 1025, 8192, 10240, 12000} {
		out, err := ResponsesToAnthropicRequest(&ResponsesRequest{
			Model: "claude-opus-4-5-20251101", Input: json.RawMessage(`"hi"`), MaxOutputTokens: &cap, Reasoning: &ResponsesReasoning{Effort: "high"},
		})
		if cap <= 1024 {
			require.ErrorContains(t, err, "more than 1024")
			require.Nil(t, out)
			continue
		}
		require.NoError(t, err)
		require.Equal(t, cap, out.MaxTokens)
		require.Equal(t, "enabled", out.Thinking.Type)
		require.GreaterOrEqual(t, out.Thinking.BudgetTokens, 1024)
		require.Less(t, out.Thinking.BudgetTokens, cap)
		require.Equal(t, "high", out.OutputConfig.Effort)
	}
}

func TestResponsesToAnthropicClaudeNoneAndInvalidEffort(t *testing.T) {
	for _, model := range []string{"claude-opus-4-5", "claude-sonnet-4-5", "claude-haiku-4-5", "claude-opus-4-6", "claude-sonnet-4-6", "claude-opus-4-7", "claude-opus-4-8", "claude-opus-5", "claude-sonnet-5", "claude-haiku-5-5"} {
		req := &ResponsesRequest{Model: model, Input: json.RawMessage(`"hi"`), Reasoning: &ResponsesReasoning{Effort: "none"}}
		out, err := ResponsesToAnthropicRequest(req)
		require.NoError(t, err, model)
		require.Equal(t, "disabled", out.Thinking.Type, model)
		require.Zero(t, out.Thinking.BudgetTokens, model)
		if out.OutputConfig != nil {
			require.Equal(t, "low", out.OutputConfig.Effort, model)
		}
		req.Reasoning.Effort = "surprise"
		_, err = ResponsesToAnthropicRequest(req)
		require.ErrorContains(t, err, "reasoning effort", model)
	}
	for _, model := range []string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-opus-5-6", "claude-sonnet-5-6", "claude-mythos-preview", "claude-fable-5", "claude-mythos-5-1"} {
		_, err := ResponsesToAnthropicRequest(&ResponsesRequest{Model: model, Input: json.RawMessage(`"hi"`), Reasoning: &ResponsesReasoning{Effort: "none"}})
		require.ErrorContains(t, err, "reasoning effort", model)
	}
}
