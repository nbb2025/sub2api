//go:build unit

package service

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type duplicateAccountRepoStub struct {
	*sparkShadowRepoStub
	atomicCreateErr error
	accountGroupsOf map[int64][]AccountGroup
}

func newDuplicateAccountRepoStub() *duplicateAccountRepoStub {
	return &duplicateAccountRepoStub{
		sparkShadowRepoStub: newSparkShadowRepoStub(),
		accountGroupsOf:     make(map[int64][]AccountGroup),
	}
}

func (s *duplicateAccountRepoStub) CreateWithAccountGroups(ctx context.Context, account *Account, groups []AccountGroup) error {
	if s.atomicCreateErr != nil {
		return s.atomicCreateErr
	}
	groupIDs := make([]int64, 0, len(groups))
	for _, group := range groups {
		groupIDs = append(groupIDs, group.GroupID)
	}
	account.GroupIDs = groupIDs
	if err := s.Create(ctx, account); err != nil {
		return err
	}
	clonedGroups := make([]AccountGroup, len(groups))
	copy(clonedGroups, groups)
	for i := range clonedGroups {
		clonedGroups[i].AccountID = account.ID
	}
	account.AccountGroups = clonedGroups
	s.accountGroupsOf[account.ID] = clonedGroups
	if len(groupIDs) > 0 {
		s.groupsOf[account.ID] = append([]int64(nil), groupIDs...)
	}
	stored := *account
	s.accounts[account.ID] = &stored
	s.mockAccountRepoForGemini.accountsByID[account.ID] = &stored
	return nil
}

func (s *duplicateAccountRepoStub) FindByExtraField(_ context.Context, key string, value any) ([]Account, error) {
	wanted, ok := value.(string)
	if !ok {
		return nil, nil
	}
	var matches []Account
	for _, account := range s.accounts {
		if actual, ok := account.Extra[key].(string); ok && actual == wanted {
			matches = append(matches, *account)
		}
	}
	return matches, nil
}

