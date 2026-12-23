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

func TestClaude56CountTokensUsesSameThinking(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		for _, thinking := range []string{`{"type":"disabled"}`, `{"type":"adaptive","display":"full"}`} {
			account := newAnthropicAPIKeyAccountForTest()
			account.Extra["anthropic_passthrough"] = passthrough
			account.Credentials["model_mapping"] = map[string]any{"alias": "claude-sonnet-5-6"}
			body := `{"model":"alias","thinking":` + thinking + `,"messages":[{"role":"user","content":"hi"}]}`
			parsed, err := ParseGatewayRequest(NewRequestBodyRef([]byte(body)), PlatformAnthropic)
			require.NoError(t, err)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(body))
			upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{"input_tokens":42}`)),
			}}
			svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream, rateLimitService: &RateLimitService{}}
			require.NoError(t, svc.ForwardCountTokens(t.Context(), c, account, parsed))
			require.Equal(t, http.StatusOK, rec.Code)
			require.NotNil(t, upstream.lastReq)
			require.Equal(t, "/v1/messages/count_tokens", upstream.lastReq.URL.Path)
			require.JSONEq(t, `{"type":"adaptive","display":"omitted"}`, gjson.GetBytes(upstream.lastBody, "thinking").Raw)
		}
	}
}

func TestClaude56ThinkingIsolatedAndIdempotent(t *testing.T) {
	const history = `[{"role":"assistant","content":[{"type":"thinking","thinking":"previous","signature":"abc"}]},{"role":"user","content":"next"}]`
	raw := []byte(`{"model":"anthropic/claude-opus-5.6","thinking":{"type":"adaptive","display":{"bad":true},"block_binding":"keep"},"messages":` + history + `,"stream":true,"output_config":{"effort":"low"}}`)
	original, err := ParseGatewayRequest(NewRequestBodyRef(raw), PlatformAnthropic)
	require.NoError(t, err)
	attempt, err := original.CloneForBody(raw)
	require.NoError(t, err)
	account := newAnthropicAPIKeyAccountForTest()
	require.NoError(t, prepareAnthropicMessagesRequest(attempt, account))
	require.Equal(t, "omitted", gjson.GetBytes(attempt.Body.Bytes(), "thinking.display").String())
	require.Equal(t, "keep", gjson.GetBytes(attempt.Body.Bytes(), "thinking.block_binding").String())
	require.Equal(t, "low", attempt.OutputEffort)
	require.True(t, attempt.Stream)
	require.Equal(t, history, string(attempt.MessagesRaw()))
	require.Equal(t, "true", gjson.GetBytes(original.Body.Bytes(), "thinking.display.bad").String())
	once := attempt.Body.Bytes()
	require.NoError(t, prepareAnthropicMessagesRequest(attempt, account))
	require.Same(t, &once[0], &attempt.Body.Bytes()[0])
}

func TestClaude56CompatibilityStillValidatesUnsupportedOptions(t *testing.T) {
	for _, field := range []string{`"tool_choice":{"type":"any"}`, `"temperature":0.1`, `"top_k":2`, `"temperature":1,"top_p":0.99`} {
		body := []byte(`{"model":"claude-opus-5-6","thinking":{"type":"disabled"},` + field + `}`)
		parsed, err := ParseGatewayRequest(NewRequestBodyRef(body), PlatformAnthropic)
		require.NoError(t, err)
		require.Error(t, prepareAnthropicMessagesRequest(parsed, newAnthropicAPIKeyAccountForTest()))
	}
}
