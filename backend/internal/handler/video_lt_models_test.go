package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type unavailableVideoLTRepository struct {
	*gatewayModelsAccountRepoStub
}

func (unavailableVideoLTRepository) ListSchedulableByGroupID(context.Context, int64) ([]service.Account, error) {
	return nil, errors.New("private database error")
}

func TestVideoLTCatalogFailureNeverAdvertisesDefaultIDs(t *testing.T) {
	h := newGatewayModelsHandlerForTest(unavailableVideoLTRepository{&gatewayModelsAccountRepoStub{}})
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{Group: &service.Group{ID: 46, Platform: service.PlatformHFsyAPI}})
	h.Models(c)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.NotContains(t, rec.Body.String(), "private database error")
	require.NotContains(t, rec.Body.String(), "sd-2")
}

func TestVideoLTModelDiscoveryUsesOnlyResolvedPublicNames(t *testing.T) {
	const groupID int64 = 76
	const platform = service.PlatformHFsyAPI
	account := func(id int64, provider string, alias string, target string) service.Account {
		return service.Account{ID: id, Platform: provider, Type: service.AccountTypeAPIKey, Credentials: map[string]any{
			"api_key": "internal-key", "model_mapping": map[string]any{alias: target},
		}}
	}
	video := account(1, platform, "our-film", "sd-2.6-flash-720-fixed")
	other := account(2, platform, "our-clip", "happywan-1080-nv")
	chat := account(3, service.PlatformOpenAI, "our-chat", "gpt-5")
	conflict := account(4, platform, "our-film", "kling-4.5-480")
	route := &gatewayModelsRouteRepoStub{routes: []service.CompositeModelRoute{
		{PublicModel: "our-alias", TargetPlatform: platform, UpstreamModel: "our-clip", MatchType: service.CompositeRouteMatchExact, Enabled: true},
	}}
	type row struct {
		ID    string                       `json:"id"`
		Owner string                       `json:"owned_by"`
		Video *service.VideoLTCapabilities `json:"video_capabilities"`
	}
	lookup := func(groupPlatform string, accounts []service.Account, model string, routes ...service.CompositeModelRouteRepository) map[string]row {
		t.Helper()
		repo := &gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{groupID: accounts}}
		h := newGatewayModelsHandlerForTest(repo, routes...)
		for i := 0; i < 2; i++ {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
			if model != "" {
				c.Params = gin.Params{{Key: "model", Value: model}}
			}
			c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{Group: &service.Group{ID: groupID, Platform: groupPlatform}})
			h.Models(c)
			require.Equal(t, http.StatusOK, rec.Code)
			body := rec.Body.Bytes()
			for _, private := range []string{"internal-key", "sd-2.6-flash-720-fixed", "happywan-1080-nv", "model_mapping", "kling-4.5-480"} {
				require.NotContains(t, string(body), private)
			}
			var response struct {
				Data []row `json:"data"`
			}
			if model != "" {
				var r row
				require.NoError(t, json.Unmarshal(body, &r))
				response.Data = []row{r}
			} else {
				require.NoError(t, json.Unmarshal(body, &response))
			}
			if i == 1 {
				out := map[string]row{}
				for _, r := range response.Data {
					out[r.ID] = r
				}
				return out
			}
		}
		return nil
	}
	direct := lookup(platform, []service.Account{video, other}, "")
	require.Len(t, direct, 2)
	v := direct["our-film"].Video
	require.NotNil(t, v)
	require.True(t, v.PerRequest)
	require.Equal(t, 1, v.Version)
	require.Equal(t, "720p", v.Resolution)
	require.Equal(t, 10, v.Counts["image"])
	require.Equal(t, 5, v.Counts["video"])
	require.Equal(t, []string{"edit"}, v.SourceModes)
	require.Equal(t, 30, v.Files["video"].TotalSeconds)
	require.Equal(t, int64(20_000_000), v.Files["image"].RecommendedBytes)
	require.Equal(t, 400, direct["our-clip"].Video.Files["image"].MinShortEdge)
	require.NotContains(t, direct["our-clip"].Video.Files, "video")
	require.Equal(t, direct["our-film"], lookup(platform, []service.Account{video, other}, "our-film")["our-film"])
	require.Empty(t, lookup(platform, []service.Account{video, conflict}, ""))
	mixed := lookup(service.PlatformComposite, []service.Account{video, other, chat}, "", route)
	require.Equal(t, direct["our-film"], mixed["our-film"])
	require.Equal(t, direct["our-clip"].Video, mixed["our-alias"].Video)
	require.Contains(t, mixed, "our-chat")
	require.Nil(t, mixed["our-chat"].Video)
	ambiguous := lookup(service.PlatformComposite, []service.Account{video, account(5, service.PlatformOpenAI, "our-film", "chat")}, "")
	require.Nil(t, ambiguous["our-film"].Video)
}