func TestDuplicateAccountCopiesConfigurationAndResetsRuntimeState(t *testing.T) {
	ctx := context.Background()
	repo := newDuplicateAccountRepoStub()
	svc := &adminServiceImpl{accountRepo: repo, accountDuplicateRepo: repo}

	notes := "keep this note"
	proxyID := int64(17)
	originalProxyID := int64(11)
	rateMultiplier := 1.25
	loadFactor := 9
	expiresAt := time.Date(2027, time.March, 4, 5, 6, 7, 0, time.UTC)
	rateLimitedAt := time.Now().Add(-time.Minute)
	rateLimitResetAt := time.Now().Add(time.Hour)
	overloadUntil := time.Now().Add(2 * time.Hour)
	tempUnschedulableUntil := time.Now().Add(3 * time.Hour)
	sessionWindowStart := time.Now().Add(-2 * time.Hour)
	sessionWindowEnd := time.Now().Add(2 * time.Hour)

	source := &Account{
		Name:                  "primary",
		Notes:                 &notes,
		Platform:              PlatformAnthropic,
		Type:                  AccountTypeAPIKey,
		ProxyID:               &proxyID,
		ProxyFallbackOriginID: &originalProxyID,
		Concurrency:           6,
		Priority:              40,
		RateMultiplier:        &rateMultiplier,
		LoadFactor:            &loadFactor,
		Status:                StatusError,
		Schedulable:           true,
		ErrorMessage:          "upstream unavailable",
		ExpiresAt:             &expiresAt,
		AutoPauseOnExpired:    false,
		Credentials: map[string]any{
			"api_key": "secret",
			"nested":  map[string]any{"token": "source-token"},
		},
		Extra: map[string]any{
			"config":                          map[string]any{"region": "us-east-1"},
			"items":                           []any{map[string]any{"enabled": true}},
			"quota_limit":                     1000,
			"quota_used":                      450,
			"quota_daily_used":                25,
			"quota_daily_start":               "2026-07-15T00:00:00Z",
			"model_rate_limits":               map[string]any{"gpt-5": "2099-01-01T00:00:00Z"},
			"codex_5h_used_percent":           80,
			"codex_cli_only":                  true,
			"grok_usage_snapshot":             map[string]any{"status_code": 429},
			"openai_responses_supported":      false,
			"openai_compact_checked_at":       "2026-07-15T00:00:00Z",
			"session_window_utilization":      0.8,
			"passive_usage_sampled_at":        "2026-07-15T00:00:00Z",
			"antigravity_force_token_refresh": true,
			"antigravity_credits_overages":    map[string]any{"enabled": true},
			"crs_account_id":                  "remote-42",
			"crs_kind":                        "openai-api-key",
			"crs_synced_at":                   "2026-07-15T00:00:00Z",
		},
		GroupIDs:                []int64{7, 3},
		AccountGroups:           []AccountGroup{{GroupID: 7, Priority: 50}, {GroupID: 3, Priority: 7}},
		RateLimitedAt:           &rateLimitedAt,
		RateLimitResetAt:        &rateLimitResetAt,
		OverloadUntil:           &overloadUntil,
		TempUnschedulableUntil:  &tempUnschedulableUntil,
		TempUnschedulableReason: "maintenance",
		SessionWindowStart:      &sessionWindowStart,
		SessionWindowEnd:        &sessionWindowEnd,
		SessionWindowStatus:     "active",
	}
	source.Extra[UpstreamBillingProbeEnabledExtraKey] = true
	source.Extra[UpstreamBillingRateSyncEnabledExtraKey] = true
	source.Extra[UpstreamBillingProbeExtraKey] = map[string]any{"status": "ok"}
	require.NoError(t, repo.Create(ctx, source))

	duplicate, err := svc.DuplicateAccount(ctx, source.ID, "admin:1", "")

	require.NoError(t, err)
	require.NotEqual(t, source.ID, duplicate.ID)
	require.Equal(t, "primary (Copy)", duplicate.Name)
	require.Equal(t, source.Platform, duplicate.Platform)
	require.Equal(t, source.Type, duplicate.Type)
	require.Equal(t, source.Concurrency, duplicate.Concurrency)
	require.Equal(t, source.Priority, duplicate.Priority)
	require.Equal(t, source.AutoPauseOnExpired, duplicate.AutoPauseOnExpired)
	require.Equal(t, source.GroupIDs, duplicate.GroupIDs)
	require.Equal(t, source.Credentials, duplicate.Credentials)
	require.Equal(t, map[string]any{
		"config":         map[string]any{"region": "us-east-1"},
		"items":          []any{map[string]any{"enabled": true}},
		"quota_limit":    float64(1000),
		"codex_cli_only": true,
	}, duplicate.Extra)
	require.NotContains(t, duplicate.Extra, UpstreamBillingRateSyncEnabledExtraKey)
	require.NotNil(t, duplicate.ExpiresAt)
	require.True(t, source.ExpiresAt.Equal(*duplicate.ExpiresAt))
	require.Equal(t, source.Notes, duplicate.Notes)
	require.Equal(t, source.ProxyFallbackOriginID, duplicate.ProxyID)
	require.Equal(t, source.RateMultiplier, duplicate.RateMultiplier)
	require.Equal(t, source.LoadFactor, duplicate.LoadFactor)
	require.Equal(t, source.GroupIDs, repo.groupsOf[duplicate.ID])
	require.Equal(t, []AccountGroup{
		{AccountID: duplicate.ID, GroupID: 7, Priority: 50},
		{AccountID: duplicate.ID, GroupID: 3, Priority: 7},
	}, repo.accountGroupsOf[duplicate.ID])

	require.Equal(t, StatusActive, duplicate.Status)
	require.False(t, duplicate.Schedulable)
	require.Empty(t, duplicate.ErrorMessage)
	require.Nil(t, duplicate.LastUsedAt)
	require.Nil(t, duplicate.RateLimitedAt)
	require.Nil(t, duplicate.RateLimitResetAt)
	require.Nil(t, duplicate.OverloadUntil)
	require.Nil(t, duplicate.TempUnschedulableUntil)
	require.Empty(t, duplicate.TempUnschedulableReason)
	require.Nil(t, duplicate.SessionWindowStart)
	require.Nil(t, duplicate.SessionWindowEnd)
	require.Empty(t, duplicate.SessionWindowStatus)

	duplicate.Credentials["nested"].(map[string]any)["token"] = "changed"
	duplicate.Extra["config"].(map[string]any)["region"] = "changed"
	duplicate.Extra["items"].([]any)[0].(map[string]any)["enabled"] = false
	storedSource, getErr := repo.GetByID(ctx, source.ID)
	require.NoError(t, getErr)
	require.Equal(t, "source-token", storedSource.Credentials["nested"].(map[string]any)["token"])
	require.Equal(t, "us-east-1", storedSource.Extra["config"].(map[string]any)["region"])
	require.Equal(t, true, storedSource.Extra["items"].([]any)[0].(map[string]any)["enabled"])
	require.Equal(t, "remote-42", storedSource.Extra["crs_account_id"])
}

