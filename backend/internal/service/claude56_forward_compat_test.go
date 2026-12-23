package service

import (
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

// Assert the bytes sent to the upstream, including on API key passthrough.
// A validator-only check would miss a rewrite discarded by the forwarding path.
func TestClaude56ForwardThinkingCompatibility(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		sonnet = "claude-sonnet-5-6"
		opus   = "claude-opus-5-6"
		hidden = `{"type":"adaptive","display":"omitted"}`
		shown  = `{"type":"adaptive","display":"summarized"}`
		off    = `{"type":"disabled"}`
	)
	for _, mode := range []string{"regular", "passthrough"} {
		for _, tc := range []struct {
			name, requested, target, thinking, want string
		}{
			{"sonnet invalid display", sonnet, sonnet, `{"type":"adaptive","display":"full"}`, hidden},
			{"opus invalid display", opus, opus, `{"type":"adaptive","display":false}`, hidden},
			{"mapped invalid display", "public-model", sonnet, `{"type":"adaptive","display":null}`, hidden},
			{"sonnet disabled", sonnet, sonnet, off, hidden},
			{"opus disabled", opus, opus, off, hidden},
			{"mapped disabled", "public-model", opus, off, hidden},
			{"keep summarized", sonnet, sonnet, shown, shown},
			{"keep omitted", opus, opus, hidden, hidden},
			{"keep unspecified", opus, opus, `{"type":"adaptive"}`, `{"type":"adaptive"}`},
			{"mapped away from 5.6", sonnet, "claude-sonnet-4-5", off, off},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				account := newAnthropicAPIKeyAccountForTest()
				account.Extra["anthropic_passthrough"] = mode == "passthrough"
				if tc.requested != tc.target {
					account.Credentials["model_mapping"] = map[string]any{tc.requested: tc.target}
				}
				const messages = `[{"role":"user","content":"keep my display setting"}]`
				body := `{"model":"` + tc.requested + `","max_tokens":1024,"thinking":` + tc.thinking + `,"output_config":{"effort":"high"},"messages":` + messages + `}`
				parsed, err := ParseGatewayRequest(NewRequestBodyRef([]byte(body)), PlatformAnthropic)
				require.NoError(t, err)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
				c.Request.Header.Set("User-Agent", "litellm/1.99.1")
				upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"id":"msg_1","type":"message","usage":{"input_tokens":5,"output_tokens":3}}`)),
				}}
				svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream, rateLimitService: &RateLimitService{}}
				result, err := svc.Forward(t.Context(), c, account, parsed)
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Equal(t, http.StatusOK, rec.Code)
				require.NotNil(t, upstream.lastReq)
				require.Equal(t, "/v1/messages", upstream.lastReq.URL.Path)
				sent := gjson.ParseBytes(upstream.lastBody)
				require.Equal(t, tc.target, sent.Get("model").String())
				require.Equal(t, "high", sent.Get("output_config.effort").String())
				require.JSONEq(t, messages, sent.Get("messages").Raw)
				require.JSONEq(t, tc.want, sent.Get("thinking").Raw)
			})
		}
	}
}
