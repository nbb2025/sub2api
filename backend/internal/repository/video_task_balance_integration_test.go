//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestNativeVideoReservationAndRevokedSubscription(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	suffix := uuid.NewString()
	user := mustCreateUser(t, client, &service.User{Email: "video-hold-" + suffix + "@example.com", Balance: 1})
	group := mustCreateGroup(t, client, &service.Group{Name: "video-hold-" + suffix, Platform: service.PlatformBailian, RateMultiplier: 1})
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, GroupID: &group.ID, Key: "sk-video-hold-" + suffix, Quota: 100})
	account := mustCreateAccount(t, client, &service.Account{Name: "video-hold-" + suffix, Platform: service.PlatformBailian, Type: service.AccountTypeAPIKey})
	key.Group, key.User = group, user
	t.Cleanup(func() {
		for _, entry := range []struct {
			query string
			id    int64
		}{
			{"DELETE FROM video_task_balance_holds WHERE user_id=$1", user.ID},
			{"DELETE FROM bailian_video_tasks WHERE payload->>'user_id'=$1::bigint::text", user.ID},
			{"DELETE FROM usage_logs WHERE api_key_id=$1", key.ID},
			{"DELETE FROM usage_billing_dedup WHERE api_key_id=$1", key.ID},
			{"DELETE FROM user_subscriptions WHERE user_id=$1", user.ID},
			{"DELETE FROM api_keys WHERE id=$1", key.ID},
			{"DELETE FROM accounts WHERE id=$1", account.ID},
			{"DELETE FROM groups WHERE id=$1", group.ID},
			{"DELETE FROM users WHERE id=$1", user.ID},
		} {
			_, err := integrationDB.ExecContext(ctx, entry.query, entry.id)
			require.NoError(t, err, "cleanup video settlement fixture")
		}
	})

	repo := NewUsageBillingRepository(client, integrationDB).(*usageBillingRepository)
	lanes := service.NewUsageBillingLaneCombiner(repo)
	t.Cleanup(lanes.Stop)
	cfg := &config.Config{APIKeyAuth: config.APIKeyAuthCacheConfig{L2TTLSeconds: 60}}
	keys := service.NewAPIKeyService(NewAPIKeyRepository(client, integrationDB), NewUserRepository(client, integrationDB),
		NewGroupRepository(client, integrationDB), nil, nil, NewAPIKeyCache(testRedis(t)), cfg)
	svc := service.NewOpenAIGatewayService(nil, newUsageLogRepositoryWithSQL(client, integrationDB), lanes,
		nil, nil, nil, nil, cfg, nil, nil, service.NewBillingService(cfg, nil), nil,
		&service.BillingCacheService{}, nil, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	const model = "wan3.0-video"
	newTask := func(holdID string, subscriptionID *int64) *service.BailianVideoTask {
		t.Helper()
		task := &service.BailianVideoTask{TaskID: service.BailianTaskKey(uuid.NewString()), APIKeyID: key.ID,
			UserID: user.ID, AccountID: account.ID, GroupID: group.ID, Pending: service.GrokVideoPendingBilling{
				Model: model, Platform: service.PlatformBailian, BailianPricing: &service.BailianVideoPricingSnapshot{
					BalanceHoldID: holdID, SubscriptionID: subscriptionID, Prices: map[string]float64{"720p": .2},
					BillingModels: map[string]string{"720p": model}, RateMultiplier: 1, KeyQuota: 100,
				},
			},
		}
		persisted, err := svc.StoreBailianVideoTask(ctx, task)
		require.NoError(t, err)
		require.True(t, persisted)
		return task
	}
	balances := func(available, frozen string) {
		t.Helper()
		var gotAvailable, gotFrozen string
		require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT balance::text, frozen_balance::text FROM users WHERE id=$1", user.ID).Scan(&gotAvailable, &gotFrozen))
		require.Equal(t, available, gotAvailable)
		require.Equal(t, frozen, gotFrozen)
	}
	authBalance := func(want float64) {
		t.Helper()
		cachedKey, err := keys.GetByKey(ctx, key.Key)
		require.NoError(t, err)
		require.Equal(t, want, cachedKey.User.Balance)
	}
	usage := &domain.VideoUsage{Provider: service.PlatformBailian, InputVideoDuration: json.Number("1"),
		OutputVideoDuration: json.Number("2"), Duration: json.Number("3"), Resolution: "720p"}
	record := func(task *service.BailianVideoTask) error {
		return svc.RecordUsage(ctx, &service.OpenAIRecordUsageInput{APIKey: key, User: user, Account: account, APIKeyService: keys,
			Result: &service.OpenAIForwardResult{RequestID: service.StableGrokVideoBillingRequestID(task.TaskID),
				ResponseID: task.TaskID, Model: model, BillingModel: model, VideoCount: 1,
				VideoResolution: "720p", VideoUsage: usage, BailianVideoPricing: task.Pending.BailianPricing},
		})
	}

	authBalance(1)
	firstHold, err := svc.ReserveVideoTaskBalance(ctx, key, .8, keys)
	require.NoError(t, err)
	authBalance(.2)
	first := newTask(firstHold, nil)
	require.NoError(t, repo.SaveBailianVideoTask(ctx, first))
	releasedUser, err := repo.ReleaseUnboundVideoTaskBalance(ctx, firstHold)
	require.NoError(t, err)
	require.Zero(t, releasedUser, "request return must not release an accepted task's hold")
	require.ErrorIs(t, repo.ReserveVideoTaskBalance(ctx, uuid.NewString(), user.ID, key.ID, .8), service.ErrInsufficientBalance)
	balances("0.20000000", "0.80000000")

	require.NoError(t, svc.FinishUnsuccessfulVideoTask(ctx, first, "failed", keys))
	authBalance(1)
	releasedUser, err = repo.FinishUnsuccessfulBailianVideoTask(ctx, first.StorageKey(), "", "failed")
	require.NoError(t, err)
	require.Zero(t, releasedUser)
	require.Error(t, repo.ObserveBailianVideoUsage(ctx, first.StorageKey(), usage), "late usage cannot replace a committed failure")
	balances("1.00000000", "0.00000000")

	// An expired lease cannot release a live job. An unleased expiry can
	// only refund once, and must never override already observed usage.
	expiringHold, err := svc.ReserveVideoTaskBalance(ctx, key, 1, keys)
	require.NoError(t, err)
	expiring := newTask(expiringHold, nil)
	releasedUser, err = repo.FinishUnsuccessfulBailianVideoTask(ctx, expiring.StorageKey(), "stale-worker", "expired")
	require.NoError(t, err)
	require.Zero(t, releasedUser)
	balances("0.00000000", "1.00000000")
	require.NoError(t, svc.FinishUnsuccessfulVideoTask(ctx, expiring, "expired", keys))
	require.NoError(t, svc.FinishUnsuccessfulVideoTask(ctx, expiring, "expired", keys))
	balances("1.00000000", "0.00000000")
	authBalance(1)

	secondHold, err := svc.ReserveVideoTaskBalance(ctx, key, .8, keys)
	require.NoError(t, err)
	authBalance(.2)
	second := newTask(secondHold, nil)
	require.NoError(t, repo.ObserveBailianVideoUsage(ctx, second.StorageKey(), usage))
	require.NoError(t, svc.FinishUnsuccessfulVideoTask(ctx, second, "expired", keys))
	balances("0.20000000", "0.80000000")
	require.NoError(t, record(second))
	require.NoError(t, record(second))
	balances("0.40000000", "0.00000000")
	authBalance(.4)

	unboundHold := uuid.NewString()
	require.NoError(t, repo.ReserveVideoTaskBalance(ctx, unboundHold, user.ID, key.ID, .3))
	_, err = integrationDB.ExecContext(ctx, "UPDATE video_task_balance_holds SET created_at=NOW()-INTERVAL '25 hours' WHERE id=$1", unboundHold)
	require.NoError(t, err)
	expired, err := repo.ExpiredUnboundVideoTaskBalanceIDs(ctx)
	require.NoError(t, err)
	require.Contains(t, expired, unboundHold)
	releasedUser, err = repo.ReleaseUnboundVideoTaskBalance(ctx, unboundHold)
	require.NoError(t, err)
	require.Equal(t, user.ID, releasedUser)
	balances("0.40000000", "0.00000000")

	revoked := mustCreateSubscription(t, client, &service.UserSubscription{UserID: user.ID, GroupID: group.ID})
	task := newTask("", &revoked.ID)
	subs := service.NewSubscriptionService(nil, NewUserSubscriptionRepository(client), nil, client, cfg)
	t.Cleanup(subs.Stop)
	require.NoError(t, subs.RevokeSubscription(ctx, revoked.ID))
	replacement := mustCreateSubscription(t, client, &service.UserSubscription{UserID: user.ID, GroupID: group.ID})
	require.NoError(t, repo.ObserveBailianVideoUsage(ctx, task.StorageKey(), usage))
	require.NoError(t, record(task))
	require.NoError(t, record(task))
	balances("0.40000000", "0.00000000")
	var oldSpend, replacementSpend float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT daily_usage_usd FROM user_subscriptions WHERE id=$1 AND deleted_at IS NOT NULL", revoked.ID).Scan(&oldSpend))
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT daily_usage_usd FROM user_subscriptions WHERE id=$1", replacement.ID).Scan(&replacementSpend))
	require.Equal(t, .6, oldSpend)
	require.Zero(t, replacementSpend)
	_, err = repo.Apply(ctx, &service.UsageBillingCommand{RequestID: uuid.NewString(), UserID: user.ID, AccountID: account.ID,
		APIKeyID: key.ID, SubscriptionID: &revoked.ID, SubscriptionCost: .5})
	require.ErrorIs(t, err, service.ErrSubscriptionNotFound, "normal usage cannot charge a revoked subscription")
	var logCount int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM usage_logs WHERE api_key_id=$1", key.ID).Scan(&logCount))
	require.Equal(t, 2, logCount)
}

