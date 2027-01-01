//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/Wei-Shaw/sub2api/migrations"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func exampleRecharge() RechargeCampaign {
	return RechargeCampaign{Title: "Weekend", Kind: "discount", Currency: "CNY", Face: 10000, Off: 10, Size: 2, Hours: 24, Capacity: 2, Limit: 1, Start: time.Now().Add(-time.Hour), End: time.Now().Add(48 * time.Hour)}
}

func TestRechargeCampaignPrice(t *testing.T) {
	r := exampleRecharge()
	require.NoError(t, r.validate())
	require.Equal(t, RechargePrice{9000, 1800, 200}, r.quote(.2))
	r.SprintMinutes = r.Hours * 60
	require.Error(t, r.validate())
	r.SprintMinutes = 15
	require.NoError(t, r.validate())
	r.SprintMinutes = 0
	r.Kind = "fixed"
	r.Off = 0
	r.Gift = 300
	require.NoError(t, r.validate())
	require.Equal(t, RechargePrice{10000, 2000, 300}, r.quote(.2))
	r.Size = 1
	require.Error(t, r.validate())
	r.Kind = "draw"
	r.Prizes = []RechargePrize{{100, 1}}
	require.Error(t, r.validate(), "fixed gifts require a group")
	r.Gift = 0
	require.NoError(t, r.validate())
	r.Prizes = append(r.Prizes, RechargePrize{100, 2})
	require.Error(t, r.validate())
}

type testLinkTransport func(*http.Request) (*http.Response, error)

