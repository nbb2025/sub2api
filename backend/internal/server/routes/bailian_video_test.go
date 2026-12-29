package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestBailianNativeRoutesRegistered(t *testing.T) {
	router := newGatewayRoutesTestRouter(service.PlatformBailian)
	registered := map[string]bool{}
	for _, route := range router.Routes() {
		registered[route.Method+" "+route.Path] = true
	}
	for _, tc := range []struct{ method, path string }{{http.MethodPost, "/v1/videos/generations"}, {http.MethodGet, "/v1/videos/:request_id"}, {http.MethodGet, "/v1/models"}, {http.MethodPost, service.BailianVideoCreatePath}, {http.MethodGet, "/api/v1/tasks/:task_id"}, {http.MethodGet, "/api/v1/models"}} {
		require.True(t, registered[tc.method+" "+tc.path], tc.method+" "+tc.path)
	}
}

func TestBailianCompositeCreateRequiresPairedNativeQueryRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	const groupID int64 = 27
	resolver := service.NewCompositeRouteResolver(compositeRouteRepoStub{routes: []service.CompositeModelRoute{{
		GroupID: groupID, PublicModel: "wan-alias", MatchType: service.CompositeRouteMatchExact,
		TargetPlatform: service.PlatformBailian, UpstreamModel: "wan3.0-video", Enabled: true,
	}}})
	keyAuth := servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
		id := groupID
		c.Set(string(servermiddleware.ContextKeyAPIKey), &service.APIKey{GroupID: &id, Group: &service.Group{ID: id, Platform: service.PlatformComposite}})
		c.Next()
	})
	RegisterGatewayRoutes(router, &handler.Handlers{Gateway: &handler.GatewayHandler{},
		OpenAIGateway: &handler.OpenAIGatewayHandler{}, AsyncImage: handler.NewAsyncImageHandler(nil, nil)},
		keyAuth, nil, nil, nil, nil, resolver, &config.Config{Gateway: config.GatewayConfig{MaxBodySize: 1 << 20}})

	const body = `{"model":"wan-alias","input":{"prompt":"waves"}}`
	rejected := httptest.NewRecorder()
	router.ServeHTTP(rejected, httptest.NewRequest(http.MethodPost, "/v1/videos/generations", strings.NewReader(body)))
	require.Equal(t, http.StatusNotFound, rejected.Code, rejected.Body.String())
	require.Contains(t, rejected.Body.String(), service.BailianVideoCreatePath)
	require.Contains(t, rejected.Body.String(), "/api/v1/tasks/{task_id}")

	for _, route := range []struct{ method, path, body string }{
		{http.MethodPost, service.BailianVideoCreatePath, body},
		{http.MethodGet, "/api/v1/tasks/wan-task", ""},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(route.method, route.path, strings.NewReader(route.body)))
		require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), "User context not found", "native requests reached the handler's authentication check")
	}
}

func TestBailianV1VideoRoutesDispatchToGateway(t *testing.T) {
	router := newGatewayRoutesTestRouter(service.PlatformBailian)
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/v1/videos/generations"},
		{http.MethodGet, "/v1/videos/wan-task"},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{"model":"wan3.0-video","input":{"prompt":"waves"}}`)))
		// The test router deliberately supplies no user context. Reaching the
		// gateway's context check proves Bailian passed the platform gate.
		require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), "User context not found")
	}
}
