//go:build unit

package service

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestClaudeResponsesBridgeOutputLimits(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, bridge := range []string{"anthropic", "native"} {
		for _, tc := range []struct {
			name, fields string
			want         int64
		}{
			{"omitted", `"input":"hi"`, 32768},
			{"native", `"input":"hi","max_output_tokens":4`, 4},
			{"completion", `"input":"hi","max_completion_tokens":32`, 32},
			{"tokens", `"input":"hi","max_tokens":512`, 512},
			{"legacy", `"messages":[{"role":"user","content":"hi"}],"max_completion_tokens":32`, 32},
			{"precedence", `"messages":[{"role":"user","content":"hi"}],"max_output_tokens":7,"max_completion_tokens":9590,"max_tokens":8192`, 7},
			{"null", `"input":"hi","max_output_tokens":null,"max_completion_tokens":8,"max_tokens":3`, 8},
			{"zero", `"input":"hi","max_tokens":0`, 0},
			{"fractional", `"input":"hi","max_completion_tokens":1.2`, 0},
		} {
			t.Run(bridge+"/"+tc.name, func(t *testing.T) {
				body := fmt.Sprintf(`{"model":"alias",%s,"reasoning":{"effort":"none"}}`, tc.fields)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
				upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{nativeAnthropicStreamResponse()}}
				mapping := map[string]any{"alias": "claude-opus-4-8"}
				var err error
				if bridge == "native" {
					account := nativeAnthropicTestAccount()
					account.Credentials["model_mapping"] = mapping
					service := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
					_, err = service.Forward(t.Context(), c, account, []byte(body))
				} else {
					account := newAnthropicAPIKeyAccountForTest()
					account.Credentials["model_mapping"] = mapping
					service := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream, rateLimitService: &RateLimitService{}}
					_, err = service.ForwardAsResponses(t.Context(), c, account, []byte(body), nil)
				}
				if tc.want == 0 {
					require.Error(t, err)
					require.Equal(t, http.StatusBadRequest, rec.Code)
					require.Empty(t, upstream.requestBodies)
					return
				}
				require.NoError(t, err)
				require.Len(t, upstream.requestBodies, 1)
				sent := gjson.ParseBytes(upstream.requestBodies[0])
				require.Equal(t, "claude-opus-4-8", sent.Get("model").String())
				require.Equal(t, tc.want, sent.Get("max_tokens").Int())
				require.Equal(t, "disabled", sent.Get("thinking.type").String())
			})
		}
	}
}
