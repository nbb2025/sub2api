package service

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"time"

	"entgo.io/ent/dialect"
	dbent "github.com/Wei-Shaw/sub2api/ent"
)

// A transaction locks one campaign, finalizes one eligible purchase and persists
// the outcomes. The credit phase can retry without consuming the pool again.
func (s *PaymentService) settleRecharge(ctx context.Context, id int64) (bool, error) {
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	c := tx.Client()
	r, _, err := lockedCampaign(ctx, c, id)
	if err != nil {
		return false, err
	}
	if err = releaseReservations(ctx, c, id); err != nil {
		return false, err
	}
	var order, uid int64
	var code string
	var draws int
	err = campaignRow(ctx, c, `SELECT e.order_id,e.user_id,coalesce(e.team_code,''),e.draws
        FROM recharge_entries e JOIN `+rechargeOrders+` o ON o.id=e.order_id AND o.user_id=e.user_id
        WHERE e.campaign_id=$1 AND e.state='reserved' AND (o.eligible OR (e.team_code IS NOT NULL AND o.funded))
        AND o.paid_at<=e.hold_until ORDER BY o.paid_at,e.order_id LIMIT 1 FOR UPDATE OF e FOR SHARE OF o`, []any{id}, &order, &uid, &code, &draws)
	if errors.Is(err, sql.ErrNoRows) {
		// A previously counted member may regain funding without a new
		// payment. Recheck under the same locks used for new arrivals.
		err = campaignRow(ctx, c, `SELECT t.code FROM recharge_teams t JOIN recharge_campaigns c ON c.id=t.campaign_id
            WHERE t.campaign_id=$1 AND t.state='open' AND `+rechargeReadyTeam+`
            ORDER BY t.created_at,t.code LIMIT 1`, []any{id}, &code)
		if errors.Is(err, sql.ErrNoRows) {
			return false, tx.Commit()
		}
		if err != nil {
			return false, err
		}
		if err = advanceTeam(ctx, c, code, r); err != nil {
			return false, err
		}
		return true, tx.Commit()
	}
	if err != nil {
		return false, err
	}
	if code == "" {
		draws, err = drawRecharge(ctx, c, id, order, uid, r, draws)
		if err != nil {
			return false, err
		}
	}
	if _, err = c.ExecContext(ctx, `UPDATE recharge_entries SET state='counted',draws=$2 WHERE order_id=$1`, order, draws); err != nil {
		return false, err
	}
	if code != "" {
		if err = advanceTeam(ctx, c, code, r); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// Multipliers are tenths. One roll has 70/20/9/1 chances in 100.
// The leader's separate roll awards only the part above the 1x floor.
func rechargeRoll(enabled bool) (int, error) {
	if !enabled {
		return 0, nil
	}
	n, err := rand.Int(rand.Reader, big.NewInt(100))
	if err != nil {
		return 0, err
	}
	return rewardRate(int(n.Int64())), nil
}

func rewardRate(n int) int {
	switch {
	case n < 70:
		return 10
	case n < 90:
		return 12
	case n < 99:
		return 15
	default:
		return 30
	}
}

func advanceTeam(ctx context.Context, c *dbent.Client, code string, r RechargeCampaign) error {
	// A team always settles under its campaign lock, including its second
	// participant's roll. Retries reuse all committed draws.
	if _, err := c.ExecContext(ctx, `UPDATE recharge_teams SET state='open', opened_at=now(),
		expires_at=LEAST(now()+$2::int*interval '1 hour',$3::timestamptz),
		sprint_until=CASE WHEN $4::int>0 THEN LEAST(now()+$4::int*interval '1 minute',$3::timestamptz) END
		WHERE code=$1 AND state='opening'`, code, r.Hours, r.End, r.SprintMinutes); err != nil {
		return err
	}
	// Hold the original payments through the roster check and prize insert.
	// Refunds either finish before the count or see the committed settlement.
	if _, err := c.ExecContext(ctx, `SELECT o.id FROM payment_orders o JOIN recharge_entries e ON e.order_id=o.id
		WHERE e.team_code=$1 AND e.state='counted' ORDER BY o.id FOR SHARE OF o`, code); err != nil {
		return err
	}
	var count, relay int
	var sprint, hostPresent bool
	var extra, host int64
	err := campaignRow(ctx, c, `SELECT coalesce(t.relay_roll,0),t.host_user_id,(t.price->>'extra')::bigint,
		m.paid,coalesce(m.last_paid<=t.sprint_until,false),coalesce(m.host_present,false) FROM recharge_teams t
		CROSS JOIN LATERAL (SELECT count(*) AS paid,max(e.paid_at) last_paid,bool_or(e.user_id=t.host_user_id) host_present
        FROM `+rechargeSeats+` e WHERE e.team_code=t.code AND e.state='counted' AND `+rechargeSeatFunded+`) m
		WHERE t.code=$1 AND t.state='open' FOR UPDATE OF t`, []any{code}, &relay, &host, &extra, &count, &sprint, &hostPresent)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if r.Relay && count >= 2 && relay == 0 {
		if relay, err = rechargeRoll(true); err != nil {
			return err
		}
		if _, err = c.ExecContext(ctx, "UPDATE recharge_teams SET relay_roll=$2 WHERE code=$1", code, relay); err != nil {
			return err
		}
	}
	if count != r.Size {
		return nil
	}
	shared, err := rechargeRoll(r.Shared)
	if err != nil {
		return err
	}
	leader, err := rechargeRoll(r.Leader && hostPresent)
	if err != nil {
		return err
	}
	rate := max(10, max(relay, shared))
	if sprint {
		rate = max(rate, 20)
	}
	_, err = c.ExecContext(ctx, `UPDATE recharge_teams SET state='won',won_at=now(),sprint_won=$2,
		shared_roll=nullif($3::int,0),leader_roll=nullif($4::int,0),bonus_rate=$5 WHERE code=$1`, code, sprint, shared, leader, rate)
	if err != nil {
		return err
	}
	_, err = c.ExecContext(ctx, `INSERT INTO recharge_rewards(order_id,slot,cents,award_title)
		SELECT order_id,0,$2,$3 FROM `+rechargeSeats+` e WHERE team_code=$1 AND state='counted'`, code, (extra*int64(rate)+5)/10, r.Title)
	if err != nil {
		return err
	}
	if r.Leader && hostPresent {
		bonus := (extra*int64(leader-10) + 5) / 10
		_, err = c.ExecContext(ctx, `INSERT INTO recharge_rewards(order_id,slot,cents,credited_at,award_title)
			SELECT order_id,-1,$3,CASE WHEN $3::bigint=0 THEN now() END,$4 FROM recharge_entries
			WHERE team_code=$1 AND user_id=$2 AND state='counted'`, code, host, bonus, r.Title)
	}
	return err
}

// Finite inventory, sampled without replacement. Zero-value slots are disclosed as misses.
func drawRecharge(ctx context.Context, c *dbent.Client, id, order, uid int64, r RechargeCampaign, n int) (int, error) {
	var used int
	if err := campaignRow(ctx, c, `SELECT coalesce(sum(draws),0) FROM recharge_entries
        WHERE coalesce(draw_campaign_id,campaign_id)=$1 AND user_id=$2 AND state='counted' AND draws>0`, []any{id, uid}, &used); err != nil {
		return 0, err
	}
	n = min(n, max(0, r.Limit-used))
	if n == 0 {
		return 0, nil
	}
	// The caller holds the campaign row lock. Persist inventory and outcomes
	// in the same transaction so retries cannot consume an extra prize.
	var raw []byte
	if err := campaignRow(ctx, c, "SELECT remaining FROM recharge_campaigns WHERE id=$1", []any{id}, &raw); err != nil {
		return 0, err
	}
	var remaining []RechargePrize
	if err := json.Unmarshal(raw, &remaining); err != nil {
		return 0, err
	}
	total := 0
	for _, p := range remaining {
		total += p.Count
	}
	n = min(n, total)
	for slot := 1; slot <= n; slot++ {
		v, err := rand.Int(rand.Reader, big.NewInt(int64(total)))
		if err != nil {
			return 0, err
		}
		index := int(v.Int64())
		for i, p := range remaining {
			if index >= p.Count {
				index -= p.Count
				continue
			}
			if _, err = c.ExecContext(ctx, `INSERT INTO recharge_rewards(order_id,slot,cents,credited_at,award_title)
                VALUES($1,$2,$3,CASE WHEN $3::bigint=0 THEN now() END,$4)`, order, slot, p.Cents, r.Title); err != nil {
				return 0, err
			}
			remaining[i].Count--
			total--
			break
		}
	}
	if n > 0 {
		raw, err := json.Marshal(remaining)
		if err != nil {
			return 0, err
		}
		if _, err = c.ExecContext(ctx, "UPDATE recharge_campaigns SET remaining=$1 WHERE id=$2", string(raw), id); err != nil {
			return 0, err
		}
	}
	return n, nil
}

type rechargeCredit struct {
	Order int64 `json:"order"`
	Slot  int   `json:"slot"`
}

func (s *PaymentService) creditRecharge(ctx context.Context, key rechargeCredit) error {
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var uid, cents int64
	err = campaignRow(ctx, tx.Client(), `WITH funded AS (
        SELECT id,user_id FROM `+rechargeOrders+` o WHERE id=$1 AND eligible FOR SHARE OF o
    ) UPDATE recharge_rewards r SET credited_at=now() FROM recharge_entries e JOIN funded f ON f.id=e.order_id AND f.user_id=e.user_id
        WHERE r.order_id=$1 AND r.slot=$2 AND r.credited_at IS NULL AND e.order_id=r.order_id
        RETURNING e.user_id,r.cents`, []any{key.Order, key.Slot}, &uid, &cents)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err = s.userRepo.AdjustBalance(dbent.NewTxContext(ctx, tx), uid, float64(cents)/100); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if s.redeemService != nil {
		s.redeemService.invalidateRedeemCaches(context.WithoutCancel(ctx), uid, &RedeemCode{Type: RedeemTypeBalance})
	}
	return nil
}

func (s *PaymentService) reconcileCampaigns(ctx context.Context) error {
	ids, err := campaignJSON[int64](ctx, s.entClient, `SELECT to_jsonb(campaign_id) FROM (
        SELECT e.campaign_id FROM recharge_entries e JOIN `+rechargeOrders+` o ON o.id=e.order_id
        WHERE e.state='reserved' AND (o.eligible OR (e.team_code IS NOT NULL AND o.funded) OR o.refunded OR o.status IN ('CANCELLED','EXPIRED','FAILED') OR e.hold_until<=now())
        UNION SELECT t.campaign_id FROM recharge_teams t JOIN recharge_campaigns c ON c.id=t.campaign_id
            WHERE (t.state='opening' AND t.expires_at<=now()) OR (t.state='open' AND
              ((t.expires_at<=now() AND `+rechargeUnderfilledTeam+`) OR `+rechargeReadyTeam+` OR
               NOT EXISTS (SELECT FROM `+rechargeSeats+` e WHERE e.team_code=t.code AND e.state<>'released')))
        ) pending`)
	if err != nil {
		return err
	}
	for _, id := range ids {
		for range 100 {
			more, err := s.settleRecharge(ctx, id)
			if err != nil {
				slog.Error("recharge campaign settlement", "campaign", id, "error", err)
				break
			}
			if !more {
				break
			}
		}
	}
	if err = s.settleCards(ctx); err != nil {
		slog.Error("recharge card reconciliation", "error", err)
	}
	keys, err := campaignJSON[rechargeCredit](ctx, s.entClient, `SELECT jsonb_build_object('order',order_id,'slot',slot)
        FROM recharge_rewards r JOIN `+rechargeOrders+` o ON o.id=r.order_id
        WHERE credited_at IS NULL AND o.eligible ORDER BY retry_at,order_id,slot LIMIT 200`)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if err = s.creditRecharge(ctx, k); err != nil {
			slog.Error("recharge credit pending", "order", k.Order, "slot", k.Slot, "error", err)
			_, _ = s.entClient.ExecContext(ctx, "UPDATE recharge_rewards SET retry_at=now() WHERE order_id=$1 AND slot=$2 AND credited_at IS NULL", k.Order, k.Slot)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}

// Independent of payment processing. A wakeup reduces latency, the sweep also
// covers missed notifications, retries after a restart, and expired reservations.
func (s *PaymentOrderExpiryService) runCampaigns() {
	defer s.wg.Done()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
		case <-s.paymentSvc.campaignWake:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		if err := s.paymentSvc.reconcileCampaigns(ctx); err != nil {
			slog.Warn("recharge reconciliation", "error", err)
		}
		cancel()
	}
}

func (s *PaymentService) hasCampaignStorage() bool {
	return s != nil && paymentAuditDialect(s.entClient) == dialect.Postgres
}
