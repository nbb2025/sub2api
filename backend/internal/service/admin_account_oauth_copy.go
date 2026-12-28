package service

import (
	"context"
	"errors"
	"maps"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/google/uuid"
)

// Only the provider adapter can supply an identity. It receives a fresh, unsaved
// account with the submitted RT, proxy and OAuth client selection, never the source.
type OAuthAccountCopyInput struct {
	ActorScope   string
	OperationKey string
	RefreshToken string
	Exchange     func(context.Context, *Account) (credentials, extra map[string]any, err error)
}

// Both JSON columns mix editable settings, credentials and provider observations.
// Opt in settings explicitly so a new token, identity or runtime field cannot
// accidentally become part of the template.
var oauthCopyCredentialSettings = []string{
	"model_mapping", "model_whitelist", "compact_model_mapping", accountSchedulingThresholdCredentialKey,
	"intercept_warmup_requests", "temp_unschedulable_enabled", "temp_unschedulable_rules",
	"custom_error_codes_enabled", "custom_error_codes", "pool_mode", "pool_mode_retry_count", "pool_mode_retry_status_codes",
	"base_url", "user_agent", credKeyHeaderOverrideEnabled, credKeyHeaderOverrides, openAIEndpointCapabilitiesCredentialKey,
	"auto_detect_project_id", GeminiExplicitCacheUpstreamCredentialKey, GeminiExplicitCacheUpstreamMaxTTLCredentialKey,
	antigravityProjectIDFallbackCredentialKey,
}

var oauthCopyExtraSettings = []string{
	AccountExtraUpstreamRequestIDHeader, "allowed_models", "image_input_models", "mixed_scheduling", "allow_overages",
	"window_cost_limit", "window_cost_sticky_reserve", "max_sessions", "session_idle_timeout_minutes",
	"base_rpm", "rpm_strategy", "rpm_sticky_buffer", "user_msg_queue_mode", "user_msg_queue_enabled",
	"enable_tls_fingerprint", "tls_fingerprint_profile_id", "session_id_masking_enabled",
	"cache_ttl_override_enabled", "cache_ttl_override_target", "custom_base_url_enabled", "custom_base_url",
	antigravityProjectIDFallbackCredentialKey, "anthropic_passthrough", featureKeyWebSearchEmulation, GrokMediaEligibleExtraKey, grokClientToolCacheOptInExtraKey,
	"openai_passthrough", "openai_oauth_passthrough", "openai_passthrough_model_filter",
	"openai_oauth_responses_websockets_v2_mode", "openai_oauth_responses_websockets_v2_enabled",
	"responses_websockets_v2_enabled", "openai_ws_enabled", "openai_ws_force_http", "openai_ws_allow_store_recovery",
	"openai_responses_flatten_namespaces", "openai_responses_mode", "openai_compact_mode", openAILongContextBillingEnabledKey,
	"codex_cli_only", "codex_cli_only_allow_app_server", "codex_request_compression", codexFingerprintModeExtraKey,
	featureKeyCodexImageGenerationBridge, "codex_image_generation_bridge_enabled", featureKeyCodexImageGenerationExplicitToolPolicy,
	AccountExtraOpenAIImageSizeTiers, "images_url_to_b64_json",
	"auto_pause_5h_threshold", "auto_pause_7d_threshold", "auto_pause_5h_disabled", "auto_pause_7d_disabled",
	OpenAIAutoResetCreditEnabledExtraKey, OpenAIAutoResetCredit5hThresholdExtraKey, OpenAIAutoResetCredit7dThresholdExtraKey,
	OpenAIAutoResetCredit5hDisabledExtraKey, OpenAIAutoResetCredit7dDisabledExtraKey,
	"quota_limit", "quota_daily_limit", "quota_weekly_limit", "quota_daily_reset_mode", "quota_daily_reset_hour",
	"quota_weekly_reset_mode", "quota_weekly_reset_day", "quota_weekly_reset_hour", "quota_reset_timezone",
	"quota_notify_total_enabled", "quota_notify_total_threshold", "quota_notify_total_threshold_type",
	"quota_notify_daily_enabled", "quota_notify_daily_threshold", "quota_notify_daily_threshold_type",
	"quota_notify_weekly_enabled", "quota_notify_weekly_threshold", "quota_notify_weekly_threshold_type",
}

func copyOAuthSettings(source map[string]any, keys []string) (map[string]any, error) {
	settings := make(map[string]any)
	for _, key := range keys {
		if value, ok := source[key]; ok {
			settings[key] = value
		}
	}
	return cloneAccountJSONMap(settings)
}

