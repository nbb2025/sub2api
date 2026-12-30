//go:build unit

package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func outputFixture(n int) string {
	return fmt.Sprintf(`{
		"google":{"id":"google","models":{
			"gemini-4-neon":{"id":"gemini-4-neon","modalities":{"output":["text"]},"limit":{"context":1048576,"input":1000000,"output":%d}},
			"gemini-false":{"id":"gemini-other","modalities":{"output":["text"]},"limit":{"context":64000,"output":8192}},
			"gemini-oversized":{"id":"gemini-oversized","modalities":{"output":["text"]},"limit":{"context":1000,"output":64000}},
			"gemini-image":{"id":"gemini-image","modalities":{"output":["text","image"]},"limit":{"context":64000,"output":8192}},
			"gemini-bad":{"id":"gemini-bad","modalities":{"output":["text"]},"limit":{"context":64000,"output":"8192"}},
			"gemini-missing":{"id":"gemini-missing","modalities":{"output":["text"]},"limit":{"context":64000}},
			"gemini-old":{"id":"gemini-old","status":"deprecated","modalities":{"output":["text"]},"limit":{"context":64000,"output":8192}}
		}},
		"openai":{"id":"openai","models":{
			"gpt-4.1":{"id":"gpt-4.1","modalities":{"output":["text"]},"limit":{"context":1000000,"output":32768}},
			"claude-other":{"id":"claude-other","modalities":{"output":["text"]},"limit":{"context":1000000,"output":8192}}
		}},
		"anthropic":{"id":"anthropic","models":{
			"claude-opus-4-8":{"id":"claude-opus-4-8","modalities":{"output":["text"]},"limit":{"context":1000000,"output":128000}},
			"claude-new":{"id":"claude-new","modalities":{"output":["text"]},"limit":{"context":1000000,"output":64000}}
		}},
		"minimax":{"id":"minimax","models":{"MiniMax-example":{"id":"MiniMax-example","modalities":{"output":["text"]},"limit":{"context":1000000,"output":51200}}}},
		"reseller":{"id":"reseller","models":{"gemini-4-neon":{"id":"gemini-4-neon","modalities":{"output":["text"]},"limit":{"context":1048576,"output":1}}}}
	}`, n)
}

func seedOutputFixture(t *testing.T) {
	t.Helper()
	limits, err := parseOutputCatalog([]byte(outputFixture(65536)))
	require.NoError(t, err)
	previous := publicOutputLimits.current.Swap(&outputSnapshot{limits: limits, expires: time.Now().Add(time.Hour)})
	t.Cleanup(func() { publicOutputLimits.current.Store(previous) })
}

func TestModelsDevOutputCatalog(t *testing.T) {
	seedOutputFixture(t)
	require.Equal(t, 65536, CatalogOutputTokens("gemini-4-neon"))
	require.Equal(t, 51200, CatalogOutputTokens("minimax-example"))
	require.Equal(t, 32768, CatalogOutputTokens("gpt-4.1"))
	for _, id := range []string{"gemini-4-neon-2026", "other/gemini-4-neon", "gemini-old", "gemini-image", "gemini-missing", "gemini-bad", "gemini-false", "gemini-oversized", "claude-other", "alias"} {
		require.Zero(t, CatalogOutputTokens(id), id)
	}
	require.True(t, isClaudeOutputTarget("claude-new"))
	for _, value := range []int{-1, 0, 1048577} {
		_, err := parseOutputCatalog([]byte(outputFixture(value)))
		require.Error(t, err)
	}
	publicOutputLimits.current.Store(&outputSnapshot{limits: map[string]int{"gemini-4-neon": 65536}, expires: time.Now().Add(-time.Minute)})
	require.Zero(t, CatalogOutputTokens("gemini-4-neon"))
	require.Equal(t, 32768, defaultBridgeLimit(nil, "claude-opus-4-8", claudeCompatOutputTokens))
}

