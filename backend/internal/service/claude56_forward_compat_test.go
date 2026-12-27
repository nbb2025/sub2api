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
		sonnet  = "claude-sonnet-5-6"
		opus    = "claude-opus-5-6"
		hidden  = `{"type":"adaptive","display":"omitted"}`
		shown   = `{"type":"adaptive","display":"summarized"}`
		off     = `{"type":"disabled"}`
		updates = `{"type":"adaptive","display":"updates"}`
		titles  = `{"type":"adaptive","display":"titles"}`
	)
	betaByDisplay := map[string]string{
		updates: "thinking-display-updates-2026-08-18",
		titles:  "thinking-display-titles-2026-12-01",
	}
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
			{"keep beta updates", opus, opus, updates, updates},
			{"keep beta titles", opus, opus, titles, titles},
			{"keep mapped beta titles", "public-model", sonnet, titles, titles},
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
				if beta := betaByDisplay[tc.thinking]; beta != "" {
					c.Request.Header.Set("Anthropic-Beta", beta)
				}
				upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"id":"msg_1","type":"message","usage":{"input_tokens":5,"output_tokens":3}}`)),
				}}
				svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream, rateLimitService: &RateLimitService{}, settingService: claude56TestSettings(t, true, true)}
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
				if beta := betaByDisplay[tc.thinking]; beta != "" {
					require.Contains(t, getHeaderRaw(upstream.lastReq.Header, "anthropic-beta"), beta)
				}
			})
		}
	}
}

func TestClaude56DefaultRejectsDisabledBeforeForwarding(t *testing.T) {
	for _, path := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
		for _, passthrough := range []bool{true, false} {
			body := `{"model":"alias","max_tokens":1024,"thinking":{"type":"disabled"},"messages":[{"role":"user","content":"hello"}]}`
			parsed, err := ParseGatewayRequest(NewRequestBodyRef([]byte(body)), PlatformAnthropic)
			require.NoError(t, err)
			account := newAnthropicAPIKeyAccountForTest()
			account.Credentials["model_mapping"] = map[string]any{"alias": "claude-opus-5-6"}
			account.Extra["anthropic_passthrough"] = passthrough
			upstream := &anthropicHTTPUpstreamRecorder{}
			svc := &GatewayService{cfg: &config.Config{}, settingService: NewSettingService(&gatewayTTLSettingRepo{}, nil), httpUpstream: upstream}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			if path == "/v1/messages" {
				_, err = svc.Forward(t.Context(), c, account, parsed)
			} else {
				err = svc.ForwardCountTokens(t.Context(), c, account, parsed)
			}
			require.ErrorContains(t, err, "requires adaptive thinking")
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Contains(t, rec.Body.String(), "thinking.type=adaptive")
			require.Nil(t, upstream.lastReq)
		}
	}
}