func TestDuplicateAccountRejectsCredentialShadow(t *testing.T) {
	ctx := context.Background()
	repo := newDuplicateAccountRepoStub()
	svc := &adminServiceImpl{accountRepo: repo, accountDuplicateRepo: repo}
	parentID := int64(99)
	shadow := &Account{
		Name:            "shadow",
		Platform:        PlatformOpenAI,
		Type:            AccountTypeOAuth,
		ParentAccountID: &parentID,
		QuotaDimension:  QuotaDimensionSpark,
	}
	require.NoError(t, repo.Create(ctx, shadow))

	_, err := svc.DuplicateAccount(ctx, shadow.ID, "admin:1", "")

	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
	require.Equal(t, "ACCOUNT_DUPLICATE_SHADOW_UNSUPPORTED", infraerrors.Reason(err))
	require.Len(t, repo.accounts, 1)
}

func TestDuplicateAccountRejectsRotatingOrUnknownCredentialTypes(t *testing.T) {
	for _, accountType := range []string{AccountTypeOAuth, AccountTypeSetupToken, "legacy-cookie"} {
		t.Run(accountType, func(t *testing.T) {
			ctx := context.Background()
			repo := newDuplicateAccountRepoStub()
			svc := &adminServiceImpl{accountRepo: repo, accountDuplicateRepo: repo}
			source := &Account{
				Name:        "rotating-credential-account",
				Platform:    PlatformOpenAI,
				Type:        accountType,
				Credentials: map[string]any{"refresh_token": "shared-token"},
			}
			require.NoError(t, repo.Create(ctx, source))

			_, err := svc.DuplicateAccount(ctx, source.ID, "admin:1", "")

			require.Error(t, err)
			require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
			require.Equal(t, "ACCOUNT_DUPLICATE_CREDENTIAL_TYPE_UNSUPPORTED", infraerrors.Reason(err))
			require.Len(t, repo.accounts, 1)
		})
	}
}

func TestDuplicateAccountPreservesUngroupedState(t *testing.T) {
	ctx := context.Background()
	repo := newDuplicateAccountRepoStub()
	svc := &adminServiceImpl{accountRepo: repo, accountDuplicateRepo: repo}
	source := &Account{
		Name:        "ungrouped",
		Platform:    PlatformAnthropic,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "secret"},
		GroupIDs:    nil,
	}
	require.NoError(t, repo.Create(ctx, source))

	duplicate, err := svc.DuplicateAccount(ctx, source.ID, "admin:1", "")

	require.NoError(t, err)
	require.Empty(t, duplicate.GroupIDs)
	require.NotContains(t, repo.groupsOf, duplicate.ID)
}

func TestDuplicateAccountSimpleModeRejectsCompositeGroupBinding(t *testing.T) {
	ctx := context.Background()
	repo := newDuplicateAccountRepoStub()
	groupRepo := &groupRepoStubForAdmin{getByIDByID: map[int64]*Group{
		9: {ID: 9, Platform: PlatformComposite},
	}}
	svc := &adminServiceImpl{
		cfg: &config.Config{RunMode: config.RunModeSimple}, groupRepo: groupRepo,
		accountRepo: repo, accountDuplicateRepo: repo,
	}
	source := &Account{
		Name: "composite-bound", Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "secret"}, GroupIDs: []int64{9},
	}
	require.NoError(t, repo.Create(ctx, source))

	_, err := svc.DuplicateAccount(ctx, source.ID, "admin:1", "")

	require.Equal(t, "SIMPLE_MODE_GROUP_NOT_BINDABLE", infraerrors.Reason(err))
	require.Len(t, repo.accounts, 1)
}

