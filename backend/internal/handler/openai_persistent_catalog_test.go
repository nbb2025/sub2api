package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGatewayModelsPersistentCapabilityIsPerKeyAndFinalPublicName(t *testing.T) {
	const model = "gpt-6.3-astra"
	official := service.Account{ID: 1, Status: service.StatusActive, Schedulable: true, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "fixture-only", "base_url": "https://api.openai.com/v1", "model_mapping": map[string]any{"public": model, model: "gpt-6.2-astra", "gpt-5.5-pro": "gpt-5.5-pro"}}}
	thirdParty := official
	thirdParty.ID = 2
	thirdParty.Credentials = map[string]any{"api_key": "fixture-only", "base_url": "https://relay.example/v1", "model_mapping": map[string]any{"public": model}}
	group := &service.Group{ID: 501, Platform: service.PlatformOpenAI, Status: service.StatusActive, ModelAllowlist: service.GroupModelAllowlist{Enabled: true, Models: []string{"public", model, "gpt-5.5-pro"}}}
	key := &service.APIKey{Group: group, GroupID: &group.ID, Status: service.StatusActive}
	repo := &gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{501: {official}, 502: {thirdParty}, 503: {{ID: 3, Status: service.StatusActive, Schedulable: true, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture-only"}}}}}
	h := newGatewayModelsHandlerForTest(repo)
	get := func(id string) string {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		if id != "" {
			c.Params = gin.Params{{Key: "model", Value: id}}
		}
		c.Set(string(middleware2.ContextKeyAPIKey), key)
		h.Models(c)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		return rec.Body.String()
	}
	list := get("")
	require.True(t, gjson.Get(list, `data.#(id=="public").supports_persistent`).Bool())
	require.False(t, gjson.Get(list, `data.#(id=="gpt-6.3-astra").supports_persistent`).Exists(), "actual target wins")
	require.False(t, gjson.Get(list, `data.#(id=="public").thinking_levels`).Exists(), "persistent is not an effort")
	require.JSONEq(t, `["medium","high","xhigh"]`, gjson.Get(list, `data.#(id=="gpt-5.5-pro").thinking_levels`).Raw)
	require.True(t, gjson.Get(get("public"), "supports_persistent").Bool())
	group.MaxReasoningEffort = "max"
	require.NotContains(t, get(""), "supports_persistent")
	group.MaxReasoningEffort = ""
	group.ID = 502
	require.NotContains(t, get(""), "supports_persistent")
	group.ID = 503
	group.ModelAllowlist = service.GroupModelAllowlist{}
	require.True(t, gjson.Get(get(model), "supports_persistent").Bool(), "default catalogue observes the same policy")
	key.Status = service.StatusAPIKeyDisabled
	require.NotContains(t, get(model), "supports_persistent")
	group.ID = 504
	key.Status = service.StatusActive
	require.NotContains(t, get(""), "supports_persistent", "no candidate must not trust the default catalogue")
}
