package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestThinkingCatalogOrdinaryListAndRetrieve(t *testing.T) {
	const claude = `["low","medium","high","xhigh","max"]`
	const pro = `["medium","high","xhigh"]`
	for _, tc := range []struct {
		platform, model, ceiling, want string
	}{
		{service.PlatformAnthropic, "claude-opus-5-6", "", claude},
		{service.PlatformAnthropic, "claude-sonnet-5-6", "", claude},
		{service.PlatformAnthropic, "claude-sonnet-5-6[1m]", "high", `["low","medium","high"]`},
		{service.PlatformAnthropic, "claude-opus-5-5", "", ""},
		{service.PlatformOpenAI, "gpt-5.5-pro", "", pro},
		{service.PlatformOpenAI, "gpt-5.5-pro-2026-04-23", "", pro},
		{service.PlatformOpenAI, "gpt-5.5-pro", "high", `["medium","high"]`},
		{service.PlatformOpenAI, "gpt-5.5-pro", "low", `[]`},
		{service.PlatformOpenAI, "gpt-5.5", "", ""},
		{service.PlatformOpenAI, "gpt-5.5-proxy", "", ""},
	} {
		t.Run(tc.model+"/"+tc.ceiling, func(t *testing.T) {
			group := &service.Group{ID: 42, Platform: tc.platform, MaxReasoningEffort: tc.ceiling,
				ModelAllowlist: service.GroupModelAllowlist{Enabled: true, Models: []string{tc.model}}}
			h := newGatewayModelsHandlerForTest(&gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{
				group.ID: {{ID: 1, Type: service.AccountTypeAPIKey, Platform: tc.platform,
					Credentials: map[string]any{"model_mapping": map[string]any{tc.model: tc.model, "filtered": "filtered"}}}},
			}})
			get := func(id string, status int) string {
				t.Helper()
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
				c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{Group: group})
				if id != "" {
					c.Params = gin.Params{{Key: "model", Value: id}}
				}
				h.Models(c)
				require.Equal(t, status, w.Code, w.Body.String())
				return w.Body.String()
			}
			list := get("", 200)
			require.Equal(t, 1, int(gjson.Get(list, "data.#").Int()))
			entry := gjson.Get(list, "data.0")
			require.Equal(t, tc.model, entry.Get("id").String())
			require.Equal(t, tc.want, entry.Get("thinking_levels").Raw)
			require.JSONEq(t, entry.Raw, get(tc.model, 200))
			get("filtered", 404)
		})
	}
}

func TestThinkingCatalogPinnedLimitsAndETag(t *testing.T) {
	account := newPinnedCodexAccount(1, service.StatusActive, true, false)
	upstream := &codexModelsPinnedHTTPUpstream{bodies: map[int64]string{
		1: `{"data":[{"id":"gpt-5.5-pro","owned_by":"original"},{"id":"gpt-5.5-pro-2026-04-23","thinking_levels":["low","high"]},{"id":"gpt-5.5","other":true}]}`,
	}}
	h := newPinnedCodexTestHandler([]service.Account{account}, upstream, 1)
	group := &service.Group{ID: 91, Platform: service.PlatformOpenAI,
		CodexModelsManifestConfig: service.GroupCodexModelsManifestConfig{Enabled: true, AccountIDs: []int64{1}}}
	first := performOrdinaryPinnedModelsRequest(t, h, group, "/v1/models", "")
	require.Equal(t, 200, first.Code)
	require.Equal(t, `["medium","high","xhigh"]`, gjson.Get(first.Body.String(), "data.0.thinking_levels").Raw)
	require.Equal(t, "original", gjson.Get(first.Body.String(), "data.0.owned_by").String())
	require.Equal(t, `["high"]`, gjson.Get(first.Body.String(), "data.1.thinking_levels").Raw)
	require.False(t, gjson.Get(first.Body.String(), "data.2.thinking_levels").Exists())
	tag := first.Header().Get("ETag")
	require.NotEmpty(t, tag)
	restricted := *group
	restricted.ID++
	restricted.MaxReasoningEffort = "medium"
	second := performOrdinaryPinnedModelsRequest(t, h, &restricted, "/v1/models", tag)
	require.Equal(t, 200, second.Code)
	require.NotEqual(t, tag, second.Header().Get("ETag"))
	require.Equal(t, `["medium"]`, gjson.Get(second.Body.String(), "data.0.thinking_levels").Raw)
	require.Equal(t, `[]`, gjson.Get(second.Body.String(), "data.1.thinking_levels").Raw)
	require.Equal(t, 304, performOrdinaryPinnedModelsRequest(t, h, group, "/v1/models", tag).Code)
	require.Equal(t, first.Body.String(), performOrdinaryPinnedModelsRequest(t, h, group, "/v1/models", "").Body.String())
	require.Equal(t, []int64{1}, upstream.accountIDs())
}