func TestDuplicateAccountAtomicCreateFailureLeavesNoOrphan(t *testing.T) {
	ctx := context.Background()
	repo := newDuplicateAccountRepoStub()
	svc := &adminServiceImpl{accountRepo: repo, accountDuplicateRepo: repo}
	source := &Account{
		Name:          "source",
		Platform:      PlatformAnthropic,
		Type:          AccountTypeAPIKey,
		Credentials:   map[string]any{"api_key": "secret"},
		GroupIDs:      []int64{7},
		AccountGroups: []AccountGroup{{GroupID: 7, Priority: 25}},
	}
	require.NoError(t, repo.Create(ctx, source))
	repo.atomicCreateErr = errors.New("group binding failed")

	_, err := svc.DuplicateAccount(ctx, source.ID, "admin:1", "")

	require.ErrorContains(t, err, "group binding failed")
	require.Len(t, repo.accounts, 1)
}

func TestDuplicateAccountNamePreservesSuffixWithinSchemaLimit(t *testing.T) {
	name := duplicateAccountName(strings.Repeat("界", 100))

	require.Equal(t, 100, utf8.RuneCountInString(name))
	require.True(t, strings.HasSuffix(name, " (Copy)"))
}

func TestDuplicateAccountReturnsExistingCopyForSameOperationKey(t *testing.T) {
	ctx := context.Background()
	repo := newDuplicateAccountRepoStub()
	svc := &adminServiceImpl{accountRepo: repo, accountDuplicateRepo: repo}
	source := &Account{
		Name:        "source",
		Platform:    PlatformAnthropic,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "secret"},
	}
	require.NoError(t, repo.Create(ctx, source))

	first, err := svc.DuplicateAccount(ctx, source.ID, "admin:7", "stable-operation-key")
	require.NoError(t, err)
	second, err := svc.DuplicateAccount(ctx, source.ID, "admin:7", "stable-operation-key")
	require.NoError(t, err)
	recovered, err := svc.RecoverDuplicateAccount(ctx, source.ID, "admin:7", "stable-operation-key")
	require.NoError(t, err)
	otherAdminRecovery, err := svc.RecoverDuplicateAccount(ctx, source.ID, "admin:8", "stable-operation-key")
	require.NoError(t, err)
	otherAdminCopy, err := svc.DuplicateAccount(ctx, source.ID, "admin:8", "stable-operation-key")
	require.NoError(t, err)

	require.Equal(t, first.ID, second.ID)
	require.Equal(t, first.ID, recovered.ID)
	require.Nil(t, otherAdminRecovery, "durable recovery identity must remain scoped to the initiating admin")
	require.NotEqual(t, first.ID, otherAdminCopy.ID)
	require.Len(t, repo.accounts, 3)
	require.NotEmpty(t, first.Extra[duplicateAccountOperationIDExtraKey])
}

func (s *duplicateAccountRepoStub) OAuthRefreshTokenInUse(_ context.Context, platform, rt string) (bool, error) {
	for _, account := range s.accounts {
		if account.Platform == platform && account.Type == AccountTypeOAuth && account.GetCredential("refresh_token") == rt {
			return true, nil
		}
	}
	return false, nil
}