func (s *adminServiceImpl) CopyOAuthAccount(ctx context.Context, id int64, input OAuthAccountCopyInput) (*Account, error) {
	rt := strings.TrimSpace(input.RefreshToken)
	if rt == "" || strings.ContainsAny(rt, " \t\r\n") {
		return nil, infraerrors.BadRequest("OAUTH_COPY_INVALID_RT", "one refresh token is required")
	}
	if input.Exchange == nil || s.accountDuplicateRepo == nil || s.oauthTokenChecker == nil {
		return nil, errors.New("OAuth account copy is not configured")
	}
	operationID := duplicateAccountOperationID(id, input.ActorScope, input.OperationKey)
	existing, err := s.findDuplicateByOperationID(ctx, operationID)
	if err != nil || existing != nil {
		return existing, err
	}
	source, err := s.accountRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if source.Type != AccountTypeOAuth || source.IsCredentialShadow() {
		return nil, infraerrors.BadRequest("OAUTH_COPY_UNSUPPORTED", "an independent OAuth account is required")
	}
	pending := &Account{
		Platform: source.Platform, Type: AccountTypeOAuth,
		Credentials: map[string]any{"refresh_token": rt},
	}
	switch source.Platform {
	case PlatformOpenAI, PlatformGrok:
		pending.Credentials["client_id"] = source.GetCredential("client_id")
	case PlatformGemini:
		pending.Credentials["oauth_type"] = source.GetCredential("oauth_type")
	case PlatformAnthropic, PlatformAntigravity:
	default:
		return nil, infraerrors.BadRequest("OAUTH_COPY_UNSUPPORTED", "unsupported OAuth platform")
	}

	// Exchanging an already-bound RT may revoke another account's credentials.
	inUse, err := s.oauthTokenChecker.OAuthRefreshTokenInUse(ctx, source.Platform, rt)
	if err != nil {
		return nil, infraerrors.InternalServer("OAUTH_COPY_CHECK_FAILED", "could not check refresh token ownership")
	}
	if inUse || rt == strings.TrimSpace(source.GetCredential("refresh_token")) {
		return nil, infraerrors.BadRequest("OAUTH_COPY_RT_IN_USE", "refresh token is already in use")
	}

	credentials, err := copyOAuthSettings(source.Credentials, oauthCopyCredentialSettings)
	if err != nil {
		return nil, err
	}
	extra, err := copyOAuthSettings(source.Extra, oauthCopyExtraSettings)
	if err != nil {
		return nil, err
	}
	// Older accounts can keep these overrides under extra.openai. Project
	// just the effective settings, never the entire nested provider object.
	if source.Platform == PlatformOpenAI {
		// The current account override has precedence over legacy nested
		// switches. Preserve explicit false as well as true and inheritance.
		if bridge := source.CodexVideoReadBridgeOverride(); bridge != nil {
			extra[CodexVideoReadBridgeExtraKey] = *bridge
		}
		if bridge := source.CodexImageGenerationBridgeOverride(); bridge != nil {
			extra[featureKeyCodexImageGenerationBridge] = *bridge
		}
		if source.CodexImageGenerationExplicitToolPolicy() == codexImageGenerationExplicitToolPolicyStrip {
			extra[featureKeyCodexImageGenerationExplicitToolPolicy] = codexImageGenerationExplicitToolPolicyStrip
		}
	}
	extra, err = normalizeGrokMediaEligibilityExtra(source.Platform, extra)
	if err != nil {
		return nil, err
	}
	extra, err = normalizeOpenAIAutoResetCreditExtra(source.Platform, source.Type, false, extra)
	if err != nil {
		return nil, err
	}
	if err := ValidateUpstreamRequestIDHeaderExtra(extra); err != nil {
		return nil, err
	}
	account, err := s.prepareAccountCopy(ctx, source, credentials, extra, operationID)
	if err != nil {
		return nil, err
	}

	pending.ProxyID = account.ProxyID
	fresh, metadata, err := input.Exchange(ctx, pending)
	if err != nil {
		// Upstream errors may contain the submitted RT or a response body.
		if infraerrors.Reason(err) == "OAUTH_COPY_PROXY_UNAVAILABLE" {
			return nil, infraerrors.BadRequest("OAUTH_COPY_PROXY_UNAVAILABLE", "the configured proxy is unavailable")
		}
		return nil, infraerrors.BadRequest("OAUTH_COPY_EXCHANGE_FAILED", "refresh token validation failed")
	}
	if access, _ := fresh["access_token"].(string); strings.TrimSpace(access) == "" {
		return nil, infraerrors.BadRequest("OAUTH_COPY_EXCHANGE_FAILED", "missing access token")
	}
	if rotated, _ := fresh["refresh_token"].(string); strings.TrimSpace(rotated) == "" {
		fresh["refresh_token"] = rt
	}
	// Grok's credential builder includes a default base URL. Explicit routing
	// settings on the template take precedence over provider defaults.
	maps.Copy(fresh, account.Credentials)
	account.Credentials = SanitizeStoredCredentials(source.Platform, fresh)
	maps.Copy(account.Extra, metadata)
	account.Schedulable = source.Schedulable
	if source.Status == "inactive" || source.Status == StatusDisabled {
		account.Status = source.Status
	}
	name := strings.TrimSpace(account.GetCredential("email"))
	if name == "" {
		name = strings.TrimSpace(account.GetExtraString("email_address"))
	}
	if name == "" {
		name = source.Platform + " OAuth " + uuid.NewString()[:8]
	}
	runes := []rune(name)
	account.Name = string(runes[:min(len(runes), maxAccountNameRunes)])

	if _, err := s.persistAccountCopy(ctx, account); err != nil {
		return nil, infraerrors.InternalServer("OAUTH_COPY_SAVE_FAILED", "could not save the new account")
	}
	s.scheduleNewAccountPrivacy(ctx, account)
	return account, nil
}
