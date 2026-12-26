//go:build unit

package service

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponsesChatAttachmentGateway(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const attachments = `{"type":"input_file","filename":"p.pdf","file_data":"data:application/pdf;base64,JVBERi0xLjcK"},{"type":"input_audio","audio_url":"data:audio/wav;base64,QUJD"}`
	const want = `[{"type":"text","text":"before"},{"type":"file","file":{"filename":"p.pdf","file_data":"data:application/pdf;base64,JVBERi0xLjcK"}},{"type":"input_audio","input_audio":{"format":"wav","data":"QUJD"}},{"type":"text","text":"after"}]`
	for _, path := range []string{"/v1/responses", "/v1/chat/completions"} {
		for _, stream := range []bool{false, true} {
			for _, tt := range []struct {
				name, parts        string
				invalid, heartbeat bool
			}{
				{"inline", attachments, false, false},
				{"duplicate input", attachments, true, false},
				{"bad file", `{"type":"input_file","file_url":"https://private.invalid/file.pdf"}`, true, false},
				{"bad audio", `{"type":"input_audio","audio_url":"data:audio/webm;base64,QUJD"}`, true, false},
				{"after heartbeat", `{"type":"input_audio","audio_url":"https://private.invalid/rec"}`, true, true},
			} {
				if tt.heartbeat && !stream {
					continue
				}
				t.Run(fmt.Sprintf("%s/stream=%t/%s", path, stream, tt.name), func(t *testing.T) {
					model := "gpt-6.3-astra"
					if path == "/v1/chat/completions" {
						model = "glm-4.7"
					}
					body := []byte(fmt.Sprintf(`{"model":%q,"input":[{"role":"user","content":[{"type":"input_text","text":"before"},%s,{"type":"input_text","text":"after"}]}],"stream":%t}`, model, tt.parts, stream))
					if tt.name == "duplicate input" {
						body = bytes.Replace(body, []byte(`,"stream":`), []byte(`,"input":"before only","stream":`), 1)
					}
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
					c.Request.Header.Set("Content-Type", "application/json")
					if tt.heartbeat {
						c.Writer.Header().Set("Content-Type", "text/event-stream")
						_, err := c.Writer.WriteString(": keepalive\n\n")
						require.NoError(t, err)
						c.Writer.Flush()
					}
					upstream := &httpUpstreamRecorder{resp: chatObservationResponse(t, stream, model, false, false, false)}
					svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
					var result *OpenAIForwardResult
					var err error
					if path == "/v1/responses" {
						result, err = svc.Forward(context.Background(), c, forceChatResponsesFallbackAccount(), body)
					} else {
						account := adaptiveProtocolTestAccount(PlatformZhipu, map[string]any{APIProtocolChatCompletions: "http://chat.example"})
						result, err = svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
					}
					if !tt.invalid {
						require.NoError(t, err)
						require.Len(t, upstream.requests, 1)
						require.Equal(t, "/v1/chat/completions", upstream.lastReq.URL.Path)
						require.JSONEq(t, want, gjson.GetBytes(upstream.lastBody, "messages.0.content").Raw)
						require.Equal(t, stream, gjson.GetBytes(upstream.lastBody, "stream").Bool())
						require.NotNil(t, result)
						require.Equal(t, 20, result.Usage.InputTokens)
						require.Equal(t, 10, result.Usage.OutputTokens)
						require.Contains(t, rec.Body.String(), "observed response")
						if stream && path == "/v1/responses" {
							require.Contains(t, rec.Body.String(), "response.completed")
						}
						if stream && path == "/v1/chat/completions" {
							require.Contains(t, rec.Body.String(), "[DONE]")
						}
						return
					}
					require.Error(t, err)
					require.Nil(t, result)
					require.Empty(t, upstream.requests)
					payload := rec.Body.String()
					require.NotContains(t, payload, "private")
					require.NotContains(t, payload, "QUJD")
					require.NotContains(t, payload, "response.completed")
					if !tt.heartbeat {
						require.Equal(t, http.StatusBadRequest, rec.Code)
						require.Equal(t, "invalid_request_error", gjson.Get(payload, "error.type").String())
						require.NotEmpty(t, gjson.Get(payload, "error.message").String())
						return
					}
					require.Equal(t, http.StatusOK, rec.Code)
					require.Equal(t, 1, strings.Count(payload, "data: "))
					_, data, _ := strings.Cut(payload, "data: ")
					require.True(t, gjson.Valid(data))
					if path == "/v1/responses" {
						require.Equal(t, "response.failed", gjson.Get(data, "type").String())
						require.Equal(t, "invalid_request_error", gjson.Get(data, "response.error.code").String())
					} else {
						require.Equal(t, "invalid_request_error", gjson.Get(data, "error.type").String())
					}
				})
			}
		}
	}
}
