package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGeminiCompatOutputLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const chat = `{"model":"gemini-4-neon","messages":[{"role":"user","content":"hi"}]`
	const responses = `{"model":"gemini-4-neon","input":"hi","store":false`
	for _, tc := range []struct {
		name string
		body string
		want int64
	}{
		{"chat implicit", chat + `}`, 0},
		{"chat zero", chat + `,"max_tokens":0}`, -1},
		{"chat invalid preferred", chat + `,"max_tokens":4096,"max_completion_tokens":-1}`, -1},
		{"chat valid preferred", chat + `,"max_tokens":0,"max_completion_tokens":64}`, 64},
		{"responses invalid native", responses + `,"max_output_tokens":0,"max_tokens":16}`, -1},
		{"responses invalid alias", responses + `,"max_completion_tokens":1.2}`, -1},
		{"chat short cap", chat + `,"max_tokens":16}`, 16},
		{"chat streaming search", chat + `,"stream":true,"web_search_options":{},"extra_body":{"google":{"thinking_config":{"include_thoughts":true}}}}`, 0},
		{"chat implicit high", chat + `,"reasoning_effort":"high"}`, 0},
		{"chat caller 8192", chat + `,"max_tokens":8192}`, 8192},
		{"chat completion takes precedence", chat + `,"max_tokens":4096,"max_completion_tokens":20000}`, 20000},
		{"chat explicit with reasoning", chat + `,"reasoning_effort":"high","max_tokens":4096}`, 4096},
		{"responses implicit", responses + `}`, 0},
		{"responses legacy cap", responses + `,"max_tokens":16}`, 16},
		{"responses null native cap", responses + `,"max_output_tokens":null,"max_completion_tokens":8,"max_tokens":12}`, 8},
		{"responses high implicit", responses + `,"reasoning":{"effort":"high"}}`, 0},
		{"responses explicit", responses + `,"max_output_tokens":8192}`, 8192},
		{"responses explicit with reasoning", responses + `,"reasoning":{"effort":"high"},"max_output_tokens":4096}`, 4096},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const result = `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":6,"candidatesTokenCount":4,"thoughtsTokenCount":2}}`
			content, mime := result, "application/json"
			if gjson.Get(tc.body, "stream").Bool() {
				content, mime = "data: "+result+"\n\n", "text/event-stream"
			}
			upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{{
				StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{mime}},
				Body: io.NopCloser(strings.NewReader(content)),
			}}}
			svc := &GeminiMessagesCompatService{httpUpstream: upstream, cfg: &config.Config{}}
			route, forward := "/v1/chat/completions", svc.ForwardAsChatCompletions
			if gjson.Get(tc.body, "input").Exists() {
				route, forward = "/v1/responses", svc.ForwardAsResponses
			}
			c, rec := newAntigravityCompatContext(http.MethodPost, route, []byte(tc.body))
			reply, err := forward(context.Background(), c, geminiCompatThinkingTestAccount(), []byte(tc.body))
			if tc.want < 0 {
				require.Error(t, err)
				require.Equal(t, http.StatusBadRequest, rec.Code)
				require.Empty(t, upstream.requestBodies)
				return
			}
			require.NoError(t, err, rec.Body.String())
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, 6, reply.Usage.OutputTokens)
			require.Len(t, upstream.requestBodies, 1)
			req := upstream.requestBodies[0]
			maxOutput := gjson.GetBytes(req, "generationConfig.maxOutputTokens")
			if tc.want == 0 {
				require.False(t, maxOutput.Exists(), "unexpected generationConfig.maxOutputTokens = %s", maxOutput.Raw)
			} else {
				require.Equal(t, tc.want, maxOutput.Int())
			}
			if gjson.Get(tc.body, "stream").Bool() {
				require.True(t, gjson.GetBytes(req, "generationConfig.thinkingConfig.includeThoughts").Bool())
				require.True(t, gjson.GetBytes(req, "tools.0.google_search").Exists())
			}
		})
	}
}