func TestCopyOAuthAccountIndependentIdentityAndExactSettings(t *testing.T) {
	ctx := context.Background()
	repo := newDuplicateAccountRepoStub()
	svc := &adminServiceImpl{accountRepo: repo, accountDuplicateRepo: repo, oauthTokenChecker: repo}
	proxyID, originID := int64(19), int64(7)
	notes, rate, load := "keep me", 0.0, 20
	expires := time.Now().Add(time.Hour).Truncate(time.Second)
	source := &Account{
		Name: "old", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Notes: &notes,
		ProxyID: &proxyID, ProxyFallbackOriginID: &originID, Concurrency: 7, Priority: 3,
		LoadFactor: &load, RateMultiplier: &rate, ExpiresAt: &expires, AutoPauseOnExpired: false,
		AccountGroups: []AccountGroup{{GroupID: 42, Priority: 88}, {GroupID: 12, Priority: 9}},
		Schedulable:   true, Status: StatusError, ErrorMessage: "expired", RateLimitResetAt: &expires,
		TempUnschedulableUntil: &expires, SessionWindowEnd: &expires, LastUsedAt: &expires,
		Credentials: map[string]any{
			"refresh_token": "old-rt", "access_token": "old-at", "id_token": "old-id", "auth_mode": "agentIdentity",
			"client_id": "mobile", "email": "old@example.com", "chatgpt_account_id": "old-account",
			"chatgpt_user_id": "old-user", "agent_private_key": "old-key", "plan_type": "pro",
			"future_secret": "old-secret", "expires_at": "old-expiry", "_token_version": 55,
			"model_mapping": map[string]any{"alias": "model"}, "compact_model_mapping": map[string]any{"x": "y"},
			"temp_unschedulable_enabled": true, "account_scheduling_threshold": map[string]any{"5h": 85.0},
		},
		Extra: map[string]any{
			"openai_passthrough": true, "auto_pause_5h_threshold": 0.85, "openai_image_size_tiers": []any{"4K"},
			"codex_fingerprint_mode": "session", "codex_fingerprint_seed": userSuppliedCodexFingerprintSeed,
			"openai_long_context_billing_enabled": true, "openai_oauth_responses_websockets_v2_mode": "ctx_pool",
			"auto_reset_credit_enabled": true, "auto_reset_credit_7d_threshold": 0.8, "codex_auto_reset_credit_state": "used",
			"quota_used": 92, "model_rate_limits": "old", "email": "old@example.com", "privacy_mode": "old",
			"codex_5h_used_percent": 91, "openai_device_id": "old-device", "crs_account_id": "old-crs",
			"codex_referral_snapshot": "old", "future_secret": "old-secret", "duplicate_operation_id": "old-copy",
			"openai": map[string]any{"codex_video_read_bridge": false, "codex_image_generation_bridge": false, "codex_image_generation_explicit_tool_policy": "strip", "email": "old@example.com"},
		},
	}
	require.NoError(t, repo.Create(ctx, source))
	calls := 0
	input := OAuthAccountCopyInput{
		ActorScope: "admin:2", OperationKey: "row-1", RefreshToken: " new-rt ",
		Exchange: func(_ context.Context, account *Account) (map[string]any, map[string]any, error) {
			calls++
			require.Zero(t, account.ID)
			require.Empty(t, account.Extra)
			require.Equal(t, originID, *account.ProxyID)
			require.Equal(t, map[string]any{"refresh_token": "new-rt", "client_id": "mobile"}, account.Credentials)
			return map[string]any{"access_token": "new-at", "refresh_token": "rotated", "email": "new@example.com"},
				map[string]any{"email": "new@example.com", "privacy_mode": "new"}, nil
		},
	}
	got, err := svc.CopyOAuthAccount(ctx, source.ID, input)
	require.NoError(t, err)
	require.NotEqual(t, source.ID, got.ID)
	require.Equal(t, "new@example.com", got.Name)
	require.Equal(t, notes, *got.Notes)
	require.Equal(t, originID, *got.ProxyID)
	require.Nil(t, got.ProxyFallbackOriginID)
	require.Equal(t, load, *got.LoadFactor)
	require.Equal(t, rate, *got.RateMultiplier)
	require.Equal(t, 7, got.Concurrency)
	require.Equal(t, 3, got.Priority)
	require.Equal(t, expires.Unix(), got.ExpiresAt.Unix())
	require.False(t, got.AutoPauseOnExpired)
	require.True(t, got.Schedulable)
	require.Equal(t, StatusActive, got.Status)
	require.Empty(t, got.ErrorMessage)
	require.Nil(t, got.RateLimitResetAt)
	require.Nil(t, got.TempUnschedulableUntil)
	require.Nil(t, got.SessionWindowEnd)
	require.Nil(t, got.LastUsedAt)
	require.Equal(t, []int64{42, 12}, got.GroupIDs)
	require.Equal(t, []AccountGroup{{AccountID: got.ID, GroupID: 42, Priority: 88}, {AccountID: got.ID, GroupID: 12, Priority: 9}}, repo.accountGroupsOf[got.ID])
	require.Equal(t, "new-at", got.GetCredential("access_token"))
	require.Equal(t, "rotated", got.GetCredential("refresh_token"))
	require.Equal(t, "new", got.Extra["privacy_mode"])
	require.NotContains(t, got.Extra, PlatformOpenAI)
	require.Equal(t, false, got.Extra[featureKeyCodexImageGenerationBridge])
	require.Equal(t, "strip", got.CodexImageGenerationExplicitToolPolicy())
	for _, key := range []string{"id_token", "auth_mode", "chatgpt_account_id", "chatgpt_user_id", "agent_private_key", "plan_type", "future_secret", "expires_at", "_token_version"} {
		require.NotContains(t, got.Credentials, key)
	}
	for _, key := range []string{"model_mapping", "compact_model_mapping", "account_scheduling_threshold", "temp_unschedulable_enabled"} {
		require.Equal(t, source.Credentials[key], got.Credentials[key])
	}
	for _, key := range []string{"openai_passthrough", "auto_pause_5h_threshold", "openai_image_size_tiers", "openai_long_context_billing_enabled", "openai_oauth_responses_websockets_v2_mode", "auto_reset_credit_enabled", "auto_reset_credit_7d_threshold"} {
		require.Equal(t, source.Extra[key], got.Extra[key])
	}
	for _, key := range []string{"quota_used", "model_rate_limits", "codex_auto_reset_credit_state", "codex_5h_used_percent", "openai_device_id", "crs_account_id", "codex_referral_snapshot", "future_secret"} {
		require.NotContains(t, got.Extra, key)
	}
	require.Contains(t, got.Extra, CodexVideoReadBridgeExtraKey)
	require.Equal(t, false, got.Extra[CodexVideoReadBridgeExtraKey])
	require.NotContains(t, got.Extra, "openai")
	require.NotEqual(t, userSuppliedCodexFingerprintSeed, requireValidCodexFingerprintSeed(t, got.Extra))
	got.Credentials["model_mapping"].(map[string]any)["alias"] = "changed"
	require.Equal(t, "model", source.Credentials["model_mapping"].(map[string]any)["alias"])
	require.Equal(t, "old-rt", source.GetCredential("refresh_token"))
	replayed, err := svc.CopyOAuthAccount(ctx, source.ID, input)
	require.NoError(t, err)
	require.Equal(t, got.ID, replayed.ID)
	require.Equal(t, 1, calls)
	require.Len(t, repo.accounts, 2)
}

