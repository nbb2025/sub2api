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
 CREATE TABLE redeem_codes(id bigint,value numeric,type text,used_by bigint,status text,used_at timestamptz);
 INSERT INTO users(id,email) VALUES(1,'host@example.invalid'),(2,'guest@example.invalid'),(3,'other@example.invalid')`)
	for _, name := range []string{"092_payment_orders.sql", "093_payment_audit_logs.sql", "102_add_out_trade_no_to_payment_orders.sql", "254_recharge_campaigns.sql", "255_recharge_team_management.sql", "255_recharge_team_management.sql", "257_recharge_rewards_and_edits.sql"} {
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
	require.Equal(t, "CNY", overview.Plazas[0].Currency)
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
	page, err := svc.AdminTeams(ctx, 1, "open", "host@example.invalid", "", 1)
	require.NoError(t, err)
	require.Equal(t, 1, page.Total)
	require.Contains(t, string(page.Items[0]), "internal note")
	run("UPDATE payment_orders SET recharge_code='PAY-1-87542' WHERE id=1")
	page, err = svc.AdminTeams(ctx, 0, "", "PAY-1-87542", "", 1)
	require.NoError(t, err)
	require.Equal(t, 1, page.Total)
	require.NotContains(t, string(page.Items[0]), "PAY-1-87542")
	page, err = svc.AdminTeams(ctx, 0, "", "PAY-1-87543", "", 1)
	require.NoError(t, err)
	require.Zero(t, page.Total)
	join := func(n, uid int64, action string) error {
		tx, err := c.Tx(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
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
	// All three paid on time. Delay the third balance credit and the worker,
	// then attempt to change the bonus window in this interval.
	require.NoError(t, join(3, 3, "plaza"))
	run(`UPDATE payment_orders SET status='COMPLETED',paid_at=now(),out_trade_no='ext-test-2' WHERE id=2;
	UPDATE recharge_entries SET state='counted' WHERE order_id=2;
	UPDATE payment_orders SET status='PAID',paid_at=now() WHERE id=3`)
	next := time.Now().Add(2 * time.Hour)
	require.ErrorContains(t, edit(9, true, 3, TeamEdit{SprintUntil: &next}), "已满")
	further := time.Now().Add(5 * time.Hour)
	require.ErrorContains(t, edit(9, true, 3, TeamEdit{Expires: &further}), "已满")
	page, err = svc.AdminTeams(ctx, 0, "settling", "ext-test-2", "public", 1)
	require.NoError(t, err)
	require.Equal(t, 1, page.Total)
	require.Contains(t, string(page.Items[0]), "internal note")
	require.Contains(t, string(page.Items[0]), "ext-test-2")
	require.Contains(t, string(page.Items[0]), "campaign")
	overview, err = svc.RechargeOverview(ctx, 1)
	require.NoError(t, err)
	require.True(t, overview.Mine[0].Settling)
	stats, err := svc.AdminCampaigns(ctx)
	require.NoError(t, err)
	require.Len(t, stats, 2)
	var counts struct{ Active, Listed, Settling int }
	require.NoError(t, json.Unmarshal(stats[1], &counts))
	require.Equal(t, 1, counts.Settling)
	require.Zero(t, counts.Active)
	require.Zero(t, counts.Listed)
	run(`UPDATE recharge_teams SET expires_at=now()-interval '1 second' WHERE code='internal'`)
	page, err = svc.AdminTeams(ctx, 0, "ended", "", "", 1)
	require.NoError(t, err)
	require.Zero(t, page.Total)
	page, err = svc.AdminTeams(ctx, 1, "settling", "", "", 1)
	require.NoError(t, err)
	require.Equal(t, 1, page.Total)
	// A successful full refund removes the seat from the eligible roster.
	run(`UPDATE recharge_teams SET expires_at=now()+interval '4 hours' WHERE code='internal';
	UPDATE payment_orders SET status='REFUNDED',refund_amount=amount,refund_at=now() WHERE id IN (2,3)`)
	page, err = svc.AdminTeams(ctx, 0, "open", "PAY-3", "public", 1)
	require.NoError(t, err)
	require.Equal(t, 1, page.Total)
	require.Contains(t, string(page.Items[0]), "REFUNDED")
	require.Contains(t, string(page.Items[0]), "ext-test-2")
	_, err = svc.AdminTeams(ctx, 0, "open", "", "bogus", 1)
	require.Error(t, err)
	run("UPDATE recharge_entries SET state='released' WHERE order_id IN (2,3)")
	require.NoError(t, edit(9, true, 3, closeTeam))
	list(0)
	require.Error(t, join(4, 3, "plaza"))
	require.Error(t, edit(9, true, 4, TeamEdit{Listing: &public}))
	page, err = svc.AdminTeams(ctx, 1, "ended", "1", "", 1)
	require.NoError(t, err)
	require.Equal(t, 1, page.Total)
	run(`INSERT INTO payment_orders(id,user_id,amount,pay_amount,expires_at,status) VALUES(55,3,18,90,now(),'FAILED');
	INSERT INTO recharge_teams(code,campaign_id,host_user_id,price,state,expires_at) VALUES('failed',1,3,'{}','expired',now());
	INSERT INTO recharge_entries(order_id,campaign_id,user_id,team_code,state,hold_until) VALUES(55,1,3,'failed','released',now())`)
	page, err = svc.AdminTeams(ctx, 1, "unstarted", "PAY-55", "", 1)
	require.NoError(t, err)
	require.Equal(t, 1, page.Total)
	require.Contains(t, string(page.Items[0]), "FAILED")
	page, err = svc.AdminTeams(ctx, 0, "", "#3", "", 1)
	require.NoError(t, err)
	require.Equal(t, 2, page.Total)
	page, err = svc.AdminTeams(ctx, 0, "", "PAY-3", "", 1)
	require.NoError(t, err)
	require.Equal(t, 1, page.Total)
	page, err = svc.AdminTeams(ctx, 1, "ended", "", "", 1)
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

	// Only the user's existing manual adjustment can supplement the team
	// reward. Replayed, malformed or unrelated audit entries have no effect.
	run(`UPDATE recharge_teams SET state='won' WHERE code='internal';
	INSERT INTO redeem_codes VALUES (81,20,'admin_balance',1,'used',now()),(82,20,'admin_balance',2,'used',now()),(83,10,'admin_balance',1,'used',now());
	INSERT INTO payment_audit_logs(order_id,action,detail)
	SELECT '1','TEAM_SPRINT_MAKEUP', jsonb_build_object('team','db3613af-f98d-46be-8329-8b119481de30','bonus_cents',2000,'adjustment_id',x)::text FROM unnest(ARRAY[81,81,82,83,84]) x;
	INSERT INTO payment_audit_logs(order_id,action,detail) VALUES('1','TEAM_SPRINT_MAKEUP','bad-data')`)
	page, err = svc.AdminTeams(ctx, 0, "won", "", "", 1)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Contains(t, string(page.Items[0]), `"makeup":2000`)
	require.NotContains(t, string(page.Items[0]), "adjustment_id")
	overview, err = svc.RechargeOverview(ctx, 1)
	require.NoError(t, err)
	require.EqualValues(t, 2000, overview.Mine[0].Makeup)
	rewards, err := json.Marshal(overview.Rewards)
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(rewards), `"makeup":2000`))
	require.NotContains(t, string(rewards), "adjustment_id")
	other, err := svc.RechargeOverview(ctx, 2)
	require.NoError(t, err)
	rewards, err = json.Marshal(other.Rewards)
	require.NoError(t, err)
	require.NotContains(t, string(rewards), "makeup")

	t.Run("both reward histories project only verified credits in their scope", func(t *testing.T) {
		mine, err := svc.RechargeRewardHistory(ctx, 1, "")
		require.NoError(t, err)
		raw, err := json.Marshal(mine.Items)
		require.NoError(t, err)
		require.Equal(t, 1, strings.Count(string(raw), "\"makeup\":2000"))
		require.NotContains(t, string(raw), "adjustment_id")
		require.NotContains(t, string(raw), "email")
		require.NotContains(t, string(raw), "recharge_code")
		require.NotContains(t, string(raw), "out_trade_no")
		for _, filter := range []string{"#1", "host@example.invalid", "1"} {
			admin, err := svc.AdminRechargeRewards(ctx, 1, "", filter)
			require.NoError(t, err)
			require.Len(t, admin.Items, 2, "group and leader reward only")
			records, err := json.Marshal(admin.Items)
			require.NoError(t, err)
			require.Equal(t, 1, strings.Count(string(records), "\"makeup\":2000"))
			require.Contains(t, string(records), "makeup_at")
			require.NotContains(t, string(records), "adjustment_id")
			require.NotContains(t, string(records), "guest@example.invalid")
		}
		draws, err := svc.AdminRechargeRewards(ctx, 2, "", "#1")
		require.NoError(t, err)
		require.Len(t, draws.Items, 3)
		for _, draw := range draws.Items {
			require.NotContains(t, string(draw), "makeup")
		}
	})

	t.Run("team survives a full page of newer draws", func(t *testing.T) {
		run(`INSERT INTO payment_orders(id,user_id,amount,pay_amount,expires_at,status,paid_at)
 VALUES(91,1,18,90,now()+interval '1h','COMPLETED',now());
 INSERT INTO recharge_entries(order_id,campaign_id,user_id,state,hold_until,draws)
 VALUES(91,2,1,'counted',now()+interval '1h',100);
 INSERT INTO recharge_rewards(order_id,slot,cents,credited_at,created_at)
 SELECT 91,slot,50,now(),now()+interval '1 second' FROM generate_series(1,100) AS slot`)
		defer run("DELETE FROM recharge_rewards WHERE order_id=91; DELETE FROM recharge_entries WHERE order_id=91; DELETE FROM payment_orders WHERE id=91")
		o, err := svc.RechargeOverview(ctx, 1)
		require.NoError(t, err)
		require.Len(t, o.Rewards, 100)
		require.Len(t, o.Mine, 1)
		require.Equal(t, id, o.Mine[0].DisplayID)
		require.EqualValues(t, 2000, o.Mine[0].Makeup)
		for _, draw := range o.Rewards {
			require.NotContains(t, string(draw), "makeup")
		}
	})

	t.Run("ambiguous adjustment is excluded across pages and searches", func(t *testing.T) {
		run(`INSERT INTO payment_orders(id,user_id,amount,pay_amount,expires_at,status,paid_at)
 VALUES(92,1,18,90,now()+interval '1h','COMPLETED',now());
 INSERT INTO recharge_teams(code,display_id,campaign_id,host_user_id,price,state,expires_at)
 VALUES('audit2','fb3613af-f98d-46be-8329-8b119481de31',2,1,'{}','won',now());
 INSERT INTO recharge_entries(order_id,campaign_id,user_id,team_code,state,hold_until)
 VALUES(92,2,1,'audit2','counted',now()+interval '1h');
 INSERT INTO recharge_rewards(order_id,slot,cents,credited_at) VALUES(92,0,2000,now());
 INSERT INTO payment_audit_logs(order_id,action,detail)
 VALUES('92','TEAM_SPRINT_MAKEUP','{"team":"fb3613af-f98d-46be-8329-8b119481de31","bonus_cents":2000,"adjustment_id":81}')`)
		for _, filter := range []struct {
			campaign int64
			q        string
			count    int
		}{{0, "", 2}, {1, "", 1}, {0, "PAY-1", 1}, {0, "PAY-92", 1}} {
			p, err := svc.AdminTeams(ctx, filter.campaign, "won", filter.q, "", 1)
			require.NoError(t, err)
			require.Len(t, p.Items, filter.count)
			for _, g := range p.Items {
				require.Contains(t, string(g), `"makeup_conflict":true`)
				require.NotContains(t, string(g), `"makeup":`)
				require.NotContains(t, string(g), "adjustment_id")
			}
		}
		o, err := svc.RechargeOverview(ctx, 1)
		require.NoError(t, err)
		require.Len(t, o.Mine, 2)
		for _, g := range o.Mine {
			require.Zero(t, g.Makeup)
		}
		raw, err := json.Marshal(o)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "makeup")
		report, err := svc.AdminRechargeRewards(ctx, 1, "", "#1")
		require.NoError(t, err)
		records, err := json.Marshal(report.Items)
		require.NoError(t, err)
		require.Contains(t, string(records), "\"makeup_conflict\":true")
		require.NotContains(t, string(records), "\"makeup\":")
		mine, err := svc.RechargeRewardHistory(ctx, 1, "")
		require.NoError(t, err)
		private, err := json.Marshal(mine.Items)
		require.NoError(t, err)
		require.NotContains(t, string(private), "makeup")
		// A different eligible adjustment for the same amount is legitimate.
		run(`INSERT INTO redeem_codes VALUES(85,20,'admin_balance',1,'used',now());
 UPDATE payment_audit_logs SET detail=replace(detail,'"adjustment_id":81','"adjustment_id":85') WHERE order_id='92'`)
		o, err = svc.RechargeOverview(ctx, 1)
		require.NoError(t, err)
		require.Len(t, o.Mine, 2)
		for _, g := range o.Mine {
			require.EqualValues(t, 2000, g.Makeup)
		}
	})
}
