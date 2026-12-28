//go:build unit

package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/Wei-Shaw/sub2api/internal/pkg/oauth"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type oauthCopyAdminStub struct {
	*duplicateAccountAdminServiceStub
	proxy *service.Proxy
}

func (s *oauthCopyAdminStub) GetProxy(context.Context, int64) (*service.Proxy, error) {
	return s.proxy, nil
}

func (s *oauthCopyAdminStub) CopyOAuthAccount(ctx context.Context, id int64, input service.OAuthAccountCopyInput) (*service.Account, error) {
	s.calls++
	s.accountID, s.actorScope, s.operationKey = id, input.ActorScope, input.OperationKey
	proxyID := int64(9)
	identity, _, err := input.Exchange(ctx, &service.Account{
		Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, ProxyID: &proxyID,
		Credentials: map[string]any{"refresh_token": input.RefreshToken, "client_id": "mobile-client"},
	})
	if err != nil {
		return nil, err
	}
	s.created = true
	s.account = &service.Account{ID: 43, Name: "new account", Credentials: identity}
	return s.account, nil
}

type oauthCopyOpenAIClient struct {
	service.OpenAIOAuthClient
	rt, proxyURL, clientID string
}

func (s *oauthCopyOpenAIClient) RefreshTokenWithClientID(_ context.Context, rt, proxyURL, clientID string) (*openai.TokenResponse, error) {
	s.rt, s.proxyURL, s.clientID = rt, proxyURL, clientID
	return &openai.TokenResponse{AccessToken: "private-access", RefreshToken: "private-rotated", ExpiresIn: 3600}, nil
}

func TestCopyOAuthHandlerValidatesAndDeduplicatesEachRow(t *testing.T) {
	previous := service.DefaultIdempotencyCoordinator()
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(previous) })
	repo := &failOnceMarkSucceededRepo{memoryIdempotencyRepoStub: newMemoryIdempotencyRepoStub()}
	service.SetDefaultIdempotencyCoordinator(service.NewIdempotencyCoordinator(repo, service.DefaultIdempotencyConfig()))
	admin := &oauthCopyAdminStub{duplicateAccountAdminServiceStub: &duplicateAccountAdminServiceStub{},
		proxy: &service.Proxy{ID: 9, Protocol: "http", Host: "localhost", Port: 8080, Status: service.StatusActive}}
	client := &oauthCopyOpenAIClient{}
	provider := service.NewOpenAIOAuthService(nil, client)
	t.Cleanup(provider.Stop)
	h := &AccountHandler{adminService: admin, openaiOAuthService: provider}
	router := gin.New()
	router.POST("/api/v1/admin/accounts/:id/copy-oauth", h.CopyOAuth)
	call := func(id, body string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/"+id+"/copy-oauth", strings.NewReader(body))
		router.ServeHTTP(recorder, request)
		require.NotContains(t, recorder.Body.String(), "private")
		require.NotContains(t, recorder.Body.String(), "credentials")
		return recorder
	}

	const row = `{"refresh_token":" private-input ", "credentials":{"access_token":"private-injected"}}`
	require.Equal(t, 400, call("0", row).Code)
	require.Equal(t, 400, call("42", `{"refresh_token":" "}`).Code)
	require.Equal(t, 400, call("42", `{"refresh_token":"private-1\nprivate-2"}`).Code)
	require.Equal(t, 400, call("42", `{"refresh_token":`).Code)
	require.Zero(t, admin.calls)

	first := call("42", row)
	require.Equal(t, 200, first.Code)
	require.Contains(t, first.Body.String(), "new account")
	require.Equal(t, int64(42), admin.accountID)
	require.NotContains(t, admin.operationKey, "private")
	require.Equal(t, "mobile-client", client.clientID)
	require.Equal(t, "private-input", client.rt)
	require.Equal(t, "http://localhost:8080", client.proxyURL)
	require.Equal(t, "private-rotated", admin.account.GetCredential("refresh_token"))
	retry := call("42", `{"refresh_token":"private-input"}`)
	require.Equal(t, 200, retry.Code)
	require.Equal(t, "true", retry.Header().Get("X-Idempotency-Replayed"))
	require.Equal(t, 1, admin.calls)

	repo.failNext = true
	next := call("42", `{"refresh_token":"private-different"}`)
	require.Equal(t, 200, next.Code)
	require.Equal(t, "true", next.Header().Get("X-Idempotency-Recovered"))
	require.Equal(t, 2, admin.calls)
	require.Equal(t, admin.operationKey, admin.recoverKey)
	require.Equal(t, admin.actorScope, admin.recoverScope)

	admin.proxy = nil
	require.Equal(t, 400, call("42", `{"refresh_token":"private-no-proxy"}`).Code)
	require.Equal(t, "private-different", client.rt, "unavailable proxy must not fall back to direct exchange")
}

