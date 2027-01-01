package service

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/google/uuid"
)

type RechargeCard struct {
	RechargeOffer
	Order int64 `json:"order_id"`
}

// Sample at order binding, but expose nothing until the normal balance has
// actually settled. Each eligible campaign gets its configured slice out of
// 100 and an order can win at most one card, even alongside ordinary draws.
func reserveCard(ctx context.Context, c *dbent.Client, o *dbent.PaymentOrder, currency string, principal int64, multiplier float64) error {
	if !rechargeLinks().configured() {
		return nil
	}
	offers, err := campaignJSON[RechargeOffer](ctx, c, `SELECT jsonb_build_object('id',id,'rules',rules)
		FROM recharge_campaigns WHERE enabled AND (rules->>'card_rate')::int>0
		AND rules->>'currency'=$1 AND (rules->>'face')::bigint<=$2
		AND (rules->>'start')::timestamptz<=now() AND (rules->>'end')::timestamptz>now() ORDER BY id FOR SHARE`, currency, principal)
	if err != nil || len(offers) == 0 {
		return err
	}
	n, err := rand.Int(rand.Reader, big.NewInt(100))
	if err != nil {
		return err
	}
	index := int(n.Int64())
	for _, offer := range offers {
		r := offer.Rules
		index -= r.CardRate
		if index >= 0 {
			continue
		}
		price := r.quote(multiplier)
		if price.Pay <= 0 || price.Extra <= 0 || price.Credit <= 0 {
			return nil
		}
		raw, err := json.Marshal(price)
		if err != nil {
			return err
		}
		_, err = c.ExecContext(ctx, `INSERT INTO recharge_cards(order_id,campaign_id,user_id,price,hold_until,state,token)
			VALUES($1,$2,$3,$4,LEAST($5::timestamptz,$6::timestamptz),'pending',$7)`, o.ID, offer.ID, o.UserID, string(raw), o.ExpiresAt, r.End, uuid.NewString())
		return err
	}
	return nil
}

