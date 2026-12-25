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
	// Exercise the actual Node adapter on the loopback test port. The
	// production transport is unchanged and requires HTTPS.
	loopback := testLinkTransport(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		clone.Host = cfg.host
		clone.URL.Scheme = "http"
		clone.URL.Host = "127.0.0.1:43879"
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
	for _, file := range []string{"092_payment_orders.sql", "102_add_out_trade_no_to_payment_orders.sql", "112_add_payment_order_provider_key_snapshot.sql", "117_add_payment_order_provider_snapshot.sql", "241_add_payment_order_bonus_amount.sql"} {
		ddl, err := migrations.FS.ReadFile(file)
		require.NoError(t, err)
		exec(string(ddl))
	}
	exec("ALTER SEQUENCE payment_orders_id_seq RESTART WITH 1000")
	sql, err := migrations.FS.ReadFile("254_recharge_campaigns.sql")
	require.NoError(t, err)
	exec(string(sql))
	exec(string(sql))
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