func (f testLinkTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRechargeShortLink(t *testing.T) {
	cfg := rechargeLinkConfig{"https://site.invalid", "https://api.invalid/shorten", "secret", "links.invalid"}
	reply := "https://links.invalid/s"
	mock := testLinkTransport(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, "Bearer secret", req.Header.Get("Authorization"))
		payload, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.JSONEq(t, `{"url":"https://site.invalid/team/abc"}`, string(payload))
		return &http.Response{StatusCode: 201, Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"short_url":%q}`, reply)))}, nil
	})
	url, err := cfg.create(t.Context(), mock, "abc")
	require.NoError(t, err)
	require.Equal(t, reply, url)
	for _, reply = range []string{"http://links.invalid/a", "https://links.invalid.evil.invalid/a", "https://site.invalid/team/abc", "javascript:alert(1)", "https://account@links.invalid/a"} {
		url, err = cfg.create(t.Context(), mock, "abc")
		require.Error(t, err)
		require.Empty(t, url)
	}
}

func TestRechargeWorkerContract(t *testing.T) {
	const token = "7c7f6ce6-aaaa-4bab-9e1c-f0032c330722"
	const expected = "https://go.example.invalid/fH9s5qqqS6ueHPADLDMHIg"
	cfg := rechargeLinkConfig{"https://web.example.invalid", "https://go.example.invalid/v1/links", "", "go.example.invalid"}
	require.False(t, cfg.configured())
	cfg.key = strings.Repeat("x", 32)
	require.True(t, cfg.configured())
	require.True(t, cfg.validInvitation(expected, token))
	require.False(t, cfg.validInvitation(expected+"?aff=stale", token))
	require.False(t, cfg.validInvitation(expected, "ec25d5be-6ca5-45e4-b3f8-7fe1bdaa80ac"))
	require.False(t, cfg.validInvitation("https://go.example.invalid/other", token))
	if os.Getenv("RECHARGE_TEST_WORKER") != "1" {
		return
	}
	// Concurrent release checks use their own ephemeral loopback port.
	port := "43879"
	if raw := os.Getenv("RECHARGE_TEST_WORKER_PORT"); raw != "" {
		value, err := strconv.ParseUint(raw, 10, 16)
		require.NoError(t, err)
		require.Positive(t, value)
		port = strconv.FormatUint(value, 10)
	}
	// Exercise the actual Node adapter on the loopback test port. The
	// production transport is unchanged and requires HTTPS.
	loopback := testLinkTransport(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		clone.Host = cfg.host
		clone.URL.Scheme = "http"
		clone.URL.Host = "127.0.0.1:" + port
		transport := &http.Transport{DisableKeepAlives: true}
		return transport.RoundTrip(clone)
	})
	issued, err := cfg.create(t.Context(), loopback, token)
	require.NoError(t, err)
	require.Equal(t, expected, issued)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, issued, nil)
	require.NoError(t, err)
	response, err := loopback.RoundTrip(req)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusFound, response.StatusCode)
	require.Equal(t, cfg.origin+"/team/"+token, response.Header.Get("Location"))
}

type campaignUsers struct {
	UserRepository
	fail bool
}

func (u *campaignUsers) AdjustBalance(ctx context.Context, uid int64, delta float64) (BalanceChange, error) {
	_, err := dbent.TxFromContext(ctx).Client().ExecContext(ctx, "UPDATE users SET balance=balance+$1 WHERE id=$2", delta, uid)
	if u.fail {
		return BalanceChange{}, errors.New("forced error after update")
	}
	return BalanceChange{}, err
}

func (u *campaignUsers) UpdateBalance(ctx context.Context, uid int64, delta float64) error {
	_, err := u.AdjustBalance(ctx, uid, delta)
	return err
}

// Opt in with an isolated local Unix socket. No remote DSNs, real users or payment providers.
func TestRechargePostgres(t *testing.T) {
	dir := os.Getenv("RECHARGE_TEST_SOCKET")
	if dir == "" {
		t.Skip("set RECHARGE_TEST_SOCKET to a disposable local PostgreSQL socket directory")
	}
	require.True(t, filepath.IsAbs(dir) && !strings.ContainsAny(dir, " '\\"))
	ctx := t.Context()
	t.Setenv("RECHARGE_PUBLIC_ORIGIN", "https://site.invalid")
	t.Setenv("RECHARGE_SHORTLINK_HOST", "links.invalid")
	t.Setenv("RECHARGE_SHORTLINK_API", "")
	t.Setenv("RECHARGE_SHORTLINK_KEY", "")
	schema := fmt.Sprintf("rc_%d", time.Now().UnixNano())
	c, err := dbent.Open("postgres", "user=rc_test dbname=rc_test sslmode=disable host="+dir+" search_path="+schema)
	require.NoError(t, err)
	defer func() { _ = c.Close() }()
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := c.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	exec("CREATE SCHEMA " + schema)
	defer exec("DROP SCHEMA " + schema + " CASCADE")
	exec(`CREATE TABLE users(id bigint PRIMARY KEY,balance decimal(20,2) DEFAULT 0,status text DEFAULT 'active',deleted_at timestamptz);
    INSERT INTO users(id) VALUES(1),(2),(3),(4),(5);
    CREATE TABLE payment_provider_instances(id bigint PRIMARY KEY,provider_key varchar(30))`)
	for _, file := range []string{"092_payment_orders.sql", "093_payment_audit_logs.sql", "102_add_out_trade_no_to_payment_orders.sql", "112_add_payment_order_provider_key_snapshot.sql", "117_add_payment_order_provider_snapshot.sql", "241_add_payment_order_bonus_amount.sql"} {
		ddl, err := migrations.FS.ReadFile(file)
		require.NoError(t, err)
		exec(string(ddl))
	}
	exec("ALTER SEQUENCE payment_orders_id_seq RESTART WITH 1000")
	sql, err := migrations.FS.ReadFile("254_recharge_campaigns.sql")
	require.NoError(t, err)
	exec(string(sql))
	exec(string(sql))
	mgmt, err := migrations.FS.ReadFile("255_recharge_team_management.sql")
	require.NoError(t, err)
	exec(string(mgmt))
	exec(string(mgmt))
	rewardsDDL, err := migrations.FS.ReadFile("257_recharge_rewards_and_edits.sql")
	require.NoError(t, err)
	exec(string(rewardsDDL))
	exec(string(rewardsDDL))
	repo := &campaignUsers{}
	s := &PaymentService{entClient: c, userRepo: repo, configService: NewPaymentConfigService(c, &paymentConfigSettingRepoStub{values: map[string]string{SettingBalanceRechargeMult: "0.2"}}, nil)}
	r := exampleRecharge()
	add := func(r RechargeCampaign) int64 {
		id, err := s.CreateCampaign(ctx, r)
		require.NoError(t, err)
		require.NoError(t, s.EnableCampaign(ctx, id, true))
		return id
	}
	initial, err := s.RechargeOverview(ctx, 1)
	require.NoError(t, err)
	require.Nil(t, initial.NextChangeAt)
	require.False(t, initial.ServerNow.IsZero())
	future := r
	future.Title = "unpublished offer"
	future.Start = time.Now().Add(2 * time.Hour).Truncate(time.Second)
	upcoming := add(future)
	beforeStart, err := s.RechargeOverview(ctx, 1)
	require.NoError(t, err)
	require.Empty(t, beforeStart.Offers)
	require.NotNil(t, beforeStart.NextChangeAt)
	require.True(t, beforeStart.NextChangeAt.Equal(future.Start))

	id := add(r)
	overlap, err := s.RechargeOverview(ctx, 1)
	require.NoError(t, err)
	require.Len(t, overlap.Offers, 1)
	require.Equal(t, id, overlap.Offers[0].ID)
	require.NotNil(t, overlap.NextChangeAt)
	require.True(t, overlap.NextChangeAt.Equal(future.Start))
	require.NoError(t, s.EnableCampaign(ctx, upcoming, false))
	current, err := s.RechargeOverview(ctx, 1)
	require.NoError(t, err)
	require.NotNil(t, current.NextChangeAt)
	require.WithinDuration(t, r.End, *current.NextChangeAt, time.Millisecond)
	inviteFor := func(code string, uid int64) string {
		t.Helper()
		link, err := s.mintRechargeInvite(ctx, uid, code, false, testLinkTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"short_url":"https://links.invalid/%s"}`, r.Header.Get("Idempotency-Key"))))}, nil
		}))
		require.NoError(t, err)
		return strings.TrimPrefix(link, "https://links.invalid/")
	}
	order := func(n, user int64, p *RechargeSelection) error {
		tx, err := c.Tx(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		_, err = tx.Client().ExecContext(ctx, "INSERT INTO payment_orders(id,user_id,amount,pay_amount,expires_at) VALUES($1,$2,18,90,now()+interval '1 hour')", n, user)
		if err != nil {
			return err
		}
		err = bindRecharge(ctx, tx.Client(), &dbent.PaymentOrder{ID: n, UserID: user, OrderType: "balance", ExpiresAt: time.Now().Add(time.Hour)},
			CreateOrderRequest{Team: p, campaignCurrency: "CNY"}, .2, 100)
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	pay := func(id int64) { exec("UPDATE payment_orders SET status='COMPLETED',paid_at=now() WHERE id=$1", id) }
	sweep := func() { t.Helper(); require.NoError(t, s.reconcileCampaigns(ctx)) }
	scalar := func(query string) int {
		var n int
		require.NoError(t, campaignRow(ctx, c, query, nil, &n))
		return n
	}
	pick := RechargeSelection{Campaign: id, Action: "open", Price: r.quote(.2)}
	require.Error(t, order(99, 1, &pick), "no groups without a short-link provider")
	t.Setenv("RECHARGE_SHORTLINK_API", "https://api.invalid/shorten")
	spoof := pick
	spoof.Price.Extra++
	require.Error(t, order(99, 1, &spoof))
	stale := pick
	stale.Action = "match"
	require.Error(t, stale.validate(CreateOrderRequest{OrderType: "balance", Amount: 90}))
	require.Error(t, order(99, 1, &stale))
	stale.Action = "join"
	require.Error(t, order(99, 1, &stale), "joining requires a code")
	require.NoError(t, order(98, 1, &pick))
	require.Error(t, s.prepareTeamInvite(ctx, 98, testLinkTransport(func(*http.Request) (*http.Response, error) { return nil, errors.New("test outage") })))
	require.Equal(t, 1, scalar("SELECT count(*) FROM payment_orders WHERE id=98 AND status='FAILED'"))
	require.Equal(t, 1, scalar("SELECT count(*) FROM recharge_entries WHERE order_id=98 AND state='released'"))
	require.NoError(t, order(1, 1, &pick))
	var minted string
	require.NoError(t, s.prepareTeamInvite(ctx, 1, testLinkTransport(func(r *http.Request) (*http.Response, error) {
		minted = r.Header.Get("Idempotency-Key")
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"short_url":"https://links.invalid/team1"}`))}, nil
	})))
	require.NotEmpty(t, minted)
	_, err = s.PublicRechargeTeam(ctx, minted)
	require.Error(t, err)
	_, err = s.ShareRechargeTeam(ctx, 1, minted)
	require.Error(t, err)

	require.Error(t, order(2, 1, &pick))
	require.Zero(t, scalar("SELECT count(*) FROM recharge_teams WHERE state='open'"))
	pay(1)
	sweep()
	view, err := s.RechargeOverview(ctx, 1)
	require.NoError(t, err)
	require.Len(t, view.Mine, 1)
	code := view.Mine[0].Code
	team, err := s.PublicRechargeTeam(ctx, minted)
	require.NoError(t, err)
	require.Equal(t, 1, team.Paid)
	require.True(t, team.Available)
	raw, _ := json.Marshal(team)
	for _, f := range []string{"user_id", "order_id", "email", "balance", "short_url"} {
		require.NotContains(t, string(raw), f)
	}
	require.NotEqual(t, minted, code)
	link, err := s.ShareRechargeTeam(ctx, 1, code)
	require.NoError(t, err)
	require.Equal(t, "https://links.invalid/team1", link)
	_, err = s.ShareRechargeTeam(ctx, 2, code)
	require.Error(t, err)
	pick.Action = "join"
	pick.Code = minted
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, n := range []int64{2, 3} {
		wg.Add(1)
		go func() { defer wg.Done(); results <- order(n, n, &pick) }()
	}
	wg.Wait()
	a, b := <-results, <-results
	require.True(t, (a == nil) != (b == nil), "%v %v", a, b)
	require.Equal(t, 2, scalar("SELECT count(*) FROM recharge_entries WHERE state<>'released'"))
	pay(2)
	pay(3)
	repo.fail = true
	sweep()
	require.Equal(t, 2, scalar("SELECT count(*) FROM recharge_rewards WHERE credited_at IS NULL"))
	require.Zero(t, scalar("SELECT sum(balance)::int FROM users"))
	repo.fail = false
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); results <- s.reconcileCampaigns(ctx) }()
	}
	wg.Wait()
	require.NoError(t, <-results)
	require.NoError(t, <-results)
	sweep()
	require.Equal(t, 4, scalar("SELECT sum(balance)::int FROM users"))
	require.Equal(t, 1, scalar("SELECT count(*) FROM recharge_teams WHERE state='won'"))
	pick.Action = "open"
	pick.Code = ""
	require.NoError(t, order(4, 4, &pick))
	pay(4)
	sweep()
	exec("UPDATE recharge_teams SET expires_at=now()-interval '1 minute' WHERE state='open'")
	sweep()
	require.Equal(t, 1, scalar("SELECT count(*) FROM recharge_teams WHERE state='expired' AND code IN (SELECT team_code FROM recharge_entries WHERE state='counted')"))
	require.Equal(t, 2, scalar("SELECT count(*) FROM recharge_rewards"))
	draw := RechargeCampaign{Title: "Spring", Kind: "draw", Currency: "CNY", Face: 5000, Limit: 2, Start: r.Start, End: r.End, Prizes: []RechargePrize{{100, 1}, {0, 1}}}
	drawID := add(draw)
	view, err = s.RechargeOverview(ctx, 5)
	require.NoError(t, err)
	require.Equal(t, drawID, view.Offers[0].ID)
	require.Equal(t, draw.Prizes, view.Offers[0].Remaining)
	require.NoError(t, order(5, 5, nil))
	require.NoError(t, order(6, 5, nil))
	pay(5)
	pay(6)
	sweep()
	sweep()
	require.Equal(t, 2, scalar("SELECT count(*) FROM recharge_rewards WHERE slot>0"))
	require.Equal(t, 5, scalar("SELECT sum(balance)::int FROM users"))
	view, err = s.RechargeOverview(ctx, 5)
	require.NoError(t, err)
	require.Len(t, view.Rewards, 2)
	require.Equal(t, []RechargePrize{{100, 0}, {0, 0}}, view.Offers[0].Remaining)
	require.NoError(t, order(7, 1, nil))
	pay(7)
	sweep()
	require.Equal(t, 2, scalar("SELECT count(*) FROM recharge_rewards WHERE slot>0"))
	admin, err := s.AdminCampaigns(ctx)
	require.NoError(t, err)
	require.Len(t, admin, 3, "the admin view includes the paused future campaign")
	require.Contains(t, string(admin[2]), future.Title)
	fixed := exampleRecharge()
	fixed.Kind = "fixed"
	fixed.Off = 0
	fixed.Gift = 300
	fixed.End = time.Now().Add(10 * time.Minute)
	group := add(fixed)
	p := &RechargeSelection{Campaign: group, Action: "open", Price: fixed.quote(.2), Total: 10000}
	req := CreateOrderRequest{Team: p, UserID: 2, Amount: 100, PaymentType: payment.TypeAlipay, OrderType: payment.OrderTypeBalance, campaignCurrency: "CNY"}
	require.NoError(t, p.validate(req))
	cfg := &PaymentConfig{BalanceRechargeMultiplier: .2, OrderTimeoutMin: 30, MaxPendingOrders: 10}
	sel := &payment.InstanceSelection{ProviderKey: payment.TypeAlipay, InstanceID: "1"}
	placed, err := s.createOrderInTx(ctx, req, &User{ID: 2, Email: "guest@example.invalid"}, nil, cfg, 20, 100, 0, 100, 0, sel)
	require.NoError(t, err)
	require.False(t, placed.ExpiresAt.After(fixed.End))
	require.Equal(t, 20.0, placed.Amount)
	pay(placed.ID)
	sweep()
	view, err = s.RechargeOverview(ctx, 2)
	require.NoError(t, err)
	p.Action = "join"
	p.Code = inviteFor(view.Mine[0].Code, 2)
	req.UserID = 5
	joined, err := s.createOrderInTx(ctx, req, &User{ID: 5, Email: "guest2@example.invalid"}, nil, cfg, 20, 100, 0, 100, 0, sel)
	require.NoError(t, err)
	pay(joined.ID)
	sweep()
	require.Equal(t, 11, scalar("SELECT sum(balance)::int FROM users"))
	require.Equal(t, 2, scalar("SELECT count(*) FROM recharge_rewards WHERE cents=300 AND slot=0"))
	require.Equal(t, 2, scalar("SELECT count(*) FROM recharge_rewards WHERE slot>0"))
	require.NoError(t, s.EnableCampaign(ctx, group, false))
	require.Error(t, order(9, 4, p))

	// Invite-only teams do not appear in the lobby or match queue. A cancelled
	// reservation frees the last seat, and an expired payment cannot claim it.
	private := add(fixed)
	start := RechargeSelection{Campaign: private, Action: "open", Price: fixed.quote(.2)}
	require.NoError(t, order(10, 1, &start))
	pay(10)
	sweep()
	view, err = s.RechargeOverview(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, private, view.Mine[0].ID)
	invitation := inviteFor(view.Mine[0].Code, 1)
	guest, err := s.RechargeOverview(ctx, 3)
	require.NoError(t, err)
	guestJSON, err := json.Marshal(guest)
	require.NoError(t, err)
	require.NotContains(t, string(guestJSON), invitation)
	require.NotContains(t, string(guestJSON), "\"lobby\"")
	join := RechargeSelection{Campaign: private, Action: "join", Price: fixed.quote(.2), Code: invitation}
	require.NoError(t, order(11, 3, &join))
	exec("UPDATE payment_orders SET status='CANCELLED' WHERE id=11")
	require.NoError(t, order(12, 3, &join))
	exec("UPDATE recharge_entries SET hold_until=now()-interval '1 minute' WHERE order_id=12")
	pay(12)
	sweep()
	require.Equal(t, 2, scalar("SELECT count(*) FROM recharge_entries WHERE state='released' AND order_id IN (11,12)"))
	require.NoError(t, order(13, 4, &join))
	pay(13)
	require.NoError(t, s.EnableCampaign(ctx, private, false))
	sweep()
	require.Equal(t, 2, scalar("SELECT count(*) FROM recharge_rewards WHERE slot=0 AND order_id IN (10,13) AND credited_at IS NOT NULL"))
	require.Equal(t, 17, scalar("SELECT sum(balance)::int FROM users"))

	// A replacement draw cannot overlap an enabled one. User limits apply
	// across orders even when the pool still contains prizes.
	draw.Prizes = []RechargePrize{{100, 5}}
	replacement, err := s.CreateCampaign(ctx, draw)
	require.NoError(t, err)
	require.Error(t, s.EnableCampaign(ctx, replacement, true))
	require.NoError(t, s.EnableCampaign(ctx, drawID, false))
	require.NoError(t, s.EnableCampaign(ctx, replacement, true))
	require.NoError(t, order(14, 3, nil))
	require.NoError(t, order(15, 3, nil))
	pay(14)
	pay(15)
	sweep()
	require.Equal(t, 2, scalar("SELECT count(*) FROM recharge_rewards WHERE slot>0 AND order_id IN (14,15)"))
	require.Equal(t, 19, scalar("SELECT sum(balance)::int FROM users"))

	// One sprint finishes at the cutoff with a delayed worker. A payment one
	// second later in another group earns only the original group incentive.
	for i, expected := range []int{400, 200} {
		sprint := exampleRecharge()
		sprint.SprintMinutes = 15
		if i == 0 {
			sprint.End = time.Now().Add(5 * time.Minute)
		}
		sid := add(sprint)
		host := int64(20 + i*2)
		sel := RechargeSelection{Campaign: sid, Action: "open", Price: sprint.quote(.2)}
		require.NoError(t, order(host, 1, &sel))
		pay(host)
		sweep()
		view, err = s.RechargeOverview(ctx, 1)
		require.NoError(t, err)
		team := view.Mine[0]
		require.Equal(t, sid, team.ID)
		require.NotNil(t, team.SprintUntil)
		require.False(t, team.SprintUntil.After(team.Expires))
		if i == 0 {
			require.WithinDuration(t, sprint.End, *team.SprintUntil, time.Millisecond)
		} else {
			require.WithinDuration(t, team.ServerNow.Add(15*time.Minute), *team.SprintUntil, 5*time.Second)
		}
		sel.Action = "join"
		sel.Code = inviteFor(team.Code, 1)
		require.NoError(t, order(host+1, 2, &sel))
		exec("UPDATE recharge_teams SET sprint_until=now()-interval '5 seconds' WHERE code=$1", team.Code)
		exec(`UPDATE payment_orders SET status='COMPLETED',paid_at=(
			SELECT sprint_until FROM recharge_teams WHERE code=$1
		)+CASE WHEN id=$2 THEN interval '-1 minute' ELSE $3::int*interval '1 second' END
		WHERE id=$2 OR id=$4`, team.Code, host, i, host+1)
		sweep()
		sweep()
		published, err := s.PublicRechargeTeam(ctx, sel.Code)
		require.NoError(t, err)
		require.Equal(t, "won", published.State)
		require.Equal(t, i == 0, published.SprintWon)
		require.Equal(t, 2, scalar(fmt.Sprintf("SELECT count(*) FROM recharge_rewards WHERE order_id IN (%d,%d) AND slot=0 AND cents=%d AND credited_at IS NOT NULL", host, host+1, expected)))
	}
	require.Equal(t, 31, scalar("SELECT sum(balance)::int FROM users"))

	// Two three-person groups in the same campaign must stay isolated even
	// though the terms, start time and price all match.
	three := exampleRecharge()
	three.Size = 3
	three.SprintMinutes = 15
	threeID := add(three)
	open := RechargeSelection{Campaign: threeID, Action: "open", Price: three.quote(.2)}
	for _, u := range []int64{1, 2} {
		require.NoError(t, order(30+u, u, &open))
		pay(30 + u)
	}
	sweep()
	aView, err := s.RechargeOverview(ctx, 1)
	require.NoError(t, err)
	bView, err := s.RechargeOverview(ctx, 2)
	require.NoError(t, err)
	aCode, bCode := inviteFor(aView.Mine[0].Code, 1), inviteFor(bView.Mine[0].Code, 2)
	require.NotEqual(t, aCode, bCode)
	encoded, err := json.Marshal(aView)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), bCode)
	joinA := RechargeSelection{Campaign: threeID, Action: "join", Price: open.Price, Code: aCode}
	require.NoError(t, order(33, 3, &joinA))
	pay(33)
	sweep()
	require.Zero(t, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id>=31 AND order_id<=33"))
	require.NoError(t, order(34, 4, &joinA))
	pay(34)
	sweep()
	full, err := s.PublicRechargeTeam(ctx, aCode)
	require.NoError(t, err)
	require.True(t, full.SprintWon)
	require.Equal(t, 3, full.Paid)
	other, err := s.PublicRechargeTeam(ctx, bCode)
	require.NoError(t, err)
	require.Equal(t, "open", other.State)
	require.Equal(t, 1, other.Paid)
	require.True(t, other.Available)
	require.Zero(t, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id=32"))
	require.Equal(t, 3, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id IN (31,33,34) AND cents=400"))

	// Test a purchase that earns both an ordinary draw and an invitation-only group.
	exec("ALTER TABLE users ADD COLUMN inviter_id bigint; INSERT INTO users(id) VALUES(6),(7),(8),(9),(10)")
	special := three
	special.Title = "全员翻牌"
	special.Relay, special.Shared, special.Leader, special.Report, special.PermanentAff = true, true, true, true, true
	special.CardRate = 100
	cardID, err := s.CreateCampaign(ctx, special)
	require.NoError(t, err)
	require.Error(t, s.EnableCampaign(ctx, cardID, true), "AFF needs the global switch")
	affRepo := &testCampaignAffiliates{client: c}
	s.affiliateService = NewAffiliateService(affRepo, &SettingService{settingRepo: &paymentConfigSettingRepoStub{values: map[string]string{
		SettingKeyAffiliateEnabled: "true", SettingKeyAffiliateRebateDurationDays: "1", SettingKeyAffiliateRebateRate: "10",
	}}}, nil, nil)
	require.NoError(t, s.EnableCampaign(ctx, cardID, true))
	conflict, err := s.CreateCampaign(ctx, special)
	require.NoError(t, err)
	require.Error(t, s.EnableCampaign(ctx, conflict, true))
	specialPick := RechargeSelection{Campaign: cardID, Price: special.quote(.2), Action: "open"}
	require.Error(t, order(40, 6, &specialPick))
	require.NoError(t, order(40, 6, nil))
	sweep()
	view, err = s.RechargeOverview(ctx, 6)
	require.NoError(t, err)
	require.Empty(t, view.Cards)
	pay(40)
	sweep()
	view, err = s.RechargeOverview(ctx, 6)
	require.NoError(t, err)
	require.Len(t, view.Cards, 1)
	require.Equal(t, int64(40), view.Cards[0].Order)
	require.Len(t, view.Rewards, 2)
	initialCount := scalar("SELECT count(*) FROM payment_orders")
	transport := testLinkTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"short_url":"https://links.invalid/%s"}`, r.Header.Get("Idempotency-Key"))))}, nil
	})
	_, err = s.openRechargeCard(ctx, 7, 40, transport)
	require.Error(t, err)
	teamID, err := s.openRechargeCard(ctx, 6, 40, transport)
	require.NoError(t, err)
	sameID, err := s.openRechargeCard(ctx, 6, 40, transport)
	require.NoError(t, err)
	require.Equal(t, teamID, sameID)
	require.Equal(t, initialCount, scalar("SELECT count(*) FROM payment_orders"))
	_, err = s.PublicRechargeTeam(ctx, teamID)
	require.Error(t, err)
	hostLink := inviteFor(teamID, 6)
	specialPick.Action = "join"
	specialPick.Code = teamID
	require.Error(t, order(41, 7, &specialPick))
	specialPick.Code = hostLink
	require.NoError(t, order(41, 7, &specialPick))
	waitView, err := s.RechargeOverview(ctx, 7)
	require.NoError(t, err)
	require.False(t, waitView.Mine[0].Confirmed)
	_, err = s.mintRechargeInvite(ctx, 7, teamID, false, transport)
	require.Error(t, err)
	pay(41)
	sweep()
	friendLink := inviteFor(teamID, 7)
	require.NotEqual(t, hostLink, friendLink)
	partial, err := s.PublicRechargeTeam(ctx, friendLink)
	require.NoError(t, err)
	require.False(t, partial.IsHost)
	require.True(t, partial.Rules.PermanentAff)
	require.NotZero(t, partial.RelayRoll)
	require.Zero(t, partial.BonusRate)
	require.Zero(t, partial.SharedRoll)
	signup := &AuthService{affiliateService: s.affiliateService}
	refer := func(uid int64, token string, rollback bool) error {
		tx, e := c.Tx(ctx)
		if e != nil {
			return e
		}
		defer func() { _ = tx.Rollback() }()
		if e = signup.bindTeamSignup(dbent.NewTxContext(ctx, tx), uid, token); e != nil || rollback {
			return e
		}
		return tx.Commit()
	}
	require.Error(t, refer(7, friendLink, false))
	require.Error(t, refer(8, teamID, false))
	require.NoError(t, refer(8, friendLink, true))
	require.Zero(t, scalar("SELECT count(*) FROM users WHERE inviter_id IS NOT NULL"))
	require.Zero(t, scalar("SELECT count(*) FROM recharge_permanent_invites"))
	require.NoError(t, refer(8, friendLink, false))
	require.Error(t, refer(8, hostLink, false))
	require.Equal(t, 7, scalar("SELECT inviter_id FROM recharge_permanent_invites WHERE invitee_id=8"))
	exec("UPDATE users SET inviter_id=7 WHERE id=9")
	rebate, err := s.affiliateService.AccrueInviteRebate(ctx, 8, 100)
	require.NoError(t, err)
	require.Equal(t, float64(10), rebate)
	ordinary, err := s.affiliateService.AccrueInviteRebate(ctx, 9, 100)
	require.NoError(t, err)
	require.Zero(t, ordinary)
	specialPick.Code = friendLink
	require.NoError(t, order(42, 8, &specialPick))
	pay(42)
	sweep()
	sweep()
	report, err := s.PublicRechargeTeam(ctx, hostLink)
	require.NoError(t, err)
	require.Equal(t, partial.DisplayID, report.DisplayID)
	require.Equal(t, partial.RelayRoll, report.RelayRoll)
	require.NotZero(t, report.SharedRoll)
	require.NotZero(t, report.LeaderRoll)
	require.Equal(t, max(20, max(report.RelayRoll, report.SharedRoll)), report.BonusRate)
	require.Equal(t, int64(60*report.BonusRate+20*(report.LeaderRoll-10)), report.ReportTotal)
	require.Equal(t, 1, scalar("SELECT count(*) FROM recharge_rewards WHERE slot=-1 AND order_id=40 AND credited_at IS NOT NULL"))
	require.Equal(t, 3, scalar("SELECT count(*) FROM recharge_rewards WHERE slot=0 AND order_id BETWEEN 40 AND 42 AND credited_at IS NOT NULL"))
	require.NotEmpty(t, inviteFor(teamID, 8), "a member can share a finished report")
	view, err = s.RechargeOverview(ctx, 6)
	require.NoError(t, err)
	require.Empty(t, view.Cards)
	require.True(t, view.Mine[0].IsHost)
	require.True(t, view.Mine[0].Confirmed)
	require.Len(t, view.Rewards, 4)
	require.Contains(t, string(view.Rewards[3]), draw.Title)
	admin, err = s.AdminCampaigns(ctx)
	require.NoError(t, err)
	for _, item := range admin {
		var stat struct {
			ID           int64
			Cards, Draws int
		}
		require.NoError(t, json.Unmarshal(item, &stat))
		if stat.ID == cardID {
			require.Equal(t, 1, stat.Cards)
			require.Zero(t, stat.Draws)
		}
		if stat.ID == replacement {
			require.Equal(t, 4, stat.Draws)
		}
	}
	require.NoError(t, order(43, 6, nil))
	pay(43)
	sweep()
	require.Equal(t, 1, scalar("SELECT count(*) FROM recharge_cards WHERE order_id=43 AND state='void'"))
	require.Equal(t, 2, scalar("SELECT count(*) FROM recharge_rewards WHERE slot>0 AND order_id IN (40,43)"))

	// Concurrent creates must reserve pending slots and daily capacity
	// before contacting a provider. Use accounts without any paid activity.
	exec("INSERT INTO users(id) VALUES(11),(12),(13),(14),(15),(16)")
	for _, uid := range []int64{11, 12} {
		localConfig := *cfg
		if uid == 11 {
			localConfig.MaxPendingOrders = 1
		} else {
			localConfig.DailyLimit = 100
		}
		start := make(chan struct{})
		type response struct {
			o *dbent.PaymentOrder
			e error
		}
		orders := make(chan response, 8)
		for range 8 {
			go func() {
				<-start
				normal := CreateOrderRequest{UserID: uid, Amount: 100, PaymentType: payment.TypeAlipay, OrderType: payment.OrderTypeBalance, campaignCurrency: "CNY"}
				created, createErr := s.createOrderInTx(ctx, normal, &User{ID: uid, Email: "load@example.invalid"}, nil, &localConfig, 20, 100, 0, 100, 0, sel)
				orders <- response{created, createErr}
			}()
		}
		close(start)
		var single *dbent.PaymentOrder
		for range 8 {
			outcome := <-orders
			if outcome.e != nil {
				if uid == 11 {
					require.ErrorContains(t, outcome.e, "too_many_pending")
				} else {
					require.ErrorContains(t, outcome.e, "daily_limit_exceeded")
				}
				continue
			}
			require.Nil(t, single)
			single = outcome.o
		}
		require.NotNil(t, single)
		if uid == 11 {
			pay(single.ID)
		}
		s.failUnpaidOrder(ctx, single.ID)
		recorded, e := c.PaymentOrder.Get(ctx, single.ID)
		require.NoError(t, e)
		if uid == 11 {
			require.Equal(t, OrderStatusCompleted, recorded.Status)
		} else {
			require.Equal(t, OrderStatusFailed, recorded.Status)
			// Provider creation failed without payment. A later paid order
			// awaiting a fulfillment retry must still count against the limit.
			tx, txErr := c.Tx(ctx)
			require.NoError(t, txErr)
			require.NoError(t, s.checkDailyLimit(ctx, tx, uid, 100, 100))
			_, txErr = tx.Client().ExecContext(ctx, "UPDATE payment_orders SET paid_at=now() WHERE id=$1", single.ID)
			require.NoError(t, txErr)
			require.ErrorContains(t, s.checkDailyLimit(ctx, tx, uid, 100, 100), "daily_limit_exceeded")
			require.NoError(t, tx.Rollback())
		}
	}
	// A repeated open and a burst of worker wakeups must neither create
	// more hosts nor consume another draw. Keep IDs separate from ordinary orders.
	require.NoError(t, s.EnableCampaign(ctx, cardID, false))
	concurrent := special
	concurrent.Capacity = 1
	concurrent.PermanentAff = false
	concurrentID := add(concurrent)
	for n := int64(13); n <= 16; n++ {
		require.NoError(t, order(100+n, n, nil))
		pay(100 + n)
	}
	runTogether := func(op func() error) []error {
		start := make(chan struct{})
		errs := make([]error, 8)
		var g sync.WaitGroup
		for i := range errs {
			g.Add(1)
			go func() { defer g.Done(); <-start; errs[i] = op() }()
		}
		close(start)
		g.Wait()
		return errs
	}
	for _, e := range runTogether(func() error { return s.reconcileCampaigns(ctx) }) {
		require.NoError(t, e)
	}
	require.Equal(t, 1, scalar("SELECT count(*) FROM recharge_cards WHERE order_id BETWEEN 113 AND 116 AND state='ready'"))
	win := int64(scalar("SELECT order_id FROM recharge_cards WHERE order_id BETWEEN 113 AND 116 AND state='ready'"))
	cardHost := win - 100
	successes := 0
	for _, e := range runTogether(func() error { _, e := s.openRechargeCard(ctx, cardHost, win, transport); return e }) {
		if e == nil {
			successes++
		} else {
			require.ErrorContains(t, e, "团卡处理中")
		}
	}
	require.Positive(t, successes)
	require.Equal(t, 1, scalar(fmt.Sprintf("SELECT count(*) FROM recharge_teams WHERE campaign_id=%d", concurrentID)))
	require.Equal(t, 1, scalar("SELECT count(*) FROM recharge_cards WHERE order_id BETWEEN 113 AND 116 AND state='used'"))

	// A draw can close before the payment deadline of a concurrent card offer.
	// Activating a valid card must not count that expired draw as a paid entry.
	require.NoError(t, s.EnableCampaign(ctx, concurrentID, false))
	exec("INSERT INTO users(id) VALUES(17)")
	lateCard := add(concurrent)
	require.NoError(t, order(117, 17, nil))
	exec("UPDATE recharge_entries SET hold_until=now()-interval '1 second' WHERE order_id=117")
	pay(117)
	sweep()
	require.Equal(t, 1, scalar("SELECT count(*) FROM recharge_entries WHERE order_id=117 AND state='released' AND draws>0"))
	_, err = s.openRechargeCard(ctx, 17, 117, transport)
	require.NoError(t, err)
	require.Equal(t, 1, scalar(fmt.Sprintf("SELECT count(*) FROM recharge_entries WHERE order_id=117 AND campaign_id=%d AND state='counted' AND draws=0 AND draw_campaign_id IS NULL", lateCard)))
	require.Zero(t, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id=117 AND slot>0"))
	// A final full refund is different from a request or a failed attempt.
	// Exercise only local payment state transitions, without a gateway.
	exec("INSERT INTO users(id) SELECT generate_series(18,35)")
	require.NoError(t, s.EnableCampaign(ctx, replacement, false))
	require.NoError(t, s.EnableCampaign(ctx, lateCard, false))
	confirmedRefund := func(n int64) {
		t.Helper()
		o, e := c.PaymentOrder.Get(ctx, n)
		require.NoError(t, e)
		_, e = s.finishRefund(ctx, &RefundPlan{OrderID: n, Order: o, RefundAmount: o.Amount}, &payment.RefundResponse{Status: payment.ProviderStatusSuccess})
		require.NoError(t, e)
	}
	// Hold this order until the worker reaches it. A stale snapshot must not
	// allow a credit or a win after the refund commits.
	raceRefund := func(n int64, run func() error) {
		t.Helper()
		tx, e := c.Tx(ctx)
		require.NoError(t, e)
		defer func() { _ = tx.Rollback() }()
		var pid int
		require.NoError(t, campaignRow(ctx, tx.Client(), `UPDATE payment_orders SET status='REFUNDED',refund_amount=amount,refund_at=now() WHERE id=$1 RETURNING pg_backend_pid()`, []any{n}, &pid))
		done := make(chan error, 1)
		go func() { done <- run() }()
		require.Eventually(t, func() bool {
			var waiting bool
			return campaignRow(ctx, c, `SELECT EXISTS(SELECT FROM pg_stat_activity WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid)))`, []any{pid}, &waiting) == nil && waiting
		}, 5*time.Second, 20*time.Millisecond)
		require.NoError(t, tx.Commit())
		require.NoError(t, <-done)
	}
	draw.Limit = 1
	draw.Prizes = []RechargePrize{{Cents: 100, Count: 20}}
	drawAgain := add(draw)
	require.NoError(t, order(118, 18, nil))
	pay(118)
	_, err = s.settleRecharge(ctx, drawAgain)
	require.NoError(t, err)
	raceRefund(118, func() error { return s.creditRecharge(ctx, rechargeCredit{Order: 118, Slot: 1}) })
	sweep()
	require.Zero(t, scalar("SELECT balance::int FROM users WHERE id=18"))
	require.Equal(t, 1, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id=118 AND credited_at IS NULL"))
	// The prize already consumed stock. It is not a pending payout.
	admin, err = s.AdminCampaigns(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, admin)
	var tally struct {
		ID                       int64
		Draws, Pending, Credited int
	}
	require.NoError(t, json.Unmarshal(admin[0], &tally))
	require.Equal(t, drawAgain, tally.ID)
	require.Zero(t, tally.Pending)
	require.Zero(t, tally.Credited)
	require.Equal(t, 1, tally.Draws)
	require.NoError(t, order(119, 19, nil))
	pay(119)
	sweep()
	confirmedRefund(119)
	sweep()
	require.Equal(t, 1, scalar("SELECT balance::int FROM users WHERE id=19"), "posted awards are immutable")

	// A proven decline and a successfully restored hold may resume. The same
	// terminal status with an unknown result or a rollback failure may not.
	for _, tc := range []struct {
		uid            int64
		status         string
		rollbackFailed bool
		credited       int
	}{
		{20, payment.ProviderStatusFailed, false, 1},
		{21, "unknown", false, 0},
		{22, payment.ProviderStatusFailed, true, 0},
	} {
		n := tc.uid + 100
		require.NoError(t, order(n, tc.uid, nil))
		pay(n)
		exec("UPDATE payment_orders SET status='REFUND_PENDING',refund_amount=amount WHERE id=$1", n)
		sweep()
		o, e := c.PaymentOrder.Get(ctx, n)
		require.NoError(t, e)
		plan := &RefundPlan{OrderID: n, Order: o, RefundAmount: o.Amount, deductionHeld: true, DeductionType: payment.DeductionTypeBalance, BalanceToDeduct: o.Amount}
		repo.fail = tc.rollbackFailed
		_, e = s.finalizeRefundFailed(ctx, plan, validateRefundProviderResponse(&payment.RefundResponse{Status: tc.status}))
		repo.fail = false
		require.NoError(t, e)
		sweep()
		sweep()
		require.Equal(t, tc.credited, scalar(fmt.Sprintf("SELECT count(*) FROM recharge_rewards WHERE order_id=%d AND credited_at IS NOT NULL", n)))
	}
	// A subsequent failed retry can restore COMPLETED even when a previous
	// result was unknown (121) or its deduction was never returned (122).
	exec("UPDATE payment_orders SET status='COMPLETED' WHERE id IN (121,122)")
	sweep()
	sweep()
	require.Zero(t, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id IN (121,122)"))
	// An unknown gateway reply and an unavailable audit log must not
	// revive a prize between the balance rollback and the next sweep.
	require.NoError(t, order(160, 30, nil))
	pay(160)
	_, err = s.settleRecharge(ctx, drawAgain)
	require.NoError(t, err)
	uncertainOrder, err := c.PaymentOrder.Get(ctx, 160)
	require.NoError(t, err)
	exec("UPDATE payment_orders SET status='REFUNDING' WHERE id=160")
	exec(`CREATE FUNCTION reject_unknown_result() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'audit unavailable'; END $$;
		CREATE TRIGGER reject_unknown BEFORE INSERT ON payment_audit_logs
		FOR EACH ROW WHEN (NEW.action='REFUND_RESULT_UNKNOWN') EXECUTE FUNCTION reject_unknown_result()`)
	_, err = s.finishRefund(ctx, &RefundPlan{OrderID: 160, Order: uncertainOrder}, nil)
	require.Error(t, err)
	exec("DROP TRIGGER reject_unknown ON payment_audit_logs")
	sweep()
	sweep()
	require.Equal(t, 1, scalar("SELECT count(*) FROM payment_orders WHERE id=160 AND status='COMPLETED' AND failed_at IS NOT NULL"))
	require.Equal(t, 1, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id=160 AND credited_at IS NULL"))
	require.Zero(t, scalar("SELECT balance::int FROM users WHERE id=30"))
	require.NoError(t, s.EnableCampaign(ctx, drawAgain, false))
	newCard := add(concurrent)
	for _, n := range []int64{123, 124, 125} {
		require.NoError(t, order(n, n-100, nil))
		pay(n)
		if n == 124 {
			sweep()
		}
		if n != 125 {
			confirmedRefund(n)
		}
		sweep()
	}
	require.Equal(t, 2, scalar("SELECT count(*) FROM recharge_cards WHERE order_id IN (123,124) AND state='void'"))
	require.Equal(t, 1, scalar("SELECT count(*) FROM recharge_cards WHERE order_id=125 AND state='ready'"))
	require.NoError(t, s.EnableCampaign(ctx, newCard, false))

	// A guest already paid when the host refunded. Their invitation can
	// refill the seat without paying a departed host or rerolling a prize.
	g := exampleRecharge()
	g.Leader = true
	g.Report = true
	groupID := add(g)
	pick = RechargeSelection{Campaign: groupID, Action: "open", Price: g.quote(.2)}
	require.NoError(t, order(126, 26, &pick))
	pay(126)
	confirmedRefund(126)
	sweep()
	require.Equal(t, 1, scalar("SELECT count(*) FROM recharge_entries WHERE order_id=126 AND state='released'"))
	require.NoError(t, order(127, 27, &pick))
	pay(127)
	sweep()
	var teamCode string
	require.NoError(t, campaignRow(ctx, c, "SELECT team_code FROM recharge_entries WHERE order_id=127", nil, &teamCode))
	hostToken := inviteFor(teamCode, 27)
	pick.Action = "join"
	pick.Code = hostToken
	require.NoError(t, order(128, 28, &pick))
	pay(128)
	raceRefund(127, func() error { _, e := s.settleRecharge(ctx, groupID); return e })
	sweep()
	_, err = s.PublicRechargeTeam(ctx, hostToken)
	require.Error(t, err)
	require.Zero(t, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id IN (127,128)"))
	pick.Code = inviteFor(teamCode, 28)
	active, err := s.PublicRechargeTeam(ctx, pick.Code)
	require.NoError(t, err)
	require.True(t, active.Available)
	require.Equal(t, 1, active.Paid)
	require.NoError(t, order(129, 29, &pick))
	pay(129)
	for _, e := range runTogether(func() error { return s.reconcileCampaigns(ctx) }) {
		require.NoError(t, e)
	}
	require.Zero(t, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id=127"))
	require.Equal(t, 2, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id IN (128,129) AND cents=200 AND credited_at IS NOT NULL"))

	for _, afterPayout := range []bool{false, true} {
		if afterPayout {
			confirmedRefund(129)
			sweep()
		}
		reported, e := s.PublicRechargeTeam(ctx, pick.Code)
		require.NoError(t, e)
		require.Equal(t, 2, reported.Paid)
		require.Equal(t, int64(400), reported.ReportTotal)
		require.Zero(t, reported.LeaderRoll)
	}

	// A member pending at the final payment holds a seat, not a settled
	// vote. Original payment times govern the award even after expiry.
	exec("INSERT INTO users(id) SELECT generate_series(36,52)")
	waitGroup := exampleRecharge()
	waitGroup.Limit = 2
	waitGroup.Report = true
	waitGroup.SprintMinutes = 15
	waitGroup.Start = time.Now().Add(-48 * time.Hour)
	waitingID := add(waitGroup)
	opening := RechargeSelection{Campaign: waitingID, Action: "open", Price: waitGroup.quote(.2)}
	require.NoError(t, order(130, 36, &opening))
	pay(130)
	sweep()
	codeFor := func(id int64) string {
		t.Helper()
		var code string
		require.NoError(t, campaignRow(ctx, c, "SELECT team_code FROM recharge_entries WHERE order_id=$1", []any{id}, &code))
		return code
	}
	guardedCode := codeFor(130)
	reserving := opening
	reserving.Action = "join"
	reserving.Code = inviteFor(guardedCode, 36)
	require.NoError(t, order(131, 37, &reserving))
	exec("UPDATE payment_orders SET status='REFUND_PENDING',refund_amount=amount WHERE id=130")
	pay(131)
	sweep()
	sweep()
	require.Zero(t, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id IN (130,131)"))
	guestToken := inviteFor(guardedCode, 37)
	beforeDecision, e := s.PublicRechargeTeam(ctx, guestToken)
	require.NoError(t, e)
	require.Equal(t, "open", beforeDecision.State)
	require.Equal(t, 1, beforeDecision.Paid)
	require.Equal(t, 1, beforeDecision.Reserved)
	require.False(t, beforeDecision.Available)
	reserving.Code = guestToken
	require.Error(t, order(132, 38, &reserving), "cannot take a provisional seat")
	require.Error(t, order(132, 37, &opening), "one active team per user")
	exec("UPDATE payment_orders SET paid_at=paid_at-interval '25 hours' WHERE id IN (130,131)")
	exec("UPDATE recharge_teams SET expires_at=expires_at-interval '25 hours',sprint_until=sprint_until-interval '25 hours' WHERE code=$1", guardedCode)
	sweep()
	sweep()
	expiredView, e := s.RechargeOverview(ctx, 37)
	require.NoError(t, e)
	require.Len(t, expiredView.Mine, 1)
	require.Equal(t, "expired", expiredView.Mine[0].State)
	require.Error(t, order(132, 38, &reserving), "a late payment cannot take the seat")
	require.NoError(t, order(132, 37, &opening), "after expiry a member may use a second participation")
	pay(132)
	sweep()
	require.Error(t, order(133, 38, &opening), "a possible late award must still obey total capacity")
	pendingOrder, e := c.PaymentOrder.Get(ctx, 130)
	require.NoError(t, e)
	_, e = s.finalizeRefundFailed(ctx, &RefundPlan{OrderID: 130, Order: pendingOrder, RefundAmount: pendingOrder.Amount, deductionHeld: true, DeductionType: payment.DeductionTypeBalance, BalanceToDeduct: pendingOrder.Amount}, errRefundExplicitlyDeclined)
	require.NoError(t, e)
	for _, e := range runTogether(func() error { return s.reconcileCampaigns(ctx) }) {
		require.NoError(t, e)
	}
	sweep()
	settledView, e := s.PublicRechargeTeam(ctx, guestToken)
	require.NoError(t, e)
	require.Equal(t, "won", settledView.State)
	require.Equal(t, 2, settledView.Paid)
	require.Zero(t, settledView.Reserved)
	require.True(t, settledView.SprintWon)
	require.Equal(t, int64(800), settledView.ReportTotal)
	require.Equal(t, 2, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id IN (130,131) AND credited_at IS NOT NULL AND cents=400"))
	require.Equal(t, 4, scalar("SELECT balance::int FROM users WHERE id=37"))
	exec("UPDATE recharge_teams SET expires_at=now()-interval '1 second' WHERE code=$1", codeFor(132))
	sweep()
	require.Error(t, order(133, 37, &opening), "an expired paid group consumes its participation")
	require.NoError(t, order(133, 38, &opening), "a different member can use the free slot")
	admin, e = s.AdminCampaigns(ctx)
	require.NoError(t, e)
	require.NotEmpty(t, admin)
	var teamTally struct {
		ID                           int64
		Paid, Won, Credited, Pending int
	}
	require.NoError(t, json.Unmarshal(admin[0], &teamTally))
	require.Equal(t, waitingID, teamTally.ID)
	require.Equal(t, 3, teamTally.Paid)
	require.Equal(t, 1, teamTally.Won)
	require.Equal(t, 800, teamTally.Credited)
	require.Zero(t, teamTally.Pending)

	// A used card stays consumed. A departing host can be replaced by
	// another paid member, but cannot reuse the card or take any bonus.
	viaCard := exampleRecharge()
	viaCard.CardRate = 100
	viaCard.Capacity = 1
	viaCard.Report = true
	cardCampaign := add(viaCard)
	require.NoError(t, order(134, 39, nil))
	pay(134)
	sweep()
	usedCode, e := s.openRechargeCard(ctx, 39, 134, transport)
	require.NoError(t, e)
	cardJoin := RechargeSelection{Campaign: cardCampaign, Action: "join", Code: inviteFor(usedCode, 39), Price: viaCard.quote(.2)}
	require.NoError(t, order(135, 40, &cardJoin))
	exec("UPDATE payment_orders SET status='REFUND_PENDING',refund_amount=amount WHERE id=134")
	pay(135)
	sweep()
	sweep()
	require.Zero(t, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id IN (134,135)"))
	cardJoin.Code = inviteFor(usedCode, 40)
	require.Error(t, order(136, 41, &cardJoin))
	confirmedRefund(134)
	sweep()
	require.NoError(t, order(136, 41, &cardJoin))
	pay(136)
	for _, e := range runTogether(func() error { return s.reconcileCampaigns(ctx) }) {
		require.NoError(t, e)
	}
	again, e := s.openRechargeCard(ctx, 39, 134, transport)
	require.NoError(t, e)
	require.Equal(t, usedCode, again)
	require.Equal(t, 1, scalar("SELECT count(*) FROM recharge_cards WHERE order_id=134 AND state='used'"))
	require.Zero(t, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id=134"))
	require.Equal(t, 2, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id IN (135,136) AND credited_at IS NOT NULL"))
	wonViaCard, e := s.PublicRechargeTeam(ctx, cardJoin.Code)
	require.NoError(t, e)
	require.Equal(t, 2, wonViaCard.Paid)
	require.Equal(t, int64(400), wonViaCard.ReportTotal)

	// Delayed fulfillment of a timely purchase still starts its own clock.
	// Do not let that owner start a second active group while it is queued.
	lag := exampleRecharge()
	lag.Limit = 2
	lag.Start = time.Now().Add(-24 * time.Hour)
	lagID := add(lag)
	delayed := RechargeSelection{Campaign: lagID, Action: "open", Price: lag.quote(.2)}
	require.NoError(t, order(137, 42, &delayed))
	pay(137)
	exec("UPDATE payment_orders SET paid_at=paid_at-interval '2 hours',expires_at=expires_at-interval '2 hours' WHERE id=137")
	exec("UPDATE recharge_entries SET hold_until=hold_until-interval '2 hours' WHERE order_id=137")
	exec("UPDATE recharge_teams SET expires_at=expires_at-interval '2 hours' WHERE code=$1", codeFor(137))
	require.Error(t, order(138, 42, &delayed), "an on-time purchase awaiting its first sweep must retain its opening")
	sweep()
	owner, e := s.RechargeOverview(ctx, 42)
	require.NoError(t, e)
	require.Len(t, owner.Mine, 1)
	require.Equal(t, "open", owner.Mine[0].State)
	require.True(t, owner.Mine[0].Expires.After(owner.ServerNow))

	t.Run("account reward inbox and campaign revisions", func(t *testing.T) {
		// No real orders, users or providers. This test owns its PostgreSQL schema.
		exec("UPDATE recharge_campaigns SET enabled=false")
		exec("ALTER TABLE users ADD COLUMN IF NOT EXISTS email text; INSERT INTO users(id,email) VALUES (501,'a@example.invalid'),(502,'b@example.invalid')")
		offer := RechargeCampaign{Title: "Historical campaign", Kind: "draw", Currency: "CNY", Face: 100, Limit: 100, Start: time.Now().Add(-time.Hour), End: time.Now().Add(3 * time.Hour), Prizes: []RechargePrize{{Cents: 50, Count: 99}, {Cents: 0, Count: 1}}}
		cid := add(offer)
		edit := func(v int64, r RechargeCampaign) error {
			return s.EditCampaign(ctx, cid, 1, RechargeCampaignEdit{Revision: &v, Rules: r})
		}
		require.NoError(t, order(601, 501, nil))
		pay(601)
		notice, err := s.ClaimRechargeNotice(ctx, 501, 601)
		require.NoError(t, err)
		require.Equal(t, "waiting", notice.State)
		bigger := offer
		bigger.Prizes = []RechargePrize{{Cents: 50, Count: 101}, {Cents: 0, Count: 1}}
		require.ErrorContains(t, edit(1, bigger), "待结算")
		offer.Face = 500
		require.NoError(t, edit(1, offer), "future checkouts may use a new threshold")
		require.Equal(t, 100, scalar("SELECT draws FROM recharge_entries WHERE order_id=601"))
		require.ErrorContains(t, edit(1, offer), "刷新")
		sweep()
		sweep()
		require.Equal(t, 100, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id=601"))
		require.Equal(t, 4950, scalar("SELECT (100*balance)::int FROM users WHERE id=501"))
		foreign, err := s.ClaimRechargeNotice(ctx, 502, 601)
		require.NoError(t, err)
		require.Equal(t, "none", foreign.State)
		var notices [8]RechargeNotice
		var errs [8]error
		var callers sync.WaitGroup
		for i := range notices {
			callers.Add(1)
			go func() { defer callers.Done(); notices[i], errs[i] = s.ClaimRechargeNotice(ctx, 501, 601) }()
		}
		callers.Wait()
		ready := 0
		for i, n := range notices {
			require.NoError(t, errs[i])
			if n.State == "ready" {
				ready++
				require.Equal(t, 100, n.Tickets)
				require.Len(t, n.Items, 100)
				require.Contains(t, string(n.Items[0]), `"order_id": 601`)
				require.NotContains(t, string(n.Items[0]), "email")
			} else {
				require.Equal(t, "none", n.State)
			}
		}
		require.Equal(t, 1, ready)
		require.Equal(t, 0, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id=601 AND revealed_at IS NOT NULL"))
		one := []RechargeTicket{{Order: 601, Slot: 1}}
		require.NoError(t, s.RevealRechargeTickets(ctx, 502, one))
		require.Error(t, s.RevealRechargeTickets(ctx, 501, []RechargeTicket{{Order: 601, Slot: 0}}))
		require.Error(t, s.RevealRechargeTickets(ctx, 501, make([]RechargeTicket, 101)))
		require.Equal(t, 0, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id=601 AND revealed_at IS NOT NULL"))
		for range 2 {
			require.NoError(t, s.RevealRechargeTickets(ctx, 501, one))
		}
		require.Equal(t, 1, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id=601 AND revealed_at IS NOT NULL"))
		current, err := s.RechargeOverview(ctx, 501)
		require.NoError(t, err)
		require.Len(t, current.Rewards, 100)
		require.Contains(t, string(current.Rewards[0]), `"revealed": true`)
		require.Contains(t, string(current.Rewards[1]), `"revealed": false`)
		page, err := s.RechargeRewardHistory(ctx, 501, "")
		require.NoError(t, err)
		require.Len(t, page.Items, 50)
		require.Equal(t, "601:50", page.Next)
		require.NotContains(t, string(page.Items[0]), "email")
		require.NotContains(t, string(page.Items[0]), "user_id")
		require.NotContains(t, string(page.Items[0]), "recharge_code")
		_, err = s.RechargeRewardHistory(ctx, 502, page.Next)
		require.Error(t, err)
		_, err = s.RechargeRewardHistory(ctx, 501, "601:x")
		require.Error(t, err)
		page, err = s.RechargeRewardHistory(ctx, 501, page.Next)
		require.NoError(t, err)
		require.Len(t, page.Items, 50)
		require.Empty(t, page.Next)
		require.Contains(t, string(page.Items[0]), `"slot": 51`)
		for _, q := range []string{"a@example.invalid", "#501", "601"} {
			report, err := s.AdminRechargeRewards(ctx, cid, "", q)
			require.NoError(t, err)
			require.Len(t, report.Items, 30)
			require.Contains(t, string(report.Items[0]), "a@example.invalid")
			require.Equal(t, "601:30", report.Next)
		}
		report, err := s.AdminRechargeRewards(ctx, cid, "", "#502")
		require.NoError(t, err)
		require.Empty(t, report.Items)
		bad := offer
		bad.Prizes = []RechargePrize{{Cents: 50, Count: 98}, {Cents: 0, Count: 1}}
		require.Error(t, edit(2, bad))
		bad.Prizes = bad.Prizes[:1]
		bad.Prizes[0].Count = 99
		require.Error(t, edit(2, bad), "zero outcomes also retain their consumed count")
		bad = offer
		bad.Limit = 90
		require.Error(t, edit(2, bad))
		// Preserve names on legacy records as well as newly created tickets.
		exec("UPDATE recharge_rewards SET award_title=NULL WHERE order_id=601 AND slot=1")
		bigger.Title = "Renamed campaign"
		bigger.Face = 500
		bigger.End = offer.End.Add(24 * time.Hour)
		require.NoError(t, edit(2, bigger))
		require.Equal(t, 2, scalar(fmt.Sprintf("SELECT count(*) FROM recharge_team_events WHERE campaign_id=%d AND action='edit_campaign' AND actor_id=1", cid)))
		current, err = s.RechargeOverview(ctx, 501)
		require.NoError(t, err)
		require.Equal(t, []RechargePrize{{Cents: 50, Count: 2}, {Cents: 0, Count: 0}}, current.Offers[0].Remaining)
		require.Contains(t, string(current.Rewards[0]), offer.Title)
		require.Contains(t, string(current.Rewards[1]), offer.Title)
		require.Equal(t, bigger.Title, current.Offers[0].Rules.Title)
		require.NoError(t, order(602, 502, nil))
		require.Equal(t, 20, scalar("SELECT draws FROM recharge_entries WHERE order_id=602"))
		pay(602)
		sweep()
		afterRename, err := s.RechargeRewardHistory(ctx, 502, "")
		require.NoError(t, err)
		require.Len(t, afterRename.Items, 2)
		require.Contains(t, string(afterRename.Items[0]), bigger.Title)
		require.NoError(t, s.RevealRechargeTickets(ctx, 502, []RechargeTicket{{Order: 602, Slot: 1}, {Order: 602, Slot: 2}}))
		notice, err = s.ClaimRechargeNotice(ctx, 502, 602)
		require.NoError(t, err)
		require.Equal(t, "none", notice.State)
		require.Equal(t, 100, scalar("SELECT (100*balance)::int FROM users WHERE id=502"))
		require.Equal(t, 4950, scalar("SELECT (100*balance)::int FROM users WHERE id=501"))
		require.Equal(t, 102, scalar("SELECT count(*) FROM recharge_rewards WHERE order_id IN (601,602)"))
	})

}

type testCampaignAffiliates struct {
	AffiliateRepository
	client *dbent.Client
}

func (a *testCampaignAffiliates) BindInviter(ctx context.Context, uid, inviter int64) (bool, error) {
	res, err := dbent.TxFromContext(ctx).Client().ExecContext(ctx, "UPDATE users SET inviter_id=$1 WHERE id=$2 AND inviter_id IS NULL", inviter, uid)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (a *testCampaignAffiliates) EnsureUserAffiliate(ctx context.Context, uid int64) (*AffiliateSummary, error) {
	summary := &AffiliateSummary{UserID: uid, CreatedAt: time.Now().Add(-48 * time.Hour)}
	err := campaignRow(ctx, a.client, "SELECT inviter_id FROM users WHERE id=$1", []any{uid}, &summary.InviterID)
	return summary, err
}

func (a *testCampaignAffiliates) IsPermanentTeamInvite(ctx context.Context, uid, inviter int64) (bool, error) {
	var result bool
	err := campaignRow(ctx, a.client, "SELECT EXISTS(SELECT FROM recharge_permanent_invites WHERE invitee_id=$1 AND inviter_id=$2)", []any{uid, inviter}, &result)
	return result, err
}

func (a *testCampaignAffiliates) AccrueQuota(_ context.Context, _, _ int64, amount float64, _ int, _ *int64, _ float64) (float64, error) {
	return amount, nil
}

func TestRechargeIndependentRolls(t *testing.T) {
	counts := map[int]int{}
	for i := 0; i < 100; i++ {
		counts[rewardRate(i)]++
	}
	require.Equal(t, map[int]int{10: 70, 12: 20, 15: 9, 30: 1}, counts)
	r := exampleRecharge()
	r.Relay = true
	require.Error(t, r.validate())
	r.Size = 3
	require.NoError(t, r.validate())
	r.CardRate = 101
	require.Error(t, r.validate())
}
