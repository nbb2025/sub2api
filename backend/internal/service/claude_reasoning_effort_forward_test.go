package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Inspect the actual Messages body after alias resolution and all conversion
// stages. In particular the OpenAI token floor must not leak into this route.
func TestClaudeEffortForwardRespectsExplicitLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, path := range []string{"responses", "chat/completions"} {
		for _, tc := range []struct {
			model, effort, thinking, invalid string
			limit                            int
		}{
			{"claude-opus-4.5-20251101", "none", "disabled", "", 512},
			{"anthropic/claude-opus-4.5@20251101", "none", "disabled", "", 512},
			{"claude-opus-5-6[1m]", "none", "", "reasoning effort", 512},
			{"claude-sonnet-5.6[1M]", "high", "adaptive", "", 32},
			{"claude-opus-4-8", "none", "disabled", "", 512},
			{"claude-opus-4-8", "xhigh", "adaptive", "", 32},
			{"claude-sonnet-4-6", "high", "adaptive", "", 1},
			{"claude-opus-5", "xhigh", "adaptive", "", 512},
			{"claude-sonnet-5-6", "high", "adaptive", "", 32},
			{"claude-opus-4-5", "high", "enabled", "", 1025},
			{"claude-opus-4-5", "high", "", "more than 1024", 1024},
			{"claude-opus-4-6", "xhigh", "", "reasoning effort", 512},
			{"claude-sonnet-5-5", "none", "", "reasoning effort", 512},
			{"claude-opus-4-7", "invalid", "", "reasoning effort", 512},
		} {
			t.Run(fmt.Sprintf("%s/%s/%s/%d", path, tc.model, tc.effort, tc.limit), func(t *testing.T) {
				account := newAnthropicAPIKeyAccountForTest()
				account.Credentials["model_mapping"] = map[string]any{"alias": tc.model}
				upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{
					StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}},
					Body: io.NopCloser(strings.NewReader(miniAnthropicSSEStream() + "\n")),
				}}
				svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream, rateLimitService: &RateLimitService{}}
				body := fmt.Sprintf(`{"model":"alias","input":"hi","max_output_tokens":%d,"reasoning":{"effort":%q}}`, tc.limit, tc.effort)
				if path == "chat/completions" {
					body = fmt.Sprintf(`{"model":"alias","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":%d,"reasoning_effort":%q}`, tc.limit, tc.effort)
				}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+path, strings.NewReader(body))
				var err error
				if path == "responses" {
					_, err = svc.ForwardAsResponses(t.Context(), c, account, []byte(body), nil)
				} else {
					_, err = svc.ForwardAsChatCompletions(t.Context(), c, account, []byte(body), nil)
				}
				if tc.invalid != "" {
					require.ErrorContains(t, err, tc.invalid)
					require.Equal(t, http.StatusBadRequest, rec.Code)
					require.Contains(t, rec.Body.String(), tc.invalid)
					require.Nil(t, upstream.lastReq)
					return
				}
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, rec.Code)
				require.NotNil(t, upstream.lastReq)
				sent := gjson.ParseBytes(upstream.lastBody)
				require.Equal(t, tc.model, sent.Get("model").String())
				require.Equal(t, int64(tc.limit), sent.Get("max_tokens").Int())
				require.Equal(t, tc.thinking, sent.Get("thinking.type").String())
				if tc.thinking == "enabled" {
					require.Equal(t, int64(1024), sent.Get("thinking.budget_tokens").Int())
				} else {
					require.False(t, sent.Get("thinking.budget_tokens").Exists())
				}
				if tc.effort == "none" {
					require.False(t, sent.Get("output_config.effort").Exists())
				} else {
					require.Equal(t, tc.effort, sent.Get("output_config.effort").String())
				}
			})
		}
	}
}