func (s *PaymentService) settleCards(ctx context.Context) error {
	ids, err := campaignJSON[int64](ctx, s.entClient, `SELECT to_jsonb(k.order_id) FROM recharge_cards k JOIN `+rechargeOrders+` o ON o.id=k.order_id
		WHERE (k.state IN ('pending','ready') AND o.refunded) OR (k.state='pending' AND (o.eligible OR o.paid_at>k.hold_until OR
		(o.paid_at IS NULL AND (o.status IN ('EXPIRED','FAILED','CANCELLED') OR k.hold_until<=now()))))
		ORDER BY o.paid_at,k.order_id LIMIT 200`)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err = s.settleCard(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *PaymentService) settleCard(ctx context.Context, order int64) error {
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	c := tx.Client()
	var campaign, owner int64
	var paid bool
	err = campaignRow(ctx, c, `SELECT k.campaign_id,k.user_id,coalesce(o.eligible AND o.paid_at<=k.hold_until,false)
		FROM recharge_cards k JOIN `+rechargeOrders+` o ON o.id=k.order_id AND o.user_id=k.user_id
		WHERE k.order_id=$1 AND ((k.state='pending' AND (o.eligible OR o.paid_at>k.hold_until OR
             (o.paid_at IS NULL AND (o.status IN ('EXPIRED','FAILED','CANCELLED') OR k.hold_until<=now())))) OR
             (k.state IN ('pending','ready') AND o.refunded)) FOR UPDATE OF k FOR SHARE OF o`, []any{order}, &campaign, &owner, &paid)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !paid {
		if _, err = c.ExecContext(ctx, "UPDATE recharge_cards SET state='void',claim_until=NULL WHERE order_id=$1", order); err != nil {
			return err
		}
		return tx.Commit()
	}
	r, _, err := lockedCampaign(ctx, c, campaign)
	if err != nil {
		return err
	}
	state := "void"
	if time.Now().Before(r.End) {
		if err = releaseReservations(ctx, c, campaign); err != nil {
			return err
		}
		var total, mine int
		if err = campaignRow(ctx, c, `SELECT count(*),count(*) FILTER(WHERE user_id=$2 AND state='ready')+
            (SELECT count(*) FROM `+rechargeSeats+` entries WHERE user_id=$2 AND campaign_id=$1 AND state<>'released') FROM recharge_cards
			WHERE campaign_id=$1 AND state IN ('ready','used')`, []any{campaign, owner}, &total, &mine); err != nil {
			return err
		}
		if total < r.Capacity && mine < r.Limit {
			state = "ready"
		}
	}
	if _, err = c.ExecContext(ctx, "UPDATE recharge_cards SET state=$1 WHERE order_id=$2", state, order); err != nil {
		return err
	}
	return tx.Commit()
}

// Activating a card reuses the already credited balance order. It never
// creates another payment order or calls a payment provider.
func (s *PaymentService) OpenRechargeCard(ctx context.Context, uid, order int64) (string, error) {
	return s.openRechargeCard(ctx, uid, order, http.DefaultTransport)
}

func (s *PaymentService) openRechargeCard(ctx context.Context, uid, order int64, transport http.RoundTripper) (string, error) {
	var campaign int64
	var token, code string
	err := campaignRow(ctx, s.entClient, `SELECT k.campaign_id,k.token,coalesce(k.team_code,'') FROM recharge_cards k
        JOIN `+rechargeOrders+` o ON o.id=k.order_id AND o.user_id=k.user_id
        WHERE k.order_id=$1 AND k.user_id=$2 AND (k.state='used' OR (k.state='ready' AND o.eligible))`, []any{order, uid}, &campaign, &token, &code)
	if errors.Is(err, sql.ErrNoRows) {
		return "", campaignConflict("团卡不存在或已失效")
	}
	if err != nil || code != "" {
		return code, err
	}
	res, err := s.entClient.ExecContext(ctx, `UPDATE recharge_cards k SET claim_until=now()+interval '15 seconds' FROM recharge_campaigns c
		WHERE k.order_id=$1 AND k.user_id=$2 AND k.state='ready' AND (claim_until IS NULL OR claim_until<now())
		AND c.id=k.campaign_id AND c.enabled AND (c.rules->>'end')::timestamptz>now()`, order, uid)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return "", campaignConflict("团卡处理中或活动已结束，请刷新")
	}
	link, err := rechargeLinks().create(ctx, transport, token)
	if err != nil {
		return "", err
	}
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	c := tx.Client()
	r, enabled, err := lockedCampaign(ctx, c, campaign)
	if err != nil {
		return "", err
	}
	if !enabled || r.CardRate <= 0 || !time.Now().Before(r.End) {
		return "", campaignConflict("活动已暂停或已结束")
	}
	if err = releaseReservations(ctx, c, campaign); err != nil {
		return "", err
	}
	var count int
	var active bool
	err = campaignRow(ctx, c, `SELECT count(*),coalesce(bool_or(`+rechargeActiveSeat+`),false)
		FROM `+rechargeSeats+` e JOIN recharge_teams t ON t.code=e.team_code
		WHERE e.campaign_id=$1 AND e.user_id=$2 AND e.state<>'released'`, []any{campaign, uid}, &count, &active)
	if err != nil {
		return "", err
	}
	if active || count >= r.Limit {
		return "", campaignConflict("已有进行中的团或已达到参与上限")
	}
	code = uuid.NewString()
	res, err = c.ExecContext(ctx, `INSERT INTO recharge_teams(code,campaign_id,host_user_id,price,state,expires_at)
		SELECT $1,k.campaign_id,k.user_id,k.price,'opening',$4 FROM recharge_cards k JOIN `+rechargeOrders+` o ON o.id=k.order_id
		WHERE k.order_id=$2 AND k.user_id=$3 AND k.state='ready' AND o.user_id=$3 AND o.eligible AND o.paid_at<=k.hold_until FOR UPDATE OF k FOR SHARE OF o`, code, order, uid, r.End)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return "", campaignConflict("团卡已使用或订单未完成")
	}
	// Preserve the original lottery campaign for history, per-user limits and
	// reporting. Never replace a pending draw or an existing team.
	res, err = c.ExecContext(ctx, `INSERT INTO recharge_entries(order_id,campaign_id,user_id,team_code,state,hold_until)
		VALUES($1,$2,$3,$4,'counted',$5)
		ON CONFLICT(order_id) DO UPDATE SET team_code=$4,
			draw_campaign_id=CASE WHEN recharge_entries.state='counted' THEN recharge_entries.campaign_id END,
			draws=CASE WHEN recharge_entries.state='counted' THEN recharge_entries.draws ELSE 0 END,
			campaign_id=$2,state='counted',hold_until=$5
		WHERE recharge_entries.user_id=$3 AND recharge_entries.team_code IS NULL AND recharge_entries.state<>'reserved'`, order, campaign, uid, code, r.End)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return "", campaignConflict("订单仍在结算或已有拼团，请刷新")
	}
	if _, err = c.ExecContext(ctx, `INSERT INTO recharge_team_links(team_code,user_id,token,short_url) VALUES($1,$2,$3,$4)`, code, uid, token, link); err != nil {
		return "", campaignConflict("未能绑定唯一邀请链接，团卡已保留")
	}
	if _, err = c.ExecContext(ctx, "UPDATE recharge_cards SET state='used',team_code=$1 WHERE order_id=$2", code, order); err != nil {
		return "", err
	}
	if err = advanceTeam(ctx, c, code, r); err != nil {
		return "", err
	}
	return code, tx.Commit()
}
