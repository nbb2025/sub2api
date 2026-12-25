//go:build unit

package repository

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Run the complete migration history on a fresh disposable database and
// exercise signup through the production user, setting and affiliate stores.
func TestRechargeSignupPostgres(t *testing.T) {
	dir := os.Getenv("RECHARGE_TEST_SOCKET")
	if dir == "" {
		t.Skip("requires an isolated local PostgreSQL service with CREATEDB")
	}
	require.True(t, filepath.IsAbs(dir) && !strings.ContainsAny(dir, " '\\"))
	ctx := t.Context()
	dsn := "sslmode=disable user=rc_test host=" + dir + " dbname="
	admin, err := sql.Open("postgres", dsn+"rc_test")
	require.NoError(t, err)
	defer func() { _ = admin.Close() }()
	name := fmt.Sprintf("rc_signup_%d", time.Now().UnixNano())
	_, err = admin.ExecContext(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	defer func() {
		_, dropErr := admin.ExecContext(ctx, "DROP DATABASE "+name)
		require.NoError(t, dropErr)
	}()
	db, err := sql.Open("postgres", dsn+name)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, ApplyMigrations(ctx, db))
	c, err := dbent.Open("postgres", dsn+name)
	require.NoError(t, err)
	defer func() { _ = c.Close() }()
	cfg := &config.Config{}
	cfg.JWT.Secret = uuid.NewString()
	cfg.JWT.AccessTokenExpireMinutes = 5
	settings := NewSettingRepository(c)
	for key, value := range map[string]string{
		service.SettingKeyRegistrationEnabled:         "true",
		service.SettingKeyAffiliateEnabled:            "true",
		service.SettingKeyAffiliateRebateDurationDays: "1",
		service.SettingKeyAffiliateRebateRate:         "10",
	} {
		require.NoError(t, settings.Set(ctx, key, value))
	}
	features := service.NewSettingService(settings, cfg)
	store := NewAffiliateRepository(c, db)
	aff := service.NewAffiliateService(store, features, nil, nil)
	auth := service.NewAuthService(c, NewUserRepository(c, db), nil, nil, cfg, features, nil, nil, nil, nil, nil, aff, nil)
	register := func(email, stale, teamToken string) (*service.User, error) {
		userToken, u, e := auth.RegisterFromInvite(ctx, email, uuid.NewString(), "", "", "", stale, teamToken)
		if e == nil {
			require.NotEmpty(t, userToken)
		}
		return u, e
	}
	host, err := register("host@example.invalid", "", "")
	require.NoError(t, err)
	member, err := register("member@example.invalid", "", "")
	require.NoError(t, err)
	hostProfile, err := store.EnsureUserAffiliate(ctx, host.ID)
	require.NoError(t, err)
	exec := func(stmt string, args ...any) {
		t.Helper()
		_, e := db.ExecContext(ctx, stmt, args...)
		require.NoError(t, e)
	}
	code, token := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO recharge_campaigns(id,enabled,rules) VALUES(1,true,jsonb_build_object('permanent_aff',true,'end',now()+interval '1 day'))`)
	exec(`INSERT INTO recharge_teams(code,campaign_id,host_user_id,price,state,expires_at) VALUES($1,1,$2,'{}','open',now()+interval '1 hour')`, code, host.ID)
	exec(`INSERT INTO payment_orders(id,user_id,amount,pay_amount,expires_at,status,paid_at) VALUES(1,$1,10,10,now()+interval '1 hour','COMPLETED',now())`, member.ID)
	exec(`INSERT INTO recharge_entries(order_id,campaign_id,user_id,team_code,state,hold_until) VALUES(1,1,$1,$2,'counted',now()+interval '1 hour')`, member.ID, code)
	exec(`INSERT INTO recharge_team_links(token,team_code,user_id,short_url) VALUES($1,$2,$3,'https://short.invalid/member')`, token, code, member.ID)
	exec("UPDATE users SET status='disabled' WHERE id=$1", member.ID)
	_, err = register("blocked@example.invalid", "", token)
	require.ErrorIs(t, err, service.ErrAffiliateCodeInvalid)
	exec("UPDATE users SET status='active' WHERE id=$1", member.ID)
	exec("UPDATE recharge_campaigns SET enabled=false WHERE id=1")
	paused, err := register("paused@example.invalid", hostProfile.AffCode, token)
	require.NoError(t, err)
	pausedProfile, err := store.EnsureUserAffiliate(ctx, paused.ID)
	require.NoError(t, err)
	require.Nil(t, pausedProfile.InviterID)
	exec("UPDATE recharge_campaigns SET enabled=true WHERE id=1")
	const email = "invited@example.invalid"
	_, err = register(email, hostProfile.AffCode, code)
	require.ErrorIs(t, err, service.ErrAffiliateCodeInvalid)
	invited, err := register(email, hostProfile.AffCode, token)
	require.NoError(t, err, "failed attribution must roll back account creation")
	_, err = register(email, "", token)
	require.ErrorIs(t, err, service.ErrEmailExists)
	profile, err := store.EnsureUserAffiliate(ctx, invited.ID)
	require.NoError(t, err)
	require.NotNil(t, profile.InviterID)
	require.Equal(t, member.ID, *profile.InviterID)
	credited, err := store.EnsureUserAffiliate(ctx, member.ID)
	require.NoError(t, err)
	require.Equal(t, 1, credited.AffCount)
	hostProfile, err = store.EnsureUserAffiliate(ctx, host.ID)
	require.NoError(t, err)
	require.Zero(t, hostProfile.AffCount)
	original, err := store.IsPermanentTeamInvite(ctx, invited.ID, host.ID)
	require.NoError(t, err)
	require.False(t, original)
	exec("UPDATE recharge_campaigns SET enabled=false WHERE id=1")
	exec(`UPDATE user_affiliates SET created_at=now()-interval '365 days' WHERE user_id=$1`, invited.ID)
	rebate, err := aff.AccrueInviteRebate(ctx, invited.ID, 100)
	require.NoError(t, err)
	require.Equal(t, float64(10), rebate)
	exec(`INSERT INTO payment_orders(id,user_id,amount,pay_amount,expires_at,status,paid_at)
          SELECT n,$1,10,10,now()+interval '1 hour','COMPLETED',now() FROM generate_series(2,17) n`, invited.ID)
	t.Run("require_paid_order_of_invitee", func(t *testing.T) {
		exec("UPDATE payment_orders SET paid_at=NULL WHERE id=2")
		for _, id := range []int64{1, 2} {
			amount, e := aff.AccrueInviteRebateForOrder(ctx, invited.ID, 10, &id)
			require.NoError(t, e)
			require.Zero(t, amount)
		}
		exec("UPDATE payment_orders SET paid_at=now() WHERE id=2")
	})
	batch := func(t *testing.T, same bool) float64 {
		t.Helper()
		type result struct {
			amount float64
			err    error
		}
		start := make(chan struct{})
		done := make(chan result, 16)
		for i := range 16 {
			go func() {
				<-start
				id := int64(i + 2)
				if same {
					id = 2
				}
				amount, e := aff.AccrueInviteRebateForOrder(ctx, invited.ID, 10, &id)
				done <- result{amount, e}
			}()
		}
		close(start)
		var sum float64
		for range 16 {
			got := <-done
			require.NoError(t, got.err)
			sum += got.amount
		}
		return sum
	}
	t.Run("concurrent_order_idempotency", func(t *testing.T) {
		require.Equal(t, 1.0, batch(t, true))
		require.Zero(t, batch(t, true))
	})
	t.Run("concurrent_distinct_orders_share_one_cap", func(t *testing.T) {
		var before float64
		require.NoError(t, db.QueryRowContext(ctx, "SELECT aff_history_quota FROM user_affiliates WHERE user_id=$1", member.ID).Scan(&before))
		require.NoError(t, settings.Set(ctx, service.SettingKeyAffiliateRebatePerInviteeCap, fmt.Sprintf("%.2f", before+1.25)))
		require.NoError(t, settings.Set(ctx, service.SettingKeyAffiliateRebateFreezeHours, "12"))
		require.Equal(t, 1.25, batch(t, false))
		require.Zero(t, batch(t, false))
		var history, frozen, ledger float64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT aff_history_quota,aff_frozen_quota,(SELECT sum(amount) FROM user_affiliate_ledger WHERE user_id=$1 AND action='accrue') FROM user_affiliates WHERE user_id=$1`, member.ID).Scan(&history, &frozen, &ledger))
		require.Equal(t, before+1.25, history)
		require.Equal(t, history, ledger)
		require.Equal(t, 1.25, frozen)
	})
}
