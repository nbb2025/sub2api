//go:build integration

package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestCreateWithAccountGroupsPersistsPausedCopyAtomically(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	repo := newAccountRepositoryWithSQL(client, integrationDB, nil)
	suffix := time.Now().UnixNano()

	group, err := client.Group.Create().
		SetName(fmt.Sprintf("duplicate-atomic-%d", suffix)).
		SetPlatform(service.PlatformAnthropic).
		Save(ctx)
	require.NoError(t, err)

	success := &service.Account{
		Name:        fmt.Sprintf("duplicate-success-%d", suffix),
		Platform:    service.PlatformAnthropic,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: false,
		Credentials: map[string]any{"api_key": "secret"},
		Extra:       map[string]any{},
	}
	require.NoError(t, repo.CreateWithAccountGroups(ctx, success, []service.AccountGroup{{GroupID: group.ID, Priority: 37}}))
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM scheduler_outbox WHERE account_id = $1", success.ID)
		_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM account_groups WHERE account_id = $1", success.ID)
		_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM accounts WHERE id = $1", success.ID)
		_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM groups WHERE id = $1", group.ID)
	})

	var schedulable bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT schedulable FROM accounts WHERE id = $1", success.ID).Scan(&schedulable))
	require.False(t, schedulable)
	var priority int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT priority FROM account_groups WHERE account_id = $1 AND group_id = $2", success.ID, group.ID).Scan(&priority))
	require.Equal(t, 37, priority)
	var outboxCount int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE account_id = $1", success.ID).Scan(&outboxCount))
	require.Equal(t, 1, outboxCount)

	failure := &service.Account{
		Name:        fmt.Sprintf("duplicate-failure-%d", suffix),
		Platform:    service.PlatformAnthropic,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: false,
		Credentials: map[string]any{"api_key": "secret"},
		Extra:       map[string]any{},
	}
	err = repo.CreateWithAccountGroups(ctx, failure, []service.AccountGroup{{GroupID: int64(^uint64(0) >> 1), Priority: 1}})
	require.Error(t, err)

	var accountCount, groupCount, failedOutboxCount int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM accounts WHERE name = $1", failure.Name).Scan(&accountCount))
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM account_groups WHERE account_id = $1", failure.ID).Scan(&groupCount))
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE account_id = $1", failure.ID).Scan(&failedOutboxCount))
	require.Zero(t, accountCount)
	require.Zero(t, groupCount)
	require.Zero(t, failedOutboxCount)
}

func TestCopyOAuthAccountWithGroupsAndTokenOwnership(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	repo := NewAdminAccountRepository(client, integrationDB, nil)
	admin := service.NewAdminService(nil, nil, nil, repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, client, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	name := fmt.Sprintf("oauth-copy-%d", time.Now().UnixNano())
	group, err := client.Group.Create().SetName(name).SetPlatform(service.PlatformOpenAI).Save(ctx)
	require.NoError(t, err)
	source := &service.Account{
		Name: name, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true, Concurrency: 7, Priority: 8,
		Credentials: map[string]any{"refresh_token": name, "model_mapping": map[string]any{"alias": "upstream"}},
		Extra:       map[string]any{"codex_5h_used_percent": 100, "codex_request_compression": true},
	}
	var copiedID int64
	t.Cleanup(func() {
		for _, id := range []int64{copiedID, source.ID} {
			_, _ = integrationDB.ExecContext(ctx, "DELETE FROM scheduler_outbox WHERE account_id = $1", id)
			_, _ = integrationDB.ExecContext(ctx, "DELETE FROM account_groups WHERE account_id = $1", id)
			_, _ = integrationDB.ExecContext(ctx, "DELETE FROM accounts WHERE id = $1", id)
		}
		_, _ = integrationDB.ExecContext(ctx, "DELETE FROM groups WHERE id = $1", group.ID)
	})
	require.NoError(t, repo.CreateWithAccountGroups(ctx, source, []service.AccountGroup{{GroupID: group.ID, Priority: 71}}))

	used, err := repo.OAuthRefreshTokenInUse(ctx, service.PlatformOpenAI, name)
	require.NoError(t, err)
	require.True(t, used)
	used, err = repo.OAuthRefreshTokenInUse(ctx, service.PlatformGemini, name)
	require.NoError(t, err)
	require.False(t, used)

	calls := 0
	input := service.OAuthAccountCopyInput{ActorScope: "admin:1", OperationKey: name, RefreshToken: name + "-new",
		Exchange: func(context.Context, *service.Account) (map[string]any, map[string]any, error) {
			calls++
			return map[string]any{"access_token": "test", "refresh_token": name + "-rotated"}, nil, nil
		}}
	created, err := admin.CopyOAuthAccount(ctx, source.ID, input)
	require.NoError(t, err)
	copiedID = created.ID
	require.NotEqual(t, source.ID, copiedID)

	saved, err := repo.GetByID(ctx, copiedID)
	require.NoError(t, err)
	require.True(t, saved.Schedulable)
	require.Equal(t, name+"-rotated", saved.GetCredential("refresh_token"))
	require.Equal(t, source.Credentials["model_mapping"], saved.Credentials["model_mapping"])
	require.Equal(t, true, saved.Extra["codex_request_compression"])
	require.NotContains(t, saved.Extra, "codex_5h_used_percent")
	require.Len(t, saved.AccountGroups, 1)
	require.Equal(t, group.ID, saved.AccountGroups[0].GroupID)
	require.Equal(t, 71, saved.AccountGroups[0].Priority)
	recovered, err := admin.CopyOAuthAccount(ctx, source.ID, input)
	require.NoError(t, err)
	require.Equal(t, copiedID, recovered.ID)
	require.Equal(t, 1, calls)
	original, err := repo.GetByID(ctx, source.ID)
	require.NoError(t, err)
	require.Equal(t, name, original.GetCredential("refresh_token"))
}
