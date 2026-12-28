package admin

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// CopyOAuth handles one row of a batch. This bounds each exchange independently
// and allows failed rows to be resubmitted without replaying successful rows.
// POST /api/v1/admin/accounts/:id/copy-oauth
func (h *AccountHandler) CopyOAuth(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid account ID")
		return
	}
	var req struct {
		RefreshToken string `json:"refresh_token"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid OAuth request")
		return
	}
	rt := strings.TrimSpace(req.RefreshToken)
	if rt == "" || strings.ContainsAny(rt, " \t\r\n") {
		response.ErrorFrom(c, infraerrors.BadRequest("OAUTH_COPY_INVALID_RT", "one refresh token is required"))
		return
	}

	// A retry (even after a browser reload) must not consume a rotating RT twice.
	// Never put plaintext credentials in the operation key, response or audit body.
	actor := "oauth-copy:" + adminActorScope(c)
	key := service.HashIdempotencyKey(rt)
	present := func(account *service.Account) gin.H {
		return gin.H{"id": account.ID, "name": account.Name}
	}
	result, err := executeAdminIdempotentWithKey(c, "admin.accounts.copy-oauth", key, id,
		service.DefaultWriteIdempotencyTTL(), 2*time.Minute, func(ctx context.Context) (any, error) {
			account, err := h.adminService.CopyOAuthAccount(ctx, id, service.OAuthAccountCopyInput{
				ActorScope: actor, OperationKey: key, RefreshToken: rt, Exchange: h.exchangeOAuthCopy,
			})
			if err != nil {
				return nil, err
			}
			h.scheduleGrokImportProbe(account)
			return present(account), nil
		})
	if err != nil {
		reason := infraerrors.Reason(err)
		if reason == service.ErrIdempotencyInProgress.Reason || reason == service.ErrIdempotencyStoreUnavail.Reason {
			if recovered, lookupErr := h.adminService.RecoverDuplicateAccount(c.Request.Context(), id, actor, key); lookupErr == nil && recovered != nil {
				c.Header("X-Idempotency-Recovered", "true")
				response.Success(c, present(recovered))
				return
			}
		}
		response.ErrorFrom(c, err)
		return
	}
	if result.Replayed {
		c.Header("X-Idempotency-Replayed", "true")
	}
	response.Success(c, result.Data)
}

func (h *AccountHandler) exchangeOAuthCopy(ctx context.Context, pending *service.Account) (map[string]any, map[string]any, error) {
	var proxyURL string
	if pending.ProxyID != nil {
		proxy, err := h.adminService.GetProxy(ctx, *pending.ProxyID)
		if err != nil || proxy == nil || !proxy.IsActive() || proxy.IsExpired(time.Now()) {
			return nil, nil, infraerrors.BadRequest("OAUTH_COPY_PROXY_UNAVAILABLE", "the configured proxy is unavailable")
		}
		proxyURL = proxy.URL()
	}

	rt := pending.GetCredential("refresh_token")
	extra := make(map[string]any)
	set := func(key, value string) {
		if value != "" {
			extra[key] = value
		}
	}
	switch {
	case pending.Platform == service.PlatformOpenAI && h.openaiOAuthService != nil:
		clientID := strings.TrimSpace(pending.GetCredential("client_id"))
		if clientID == "" {
			clientID = openai.ClientID
		}
		token, err := h.openaiOAuthService.RefreshTokenWithClientID(ctx, rt, proxyURL, clientID)
		if err != nil {
			return nil, nil, err
		}
		set("email", token.Email)
		set("privacy_mode", token.PrivacyMode)
		return h.openaiOAuthService.BuildAccountCredentials(token), extra, nil
	case pending.Platform == service.PlatformAnthropic && h.oauthService != nil:
		token, err := h.oauthService.RefreshToken(ctx, rt, proxyURL)
		if err != nil {
			return nil, nil, err
		}
		set("account_uuid", token.AccountUUID)
		set("org_uuid", token.OrgUUID)
		set("email_address", token.EmailAddress)
		return service.BuildClaudeAccountCredentials(token), extra, nil
	case pending.Platform == service.PlatformGemini && h.geminiOAuthService != nil:
		// No previous project, tier or storage snapshot: discover them for this RT.
		token, err := h.geminiOAuthService.RefreshAccountTokenWithProxy(ctx, pending, proxyURL)
		if err != nil {
			return nil, nil, err
		}
		return h.geminiOAuthService.BuildAccountCredentials(token), token.Extra, nil
	case pending.Platform == service.PlatformAntigravity && h.antigravityOAuthService != nil:
		token, err := h.antigravityOAuthService.ValidateRefreshTokenWithProxy(ctx, rt, proxyURL)
		if err != nil {
			return nil, nil, err
		}
		set("privacy_mode", token.PrivacyMode)
		return h.antigravityOAuthService.BuildAccountCredentials(token), extra, nil
	case pending.Platform == service.PlatformGrok && h.grokOAuthService != nil:
		if pending.GetCredential("client_id") == "" {
			pending.Credentials["client_id"] = xai.EffectiveClientID()
		}
		token, err := h.grokOAuthService.RefreshAccountToken(ctx, pending)
		if err != nil {
			return nil, nil, err
		}
		return h.grokOAuthService.BuildAccountCredentials(token), nil, nil
	default:
		return nil, nil, errors.New("OAuth provider unavailable")
	}
}
