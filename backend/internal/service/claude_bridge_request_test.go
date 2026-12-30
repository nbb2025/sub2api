package service

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestClaudeBridgeEffortAliases(t *testing.T) {
	for _, fields := range []string{
		`"reasoning":{"effort":"none"}`, `"reasoning_effort":"none"`, `"output_config":{"effort":"none"}`,
		`"thinking":{"type":"disabled"}`, `"reasoning":{"effort":"none"},"reasoning_effort":"none"`,
	} {
		body := []byte(`{` + fields + `}`)
		req := &apicompat.ResponsesRequest{Model: "claude-opus-4-8", Input: json.RawMessage(`"hello"`)}
		_, err := convertClaudeBridgeRequest(nil, req, body)
		require.ErrorContains(t, err, "reasoning effort", fields)
		req.Reasoning = &apicompat.ResponsesReasoning{Effort: "none"}
		out, err := convertClaudeBridgeRequest(nil, req, body)
		require.NoError(t, err, fields)
		require.Equal(t, "disabled", out.Thinking.Type)
		require.Nil(t, out.OutputConfig)
	}
	req := &apicompat.ResponsesRequest{Model: "another-provider", Input: json.RawMessage(`"hello"`)}
	out, err := convertClaudeBridgeRequest(nil, req, []byte(`{"reasoning_effort":"none"}`))
	require.NoError(t, err)
	require.Nil(t, out.Thinking)
}

func TestClaudeBridgeEffortAliasRejectsUnsupportedNoneBeforeForwarding(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct{ path, fields string }{
		{"responses", `"input":"hi","reasoning_effort":"none"`},
		{"chat/completions", `"messages":[{"role":"user","content":"hi"}],"reasoning":{"effort":"none"}`},
		{"responses", `"messages":[{"role":"user","content":"hi"}],"reasoning":{"effort":"none"},"reasoning_effort":"high"`},
	} {
		body := `{"model":"alias",` + tc.fields + `}`
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+tc.path, strings.NewReader(body))
		account := newAnthropicAPIKeyAccountForTest()
		account.Credentials["model_mapping"] = map[string]any{"alias": "claude-sonnet-5-6"}
		upstream := &anthropicHTTPUpstreamRecorder{err: errors.New("unexpected upstream request")}
		svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream, rateLimitService: &RateLimitService{}}
		var err error
		if tc.path == "responses" {
			_, err = svc.ForwardAsResponses(t.Context(), c, account, []byte(body), nil)
		} else {
			_, err = svc.ForwardAsChatCompletions(t.Context(), c, account, []byte(body), nil)
		}
		require.ErrorContains(t, err, "reasoning effort")
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Nil(t, upstream.lastReq)
	}
}

func TestClaudeBridgeRejectsNonPositiveChatLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, fields := range []string{
		`"max_tokens":0`,
		`"max_tokens":-1`,
		`"max_tokens":512,"max_completion_tokens":0`,
		`"max_completion_tokens":-8`,
	} {
		body := `{"model":"public","messages":[{"role":"user","content":"hi"}],` + fields + `}`
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		account := newAnthropicAPIKeyAccountForTest()
		account.Credentials["model_mapping"] = map[string]any{"public": "claude-opus-4-8"}
		upstream := &anthropicHTTPUpstreamRecorder{err: errors.New("unexpected upstream request")}
		svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream, rateLimitService: &RateLimitService{}}
		_, err := svc.ForwardAsChatCompletions(t.Context(), c, account, []byte(body), nil)
		require.ErrorContains(t, err, "positive integer", fields)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Nil(t, upstream.lastReq)
	}
}
