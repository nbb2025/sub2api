package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type claude56AdminSettingsRepo struct{ settingHandlerRepoStub }

func (r *claude56AdminSettingsRepo) Set(ctx context.Context, key, value string) error {
	return r.SetMultiple(ctx, map[string]string{key: value})
}

func TestClaude56ThinkingAdminSettings(t *testing.T) {
	const old = `{"enabled":true,"thinking_signature_enabled":true}`
	const defaults = `{"convert_disabled":false,"repair_display":false}`
	repo := &claude56AdminSettingsRepo{}
	repo.values = map[string]string{service.SettingKeyRectifierSettings: old}
	h := &SettingHandler{settingService: service.NewSettingService(repo, nil)}
	request := func(payload string, status int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		const path = "/api/v1/admin/settings/claude56-thinking"
		if payload == "" {
			c.Request = httptest.NewRequest(http.MethodGet, path, nil)
			h.GetClaude56ThinkingSettings(c)
		} else {
			c.Request = httptest.NewRequest(http.MethodPut, path, strings.NewReader(payload))
			h.UpdateClaude56ThinkingSettings(c)
		}
		require.Equal(t, status, rec.Code, rec.Body.String())
		return gjson.Get(rec.Body.String(), "data").Raw
	}
	require.JSONEq(t, defaults, request("", 200))
	require.Len(t, repo.values, 1)
	for _, payload := range []string{`{"convert_disabled":true,"repair_display":false}`, `{"convert_disabled":false,"repair_display":true}`, defaults} {
		require.JSONEq(t, payload, request(payload, 200))
		require.JSONEq(t, payload, request("", 200))
		require.Equal(t, old, repo.values[service.SettingKeyRectifierSettings])
		require.Len(t, repo.values, 2)
	}
	for _, invalid := range []string{`{}`, `{"convert_disabled":true}`, `{"convert_disabled":null,"repair_display":true}`, `{"convert_disabled":"true","repair_display":false}`} {
		request(invalid, 400)
		require.JSONEq(t, defaults, request("", 200))
	}
}