func TestModelsDevOutputRefresh(t *testing.T) {
	var registry outputRegistry
	status, body := http.StatusOK, outputFixture(65536)
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, http.MethodGet, req.Method)
		require.Equal(t, modelsDevRegistryURL, req.URL.String())
		require.Nil(t, req.Body)
		require.Equal(t, http.Header{"Accept": {"application/json"}}, req.Header)
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	require.NoError(t, registry.fetch(t.Context(), client))
	saved := registry.current.Load()
	require.Equal(t, 65536, saved.limits["gemini-4-neon"])
	for _, entry := range []struct {
		code     int
		response string
	}{
		{503, "busy"}, {200, ""}, {200, "{}"}, {200, `{"google":{"id":"google"}}`}, {200, outputFixture(8192) + " trailing data"},
		{200, strings.Replace(outputFixture(8192), `"id":"anthropic"`, `"id":"other"`, 1)},
	} {
		status, body = entry.code, entry.response
		require.Error(t, registry.fetch(t.Context(), client))
		require.Same(t, saved, registry.current.Load())
	}
	status, body = 200, outputFixture(98304)
	require.NoError(t, registry.fetch(t.Context(), client))
	require.Equal(t, 98304, registry.current.Load().limits["gemini-4-neon"])
	require.Equal(t, 65536, saved.limits["gemini-4-neon"])
}

func TestModelsDevOutputMappedLimits(t *testing.T) {
	seedOutputFixture(t)
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, target, fields string
		channel, want        int
	}{
		{"mapped native", "gemini-4-neon", "", 0, 65536},
		{"smaller channel", "gemini-4-neon", "", 16384, 16384},
		{"larger channel", "gemini-4-neon", "", 1048576, 65536},
		{"caller wins", "gemini-4-neon", `,"max_tokens":17`, 16384, 17},
		{"no fuzzy match", "gemini-4-neon-private", "", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"alias","messages":[{"role":"user","content":"hi"}]` + tc.fields + `}`)
			c, _ := newAntigravityCompatContext(http.MethodPost, "/v1/chat/completions", body)
			account := geminiCompatThinkingTestAccount()
			account.Credentials["model_mapping"] = map[string]any{"alias": tc.target}
			account.Extra = map[string]any{UpstreamModelMetadataExtraKey: map[string]any{"models": map[string]any{tc.target: map[string]any{"max_output_tokens": float64(tc.channel)}}}}
			upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`))}}}
			svc := &GeminiMessagesCompatService{httpUpstream: upstream, cfg: &config.Config{}}
			_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body)
			require.NoError(t, err)
			require.Len(t, upstream.requestBodies, 1)
			value := gjson.GetBytes(upstream.requestBodies[0], "generationConfig.maxOutputTokens")
			require.Equal(t, tc.want > 0, value.Exists())
			require.Equal(t, int64(tc.want), value.Int())
		})
	}
	for _, tc := range []struct {
		name, target, fields string
		channel, want        int
	}{
		{"mapped native", "claude-opus-4-8", "", 0, 128000},
		{"smaller channel", "claude-opus-4-8", "", 24000, 24000},
		{"caller wins", "claude-opus-4-8", `,"max_output_tokens":1200`, 24000, 1200},
		{"new registry ID", "claude-new", "", 0, 64000},
		{"no metadata", "claude-sonnet-4-5", "", 0, 32768},
	} {
		t.Run("claude/"+tc.name, func(t *testing.T) {
			body := []byte(`{"model":"alias","input":"hi","stream":true` + tc.fields + `}`)
			c, _ := newAntigravityCompatContext(http.MethodPost, "/v1/responses", body)
			account := newAnthropicAPIKeyAccountForTest()
			account.Credentials["model_mapping"] = map[string]any{"alias": tc.target}
			account.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{tc.target: {ID: tc.target, MaxOutputTokens: int64(tc.channel)}}})
			upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{nativeAnthropicStreamResponse()}}
			svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream, rateLimitService: &RateLimitService{}}
			_, err := svc.ForwardAsResponses(t.Context(), c, account, body, nil)
			require.NoError(t, err)
			require.Len(t, upstream.requestBodies, 1)
			require.Equal(t, int64(tc.want), gjson.GetBytes(upstream.requestBodies[0], "max_tokens").Int())
		})
	}
}
