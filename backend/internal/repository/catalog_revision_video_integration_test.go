//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestCatalogRevisionTracksVideoListingButIgnoresProbeMetadata(t *testing.T) {
	ctx := context.Background()
	group := mustCreateGroup(t, integrationEntClient, &service.Group{
		Name: t.Name(), Platform: service.PlatformHFsyAPI, RateMultiplier: 1,
	})
	t.Cleanup(func() { require.NoError(t, integrationEntClient.Group.DeleteOneID(group.ID).Exec(ctx)) })
	account := mustCreateAccount(t, integrationEntClient, &service.Account{
		Name: t.Name(), Type: service.AccountTypeAPIKey, Platform: service.PlatformHFsyAPI,
		Credentials: map[string]any{"model_mapping": map[string]any{"sd-2-fast-720": "sd-2-fast-720"}},
	})
	t.Cleanup(func() { require.NoError(t, integrationEntClient.Account.DeleteOneID(account.ID).Exec(ctx)) })
	mustBindAccountToGroup(t, integrationEntClient, account.ID, group.ID, 1)
	t.Cleanup(func() {
		_, err := integrationDB.ExecContext(ctx, "DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2", account.ID, group.ID)
		require.NoError(t, err)
	})

	repo := &channelRepository{db: integrationDB}
	revision := func() string {
		t.Helper()
		value, err := repo.CatalogRevision(ctx)
		require.NoError(t, err)
		require.NotEmpty(t, value.Groups[group.ID].Revision)
		return value.Groups[group.ID].Revision
	}
	before := revision()
	extra := map[string]any{"upstream_billing_probe": map[string]any{"status": "ok"}}
	require.NoError(t, integrationEntClient.Account.UpdateOneID(account.ID).SetExtra(extra).Exec(ctx))
	require.Equal(t, before, revision())
	extra["video_lt_hidden_models"] = []string{"sd-2-fast-720"}
	require.NoError(t, integrationEntClient.Account.UpdateOneID(account.ID).SetExtra(extra).Exec(ctx))
	require.NotEqual(t, before, revision())
	delete(extra, "video_lt_hidden_models")
	require.NoError(t, integrationEntClient.Account.UpdateOneID(account.ID).SetExtra(extra).Exec(ctx))
	require.Equal(t, before, revision())
}
