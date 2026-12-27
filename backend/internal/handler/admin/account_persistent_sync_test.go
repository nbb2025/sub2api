package admin

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type persistentSyncRepo struct {
	service.AccountRepository
	accountID int64
	updates   map[string]any
}

func (r *persistentSyncRepo) UpdateExtra(_ context.Context, id int64, updates map[string]any) error {
	r.accountID, r.updates = id, updates
	return nil
}

func TestAccountHandlerSyncUpstreamModelsResponsesModesOnly(t *testing.T) {
	svc := &availableModelsAdminService{stubAdminService: newStubAdminService(), account: service.Account{
		ID: 61, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive,
		Credentials: map[string]any{"base_url": "https://relay.example/v1", "api_key": "demo-only"},
	}}
	repo := &persistentSyncRepo{}
	up := &syncUpstreamHTTPUpstream{resp: &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"gpt-6.3-astra","supports_persistent":true}]}`))}}
	testService := service.NewAccountTestService(repo, nil, nil, nil, nil, up, &config.Config{}, nil)
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, testService, nil, nil, nil, nil, nil)
	router := gin.New()
	router.POST("/api/v1/admin/accounts/:id/models/sync-upstream", handler.SyncUpstreamModels)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/61/models/sync-upstream?include=responses_modes", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.True(t, gjson.GetBytes(rec.Body.Bytes(), "data.responses_modes.persistent").Bool())
	require.NotContains(t, rec.Body.String(), "scope")
	require.NotContains(t, rec.Body.String(), "demo-only")
	require.Equal(t, svc.account.ID, repo.accountID)
	require.Len(t, repo.updates, 1)
	require.Contains(t, repo.updates, service.OpenAIResponsesModesExtraKey)
	svc.account.Extra = repo.updates
	require.NotContains(t, dto.AccountFromService(&svc.account).Extra, service.OpenAIResponsesModesExtraKey)
	require.Contains(t, svc.account.Extra, service.OpenAIResponsesModesExtraKey)
}
