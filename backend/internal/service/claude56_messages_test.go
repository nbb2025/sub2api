package service

import (
	"context"
	"errors"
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

func claude56TestSettings(t *testing.T, convert, repair bool) *SettingService {
	t.Helper()
	s := NewSettingService(&gatewayTTLSettingRepo{}, nil)
	require.NoError(t, s.SetClaude56ThinkingSettings(t.Context(), Claude56ThinkingSettings{
		ConvertDisabled: convert, RepairDisplay: repair,
	}))
	return s
}

func TestClaude56CountTokensUsesSameThinking(t *testing.T) {
	const hidden = `{"type":"adaptive","display":"omitted"}`
	const invalid = `{"type":"adaptive","display":"full"}`
	const updates = `{"type":"adaptive","display":"updates"}`
	const titles = `{"type":"adaptive","display":"titles"}`
	betaByDisplay := map[string]string{
		updates: "thinking-display-updates-2026-08-18",
		titles:  "thinking-display-titles-2026-12-01",
	}
	for _, passthrough := range []bool{false, true} {
		for _, tc := range []struct {
			thinking, want  string
			convert, repair bool
		}{
			{`{"type":"disabled"}`, hidden, true, true},
			{invalid, hidden, true, true},
			{invalid, invalid, false, false},
			{invalid, invalid, true, false},
			{updates, updates, false, true},
			{titles, titles, false, true},
		} {
			account := newAnthropicAPIKeyAccountForTest()
			account.Extra["anthropic_passthrough"] = passthrough
			account.Credentials["model_mapping"] = map[string]any{"alias": "claude-sonnet-5-6"}
			body := `{"model":"alias","thinking":` + tc.thinking + `,"messages":[{"role":"user","content":"hi"}]}`
			parsed, err := ParseGatewayRequest(NewRequestBodyRef([]byte(body)), PlatformAnthropic)
			require.NoError(t, err)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(body))
			if beta := betaByDisplay[tc.thinking]; beta != "" {
				c.Request.Header.Set("Anthropic-Beta", beta)
			}
			upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{"input_tokens":42}`)),
			}}
			svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream, rateLimitService: &RateLimitService{}, settingService: claude56TestSettings(t, tc.convert, tc.repair)}
			require.NoError(t, svc.ForwardCountTokens(t.Context(), c, account, parsed))
			require.Equal(t, http.StatusOK, rec.Code)
			require.NotNil(t, upstream.lastReq)
			require.Equal(t, "/v1/messages/count_tokens", upstream.lastReq.URL.Path)
			require.JSONEq(t, tc.want, gjson.GetBytes(upstream.lastBody, "thinking").Raw)
			if beta := betaByDisplay[tc.thinking]; beta != "" {
				require.Contains(t, getHeaderRaw(upstream.lastReq.Header, "anthropic-beta"), beta)
			}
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
	svc := &GatewayService{settingService: claude56TestSettings(t, false, true)}
	require.NoError(t, svc.prepareAnthropicMessagesRequest(t.Context(), attempt, account))
	require.Equal(t, "omitted", gjson.GetBytes(attempt.Body.Bytes(), "thinking.display").String())
	require.Equal(t, "keep", gjson.GetBytes(attempt.Body.Bytes(), "thinking.block_binding").String())
	require.Equal(t, "low", attempt.OutputEffort)
	require.True(t, attempt.Stream)
	require.Equal(t, history, string(attempt.MessagesRaw()))
	require.Equal(t, "true", gjson.GetBytes(original.Body.Bytes(), "thinking.display.bad").String())
	once := attempt.Body.Bytes()
	require.NoError(t, svc.prepareAnthropicMessagesRequest(t.Context(), attempt, account))
	require.Same(t, &once[0], &attempt.Body.Bytes()[0])
}

func TestClaude56CompatibilityStillValidatesUnsupportedOptions(t *testing.T) {
	for _, field := range []string{`"tool_choice":{"type":"any"}`, `"temperature":0.1`, `"top_k":2`, `"temperature":1,"top_p":0.99`} {
		body := []byte(`{"model":"claude-opus-5-6","thinking":{"type":"disabled"},` + field + `}`)
		parsed, err := ParseGatewayRequest(NewRequestBodyRef(body), PlatformAnthropic)
		require.NoError(t, err)
		svc := &GatewayService{settingService: claude56TestSettings(t, true, false)}
		require.Error(t, svc.prepareAnthropicMessagesRequest(t.Context(), parsed, newAnthropicAPIKeyAccountForTest()))
	}
}

type claude56UnavailableSettings struct {
	SettingRepository
	reads int
}

func (r *claude56UnavailableSettings) GetValue(context.Context, string) (string, error) {
	r.reads++
	return "", errors.New("offline")
}

func TestClaude56ThinkingIndependentSettings(t *testing.T) {
	const disabled = `{"type":"disabled"}`
	const invalid = `{"type":"adaptive","display":"full"}`
	const hidden = `{"type":"adaptive","display":"omitted"}`
	unavailable := &claude56UnavailableSettings{}
	for _, tc := range []struct {
		name            string
		settings        *SettingService
		convert, repair bool
	}{
		{"nil", nil, false, false},
		{"upgrade with rectifier enabled", NewSettingService(&gatewayTTLSettingRepo{data: map[string]string{SettingKeyRectifierSettings: `{"enabled":true,"thinking_budget_enabled":true}`}}, nil), false, false},
		{"read failure", NewSettingService(unavailable, nil), false, false},
		{"malformed", NewSettingService(&gatewayTTLSettingRepo{data: map[string]string{SettingKeyClaude56Thinking: `{"convert_disabled":true,"repair_display":"yes"}`}}, nil), false, false},
		{"both off", claude56TestSettings(t, false, false), false, false},
		{"only display", claude56TestSettings(t, false, true), false, true},
		{"only disabled", claude56TestSettings(t, true, false), true, false},
		{"both on", claude56TestSettings(t, true, true), true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &GatewayService{settingService: tc.settings}
			for _, thinking := range []string{disabled, invalid, `{"type":"adaptive","display":"updates"}`, `{"type":"adaptive","display":"titles"}`, `{"type":"adaptive"}`, `{"type":"adaptive","display":"summarized"}`, hidden} {
				raw := []byte(`{"model":"claude-sonnet-5-6","thinking":` + thinking + `,"output_config":{"effort":"xhigh"}}`)
				parsed, err := ParseGatewayRequest(NewRequestBodyRef(raw), PlatformAnthropic)
				require.NoError(t, err)
				err = svc.prepareAnthropicMessagesRequest(t.Context(), parsed, newAnthropicAPIKeyAccountForTest())
				if thinking == disabled && !tc.convert {
					require.ErrorContains(t, err, "requires adaptive thinking")
				} else {
					require.NoError(t, err)
				}
				if (thinking == disabled && tc.convert) || (thinking == invalid && tc.repair) {
					require.JSONEq(t, hidden, gjson.GetBytes(parsed.Body.Bytes(), "thinking").Raw)
				} else {
					require.Same(t, &raw[0], &parsed.Body.Bytes()[0])
				}
				require.Equal(t, "xhigh", parsed.OutputEffort)
			}
		})
	}
	require.Equal(t, 2, unavailable.reads, "valid requests should never look up the switches")
}