func TestCopyOAuthAccountPreservesRTWhenUpstreamDoesNotRotate(t *testing.T) {
	for _, platform := range []string{PlatformAnthropic, PlatformGemini, PlatformAntigravity, PlatformGrok} {
		t.Run(platform, func(t *testing.T) {
			ctx := context.Background()
			repo := newDuplicateAccountRepoStub()
			svc := &adminServiceImpl{accountRepo: repo, accountDuplicateRepo: repo, oauthTokenChecker: repo}
			source := &Account{Platform: platform, Type: AccountTypeOAuth, Status: "inactive", Schedulable: false,
				Credentials: map[string]any{"base_url": "https://relay.example", "project_id": "old", "oauth_type": "google_one", "tier_id": "old", "intercept_warmup_requests": true},
				Extra:       map[string]any{"base_rpm": 30.0, "grok_media_eligible": false, "max_sessions": 3.0, "mixed_scheduling": true, "account_uuid": "old", "grok_usage_snapshot": "old"}}
			require.NoError(t, repo.Create(ctx, source))
			got, err := svc.CopyOAuthAccount(ctx, source.ID, OAuthAccountCopyInput{
				RefreshToken: "new-rt",
				Exchange: func(_ context.Context, account *Account) (map[string]any, map[string]any, error) {
					require.NotContains(t, account.Credentials, "project_id")
					require.NotContains(t, account.Credentials, "tier_id")
					if platform == PlatformGemini {
						require.Equal(t, "google_one", account.GetCredential("oauth_type"))
					}
					return map[string]any{"access_token": "fresh", "base_url": "default"}, map[string]any{"privacy_mode": AntigravityPrivacySet}, nil
				},
			})
			require.NoError(t, err)
			require.Equal(t, "new-rt", got.GetCredential("refresh_token"))
			require.Equal(t, "https://relay.example", got.GetCredential("base_url"))
			require.True(t, got.Credentials["intercept_warmup_requests"].(bool))
			require.Empty(t, got.GroupIDs)
			require.NotEmpty(t, got.Name)
			require.False(t, got.Schedulable)
			require.Equal(t, "inactive", got.Status)
			require.NotContains(t, got.Credentials, "project_id")
			require.NotContains(t, got.Extra, "account_uuid")
			require.NotContains(t, got.Extra, "grok_usage_snapshot")
			require.Equal(t, 30.0, got.Extra["base_rpm"])
			require.Equal(t, false, got.Extra["grok_media_eligible"])
		})
	}
}