func TestNativeVideoConcurrentBalanceReservationsAndRefunds(t *testing.T) {
	ctx := t.Context()
	client := testEntClient(t)
	suffix := uuid.NewString()
	user := mustCreateUser(t, client, &service.User{Email: "video-race-" + suffix + "@example.com", Balance: 1})
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: "sk-video-race-" + suffix})
	t.Cleanup(func() {
		ctx := context.Background()
		_, err := integrationDB.ExecContext(ctx, "DELETE FROM video_task_balance_holds WHERE user_id=$1", user.ID)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(ctx, "DELETE FROM api_keys WHERE id=$1", key.ID)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(ctx, "DELETE FROM users WHERE id=$1", user.ID)
		require.NoError(t, err)
	})
	repo := NewUsageBillingRepository(client, integrationDB).(*usageBillingRepository)
	checkFunds := func(wantBalance, wantFrozen float64, wantHolds int) {
		t.Helper()
		var available, frozen float64
		var holds int
		require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance, frozen_balance,
			(SELECT COUNT(*) FROM video_task_balance_holds WHERE user_id=$1) FROM users WHERE id=$1`, user.ID).
			Scan(&available, &frozen, &holds))
		require.Equal(t, wantBalance, available)
		require.Equal(t, wantFrozen, frozen)
		require.Equal(t, wantHolds, holds)
	}

	// Either request fits, both together do not. The losing transaction must
	// roll back its hold row as well as the attempted wallet update.
	ids := [2]string{uuid.NewString(), uuid.NewString()}
	var reserveErr [2]error
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			<-start
			reserveErr[i] = repo.ReserveVideoTaskBalance(ctx, ids[i], user.ID, key.ID, .75)
		})
	}
	close(start)
	wg.Wait()
	winner := 0
	if reserveErr[0] != nil {
		winner = 1
	}
	require.NoError(t, reserveErr[winner])
	require.ErrorIs(t, reserveErr[1-winner], service.ErrInsufficientBalance)
	checkFunds(.25, .75, 1)

	// A request timeout and a cleanup worker may attempt the same release.
	var refunded [2]int64
	var releaseErr [2]error
	release := make(chan struct{})
	for i := range refunded {
		wg.Go(func() {
			<-release
			refunded[i], releaseErr[i] = repo.ReleaseUnboundVideoTaskBalance(ctx, ids[winner])
		})
	}
	close(release)
	wg.Wait()
	for _, err := range releaseErr {
		require.NoError(t, err)
	}
	require.ElementsMatch(t, []int64{user.ID, 0}, refunded[:])
	checkFunds(1, 0, 0)
}