type oauthCopyClaudeClient struct{ service.ClaudeOAuthClient }

func (oauthCopyClaudeClient) RefreshToken(context.Context, string, string) (*oauth.TokenResponse, error) {
	return &oauth.TokenResponse{AccessToken: "new-at", ExpiresIn: 3600,
		Organization: &oauth.OrgInfo{UUID: "new-org"},
		Account:      &oauth.AccountInfo{UUID: "new-id", EmailAddress: "new@example.com"}}, nil
}

func TestCopyOAuthClaudeIdentityFromRefresh(t *testing.T) {
	provider := service.NewOAuthService(nil, oauthCopyClaudeClient{})
	t.Cleanup(provider.Stop)
	h := &AccountHandler{oauthService: provider}
	creds, extra, err := h.exchangeOAuthCopy(context.Background(), &service.Account{
		Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth, Credentials: map[string]any{"refresh_token": "new"},
	})
	require.NoError(t, err)
	require.Equal(t, "new-at", creds["access_token"])
	require.Equal(t, map[string]any{"org_uuid": "new-org", "account_uuid": "new-id", "email_address": "new@example.com"}, extra)
}

type oauthCopyGeminiClient struct {
	service.GeminiOAuthClient
	oauthType, rt, proxy string
}

func (s *oauthCopyGeminiClient) RefreshToken(_ context.Context, oauthType, rt, proxy string) (*geminicli.TokenResponse, error) {
	s.oauthType, s.rt, s.proxy = oauthType, rt, proxy
	return &geminicli.TokenResponse{AccessToken: "new-at", ExpiresIn: 3600}, nil
}

func TestCopyOAuthGeminiUsesSelectedClientAndResolvedProxy(t *testing.T) {
	client := &oauthCopyGeminiClient{}
	provider := service.NewGeminiOAuthService(nil, client, nil, nil, nil)
	t.Cleanup(provider.Stop)
	proxy := &service.Proxy{ID: 9, Protocol: "http", Host: "localhost", Port: 8080, Status: service.StatusActive}
	h := &AccountHandler{adminService: &oauthCopyAdminStub{proxy: proxy}, geminiOAuthService: provider}
	creds, _, err := h.exchangeOAuthCopy(context.Background(), &service.Account{
		Platform: service.PlatformGemini, Type: service.AccountTypeOAuth, ProxyID: &proxy.ID,
		Credentials: map[string]any{"refresh_token": "new-rt", "oauth_type": "ai_studio"},
	})
	require.NoError(t, err)
	require.Equal(t, proxy.URL(), client.proxy)
	require.Equal(t, "ai_studio", client.oauthType)
	require.Equal(t, "new-rt", client.rt)
	require.Equal(t, "ai_studio", creds["oauth_type"])
	require.Equal(t, "new-at", creds["access_token"])
}

func TestCopyOAuthGrokUsesNewIdentity(t *testing.T) {
	provider := service.NewGrokOAuthService(nil, &grokOAuthHandlerClient{})
	t.Cleanup(provider.Stop)
	h := &AccountHandler{grokOAuthService: provider}
	creds, _, err := h.exchangeOAuthCopy(context.Background(), &service.Account{
		Platform: service.PlatformGrok, Type: service.AccountTypeOAuth,
		Credentials: map[string]any{"refresh_token": "new-rt", "client_id": "selected-client"},
	})
	require.NoError(t, err)
	require.Equal(t, "access-token", creds["access_token"])
	require.Equal(t, "refresh-token", creds["refresh_token"])
	require.Equal(t, "selected-client", creds["client_id"])
}
