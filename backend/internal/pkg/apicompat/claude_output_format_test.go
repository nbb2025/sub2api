package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClaudeOutputFormatKeepsSchemaAndReasoning(t *testing.T) {
	const schema = `{"type":"object","properties":{"name":{"type":"string"},"id":{"type":"integer","const":9007199254740993}},"required":["name","id"],"additionalProperties":false}`
	const want = `{"type":"json_schema","schema":` + schema + `}`
	for _, model := range []string{"claude-opus-5-6", "claude-sonnet-5-6", "claude-opus-4-6", "claude-haiku-5-5"} {
		for _, chat := range []bool{true, false} {
			req := &ResponsesRequest{Model: model, Input: json.RawMessage(`"hi"`), Reasoning: &ResponsesReasoning{Effort: "high"}, Text: &ResponsesText{Format: json.RawMessage(`{"type":"json_schema","strict":true,"name":"reply","schema":` + schema + `}`)}}
			if chat {
				var err error
				req, err = ChatCompletionsToResponses(&ChatCompletionsRequest{
					Model: model, Messages: []ChatMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
					ReasoningEffort: "high", ResponseFormat: json.RawMessage(`{"type":"json_schema","json_schema":{"strict":true,"name":"reply","schema":` + schema + `}}`),
				})
				require.NoError(t, err)
			}
			out, err := ResponsesToAnthropicRequest(req)
			require.NoError(t, err)
			require.Equal(t, "high", out.OutputConfig.Effort)
			require.JSONEq(t, want, string(out.OutputConfig.Format))
			require.Contains(t, string(out.OutputConfig.Format), "9007199254740993")
		}
	}
}

func TestClaudeOutputFormatUnsupportedAndPlainText(t *testing.T) {
	req := &ResponsesRequest{Model: "claude-opus-4-8", Input: json.RawMessage(`"hi"`), Text: &ResponsesText{}}
	for _, invalid := range []string{`{"type":"json_schema"}`, `{"type":"json_schema","schema":null}`, `{"type":"json_schema","schema":false}`, `{"type":"json_object"}`} {
		req.Text.Format = json.RawMessage(invalid)
		out, err := ResponsesToAnthropicRequest(req)
		require.ErrorContains(t, err, "json_schema")
		require.Nil(t, out)
	}
	for _, valid := range []string{`{"type":"text"}`, `null`} {
		req.Text.Format = json.RawMessage(valid)
		out, err := ResponsesToAnthropicRequest(req)
		require.NoError(t, err)
		require.Nil(t, out.OutputConfig)
	}
	req.Text.Format = json.RawMessage(`{"type":"json_schema","schema":{"type":"object"}}`)
	out, err := ResponsesToAnthropicRequest(req)
	require.NoError(t, err)
	require.NotNil(t, out.OutputConfig)
	require.Empty(t, out.OutputConfig.Effort)
	require.JSONEq(t, string(req.Text.Format), string(out.OutputConfig.Format))
	req.Model = "another-provider"
	out, err = ResponsesToAnthropicRequest(req)
	require.NoError(t, err)
	require.Nil(t, out.OutputConfig)
}