func TestCopyOAuthAccountRejectsUnsafeInputsAndFailedExchanges(t *testing.T) {
	ctx := context.Background()
	repo := newDuplicateAccountRepoStub()
	svc := &adminServiceImpl{accountRepo: repo, accountDuplicateRepo: repo, oauthTokenChecker: repo}
	parentID := int64(8)
	for _, item := range []struct {
		kind, platform, rt, reason string
		parent                     *int64
	}{
		{AccountTypeAPIKey, PlatformOpenAI, "rt", "OAUTH_COPY_UNSUPPORTED", nil},
		{AccountTypeSetupToken, PlatformAnthropic, "rt", "OAUTH_COPY_UNSUPPORTED", nil},
		{AccountTypeOAuth, PlatformOpenAI, "rt", "OAUTH_COPY_UNSUPPORTED", &parentID},
		{AccountTypeOAuth, "unsupported", "rt", "OAUTH_COPY_UNSUPPORTED", nil},
		{AccountTypeOAuth, PlatformOpenAI, "  ", "OAUTH_COPY_INVALID_RT", nil},
		{AccountTypeOAuth, PlatformOpenAI, "first\nsecond", "OAUTH_COPY_INVALID_RT", nil},
		{AccountTypeOAuth, PlatformOpenAI, "same", "OAUTH_COPY_RT_IN_USE", nil},
	} {
		source := &Account{Platform: item.platform, Type: item.kind, ParentAccountID: item.parent, Credentials: map[string]any{"refresh_token": "same"}}
		require.NoError(t, repo.Create(ctx, source))
		_, err := svc.CopyOAuthAccount(ctx, source.ID, OAuthAccountCopyInput{RefreshToken: item.rt,
			Exchange: func(context.Context, *Account) (map[string]any, map[string]any, error) {
				t.Fatal("must reject before upstream exchange")
				return nil, nil, nil
			}})
		require.Equal(t, item.reason, infraerrors.Reason(err))
	}
	source := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	require.NoError(t, repo.Create(ctx, source))
	count := len(repo.accounts)
	input := OAuthAccountCopyInput{RefreshToken: "same", Exchange: func(context.Context, *Account) (map[string]any, map[string]any, error) {
		return nil, nil, errors.New("upstream echoed secret")
	}}
	_, err := svc.CopyOAuthAccount(ctx, source.ID, input)
	require.Equal(t, "OAUTH_COPY_RT_IN_USE", infraerrors.Reason(err))
	input.RefreshToken = "secret"
	_, err = svc.CopyOAuthAccount(ctx, source.ID, input)
	require.Equal(t, "OAUTH_COPY_EXCHANGE_FAILED", infraerrors.Reason(err))
	require.NotContains(t, err.Error(), "secret")
	input.Exchange = func(context.Context, *Account) (map[string]any, map[string]any, error) { return nil, nil, nil }
	_, err = svc.CopyOAuthAccount(ctx, source.ID, input)
	require.Equal(t, "OAUTH_COPY_EXCHANGE_FAILED", infraerrors.Reason(err))
	repo.atomicCreateErr = errors.New("binding failure")
	input.Exchange = func(context.Context, *Account) (map[string]any, map[string]any, error) {
		return map[string]any{"access_token": "fresh"}, nil, nil
	}
	_, err = svc.CopyOAuthAccount(ctx, source.ID, input)
	require.Equal(t, "OAUTH_COPY_SAVE_FAILED", infraerrors.Reason(err))
	require.Len(t, repo.accounts, count)
}
