//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

type rewardHistoryFixture struct{ RedeemCodeRepository }

func (rewardHistoryFixture) SumPositiveBalanceByUser(context.Context, int64) (float64, error) {
	return 180, nil
}
func (rewardHistoryFixture) ListByUserPaginated(context.Context, int64, pagination.PaginationParams, string) ([]RedeemCode, *pagination.PaginationResult, error) {
	return []RedeemCode{{ID: 5, Type: "balance", CreatedAt: time.Now().Add(-24 * time.Hour)}}, &pagination.PaginationResult{Total: 1}, nil
}

func TestRechargeManagementPostgres(t *testing.T) {
	dir := os.Getenv("RECHARGE_TEST_SOCKET")
	if dir == "" {
		t.Skip("set RECHARGE_TEST_SOCKET to disposable local PostgreSQL socket")
	}
	require.True(t, filepath.IsAbs(dir) && !strings.ContainsAny(dir, " '\\"))
	schema := fmt.Sprintf("mgmt_%d", time.Now().UnixNano())
	c, err := dbent.Open("postgres", "user=rc_test dbname=rc_test sslmode=disable host="+dir+" search_path="+schema)
	require.NoError(t, err)
	defer c.Close()
	ctx := t.Context()
	run := func(q string, args ...any) {
		t.Helper()
		_, err := c.ExecContext(ctx, q, args...)
		require.NoError(t, err)
	}
	run("CREATE SCHEMA " + schema)
	defer run("DROP SCHEMA " + schema + " CASCADE")
	run(`CREATE TABLE users(id bigint PRIMARY KEY,email text,status text DEFAULT 'active',deleted_at timestamptz);
 CREATE TABLE payment_provider_instances(id bigint PRIMARY KEY,provider_key varchar(30));
 CREATE TABLE user_affiliate_ledger(id bigint,user_id bigint,action text,amount numeric,created_at timestamptz);
 CREATE TABLE redeem_codes(id bigint,value numeric,type text,used_by bigint,status text);
 INSERT INTO users(id,email) VALUES(1,'host@example.invalid'),(2,'guest@example.invalid'),(3,'other@example.invalid')`)
	for _, name := range []string{"092_payment_orders.sql", "093_payment_audit_logs.sql", "254_recharge_campaigns.sql", "255_recharge_team_management.sql", "255_recharge_team_management.sql"} {
		raw, err := migrations.FS.ReadFile(name)
		require.NoError(t, err)
		run(string(raw))
	}
	svc := &PaymentService{entClient: c, configService: NewPaymentConfigService(c, &paymentConfigSettingRepoStub{values: map[string]string{SettingBalanceRechargeMult: "0.2"}}, nil)}
	r := exampleRecharge()
	r.SprintMinutes = 15
	r.Size = 3
	rules, _ := json.Marshal(r)
	run("INSERT INTO recharge_campaigns(id,rules,enabled) VALUES(1,$1,true),(2,jsonb_set($1::jsonb,'{title}','\"Draw\"'),true)", string(rules))
	run(`INSERT INTO payment_orders(id,user_id,amount,pay_amount,expires_at,status,paid_at) VALUES(1,1,18,90,now()+interval '1h','COMPLETED',now());
 INSERT INTO recharge_teams(code,display_id,campaign_id,host_user_id,price,state,expires_at,opened_at,sprint_until)
 VALUES('internal','db3613af-f98d-46be-8329-8b119481de30',1,1,'{"credit":1800,"pay":9000,"extra":200}','open',now()+interval '2 hours',now()-interval '1h',now()-interval '45 minutes');
 INSERT INTO recharge_entries(order_id,campaign_id,user_id,team_code,state,hold_until) VALUES(1,1,1,'internal','counted',now()+interval '1h')`)
	const id = "db3613af-f98d-46be-8329-8b119481de30"
	public, hidden := "public", "hidden"
	list := func(want int) {
		t.Helper()
		ts, err := svc.RechargePlaza(ctx, 2, 1, 1)
		require.NoError(t, err)
		require.Len(t, ts, want)
		if want > 0 {
			require.Empty(t, ts[0].Code)
			require.Equal(t, id, ts[0].DisplayID)
			require.False(t, ts[0].IsHost)
			raw, _ := json.Marshal(ts)
			require.NotContains(t, string(raw), "internal")
			require.NotContains(t, string(raw), "@")
		}
	}
	edit := func(uid int64, admin bool, rev int64, p TeamEdit) error {
		p.Revision = &rev
		return svc.EditRechargeTeam(ctx, 1, uid, id, admin, p)
	}
	list(0)
	require.Error(t, edit(1, false, 0, TeamEdit{Listing: &public}))
	require.NoError(t, svc.SetCampaignPlaza(ctx, 1, 9, true))
	list(0)
	require.Error(t, edit(2, false, 0, TeamEdit{Listing: &public}))
	require.NoError(t, edit(1, false, 0, TeamEdit{Listing: &public}))
	list(1)
	overview, err := svc.RechargeOverview(ctx, 1)
	require.NoError(t, err)
	require.Len(t, overview.Plazas, 1)
	require.Equal(t, public, overview.Mine[0].Listing)
	require.EqualValues(t, 1, overview.Mine[0].Revision)
	require.True(t, overview.Mine[0].IsHost)
	require.NoError(t, edit(9, true, 1, TeamEdit{Listing: &hidden}))
	list(0)
	require.Error(t, edit(1, false, 2, TeamEdit{Listing: &public}))
	until := time.Now().Add(time.Hour)
	later := time.Now().Add(time.Hour * 4)
	note := "internal note"
	require.Error(t, edit(9, true, 2, TeamEdit{SprintUntil: &later}))
	require.NoError(t, edit(9, true, 2, TeamEdit{Listing: &public, SprintUntil: &until, Expires: &later, Note: &note}))
	list(1)
	require.Error(t, edit(9, true, 2, TeamEdit{Listing: &hidden}))
	page, err := svc.AdminTeams(ctx, 1, "open", "host@example.invalid", 1)
	require.NoError(t, err)
	require.Equal(t, 1, page.Total)
	require.Contains(t, string(page.Items[0]), "internal note")
	join := func(n, uid int64, action string) error {
		tx, err := c.Tx(ctx)
		require.NoError(t, err)
		defer tx.Rollback()
		_, err = tx.Client().ExecContext(ctx, "INSERT INTO payment_orders(id,user_id,amount,pay_amount,expires_at) VALUES($1,$2,18,90,now()+interval '1 hour')", n, uid)
		require.NoError(t, err)
		pick := &RechargeSelection{Campaign: 1, Action: action, Code: id, Price: r.quote(.2)}
		if err = bindRecharge(ctx, tx.Client(), &dbent.PaymentOrder{ID: n, UserID: uid, OrderType: "balance", ExpiresAt: time.Now().Add(time.Hour)}, CreateOrderRequest{Team: pick, campaignCurrency: "CNY"}, .2, 100); err != nil {
			return err
		}
		return tx.Commit()
	}
	require.Error(t, join(2, 2, "join"))
	require.NoError(t, svc.SetCampaignPlaza(ctx, 1, 9, false))
	list(0)
	require.Error(t, join(2, 2, "plaza"))
	require.NoError(t, svc.SetCampaignPlaza(ctx, 1, 9, true))
	require.NoError(t, join(2, 2, "plaza"))
	list(0)
	one := 1
	closeTeam := TeamEdit{Close: true, Paid: &one, Reason: "confirmed close"}
	require.Error(t, edit(9, true, 3, closeTeam))
	run("UPDATE recharge_entries SET state='released' WHERE order_id=2")
	require.NoError(t, edit(9, true, 3, closeTeam))
	list(0)
	require.Error(t, join(3, 3, "plaza"))
	require.Error(t, edit(9, true, 4, TeamEdit{Listing: &public}))
	page, err = svc.AdminTeams(ctx, 1, "ended", "1", 1)
	require.NoError(t, err)
	require.Equal(t, 1, page.Total)
	run(`INSERT INTO payment_orders(id,user_id,amount,pay_amount,expires_at,status) VALUES(55,3,18,90,now(),'FAILED');
	INSERT INTO recharge_teams(code,campaign_id,host_user_id,price,state,expires_at) VALUES('failed',1,3,'{}','expired',now());
	INSERT INTO recharge_entries(order_id,campaign_id,user_id,team_code,state,hold_until) VALUES(55,1,3,'failed','released',now())`)
	page, err = svc.AdminTeams(ctx, 1, "unstarted", "PAY-55", 1)
	require.NoError(t, err)
	require.Equal(t, 1, page.Total)
	require.Contains(t, string(page.Items[0]), "FAILED")
	page, err = svc.AdminTeams(ctx, 1, "ended", "", 1)
	require.NoError(t, err)
	require.Equal(t, 1, page.Total)
	run(`INSERT INTO user_affiliate_ledger VALUES(1,1,'transfer',5,now()-interval '3h');
 UPDATE recharge_entries SET draw_campaign_id=2 WHERE order_id=1;
 INSERT INTO recharge_rewards(order_id,slot,cents,credited_at) VALUES(1,0,2000,now()),(1,-1,100,now()),(1,1,50,now()),(1,2,0,now()),(1,3,400,NULL),(2,0,600,now())`)
	a := &adminServiceImpl{entClient: c, redeemCodeRepo: rewardHistoryFixture{}}
	for k, want := range map[string]int{"campaign_reward": 3, "leader_reward": 1, "draw_reward": 1, "team_reward": 1, "": 5} {
		history, total, amt, err := a.GetUserBalanceHistory(ctx, 1, 1, 15, k)
		require.NoError(t, err)
		require.Equal(t, want, len(history))
		require.EqualValues(t, want, total)
		require.Equal(t, 180., amt)
		if k == "draw_reward" {
			require.Equal(t, "Draw", history[0].Notes)
			require.Equal(t, 0.5, history[0].Value)
		}
		if k == "" {
			require.Equal(t, "leader_reward", history[0].Type)
			require.Equal(t, "team_reward", history[1].Type)
			require.Equal(t, "draw_reward", history[2].Type)
			require.Equal(t, "affiliate_balance", history[3].Type)
		}
	}
	history, total, _, err := a.GetUserBalanceHistory(ctx, 1, 2, 2, "")
	require.NoError(t, err)
	require.EqualValues(t, 5, total)
	require.Equal(t, "draw_reward", history[0].Type)
}
