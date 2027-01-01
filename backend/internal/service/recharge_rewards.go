package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

type RechargeTicket struct {
	Order int64 `json:"order_id"`
	Slot  int   `json:"slot"`
}

type RechargeNotice struct {
	State   string            `json:"state"`
	Tickets int               `json:"tickets"`
	Items   []json.RawMessage `json:"items,omitempty"`
}

// Claim the post-payment nudge once per order across devices. Use the order
// owner from the authenticated session. Even if the response gets lost,
// the tickets are unread until the user explicitly reveals them.
func (s *PaymentService) ClaimRechargeNotice(ctx context.Context, uid, order int64) (RechargeNotice, error) {
	var notice RechargeNotice
	if uid <= 0 || order <= 0 {
		return notice, infraerrors.BadRequest("INVALID_ORDER", "请核对充值订单")
	}
	var raw []byte
	err := campaignRow(ctx, s.entClient, `WITH target AS MATERIALIZED (
        SELECT e.order_id,e.state,e.team_code,coalesce(c.legacy_title,c.rules->>'title') AS title
        FROM recharge_entries e JOIN recharge_campaigns c ON c.id=coalesce(e.draw_campaign_id,e.campaign_id)
        JOIN payment_orders o
          ON o.id=e.order_id AND o.user_id=e.user_id
        WHERE e.order_id=$1 AND e.user_id=$2 AND e.draws>0 AND o.status='COMPLETED'
          AND o.paid_at IS NOT NULL AND o.paid_at<=e.hold_until AND e.state<>'released'
    ), tickets AS (
        SELECT r.order_id,r.slot,coalesce(nullif(r.award_title,''),t.title) AS title FROM recharge_rewards r JOIN target t USING(order_id)
        WHERE r.slot>0 AND r.notified_at IS NULL AND r.revealed_at IS NULL
          AND r.created_at>=now()-interval '1 day'
        ORDER BY r.slot FOR UPDATE OF r
    ), claimed AS (
        UPDATE recharge_rewards r SET notified_at=now() FROM tickets t
        WHERE r.order_id=t.order_id AND r.slot=t.slot AND r.notified_at IS NULL AND r.revealed_at IS NULL
        RETURNING r.order_id,r.slot,r.cents,r.created_at,r.credited_at,t.title
    ) SELECT CASE WHEN count(*)>0 THEN 'ready'
        WHEN EXISTS(SELECT FROM target WHERE state='reserved' AND team_code IS NULL) THEN 'waiting'
        ELSE 'none' END,count(*),coalesce(jsonb_agg(jsonb_build_object(
          'title',title,'cents',cents,'slot',slot,'order_id',order_id,'credited',credited_at IS NOT NULL,
          'credited_at',credited_at,'time',created_at,'revealed',false) ORDER BY slot),'[]'::jsonb)
        FROM claimed`, []any{order, uid}, &notice.State, &notice.Tickets, &raw)
	if err == nil {
		err = json.Unmarshal(raw, &notice.Items)
	}
	return notice, err
}

// The client may retry a lost acknowledgement, including a migration of
// locally revealed legacy tickets. Unknown and foreign IDs are ignored alike.
func (s *PaymentService) RevealRechargeTickets(ctx context.Context, uid int64, tickets []RechargeTicket) error {
	if uid <= 0 || len(tickets) == 0 || len(tickets) > 100 {
		return infraerrors.BadRequest("INVALID_TICKETS", "请每次选择 1 至 100 张奖券")
	}
	for _, t := range tickets {
		if t.Order <= 0 || t.Slot < 1 || t.Slot > 100 {
			return infraerrors.BadRequest("INVALID_TICKETS", "请核对奖券")
		}
	}
	raw, err := json.Marshal(tickets)
	if err != nil {
		return err
	}
	_, err = s.entClient.ExecContext(ctx, `WITH owned AS (
        SELECT r.order_id,r.slot FROM recharge_rewards r JOIN recharge_entries e USING(order_id)
        JOIN payment_orders o ON o.id=e.order_id AND o.user_id=e.user_id
        WHERE e.user_id=$1 AND r.slot>0 AND r.revealed_at IS NULL AND (r.order_id,r.slot) IN
          (SELECT order_id,slot FROM jsonb_to_recordset($2::jsonb) t(order_id bigint,slot integer))
        ORDER BY r.order_id,r.slot FOR UPDATE OF r
    ) UPDATE recharge_rewards r SET revealed_at=now()
      FROM owned t WHERE r.order_id=t.order_id AND r.slot=t.slot AND r.revealed_at IS NULL`, uid, string(raw))
	return err
}

type RechargeRewardPage struct {
	Items []json.RawMessage `json:"items"`
	Next  string            `json:"next_cursor,omitempty"`
}

func (s *PaymentService) RechargeRewardHistory(ctx context.Context, uid int64, cursor string) (RechargeRewardPage, error) {
	if uid <= 0 {
		return RechargeRewardPage{}, infraerrors.BadRequest("INVALID_USER", "请重新登录")
	}
	return s.rewardPage(ctx, uid, 0, cursor, "", nil, 50)
}

func (s *PaymentService) AdminRechargeRewards(ctx context.Context, campaign int64, cursor, search string) (RechargeRewardPage, error) {
	if campaign <= 0 || len(search) > 256 {
		return RechargeRewardPage{}, infraerrors.BadRequest("INVALID_CAMPAIGN", "请核对活动或搜索条件")
	}
	return s.rewardPage(ctx, 0, campaign, cursor, strings.TrimSpace(search), nil, 30)
}

// Sources, ordering, funding and makeup checks are identical for recent
// activity and older pages. Keyset pagination also works when many slots
// have the same timestamp or a newer payment arrives between requests.
func (s *PaymentService) rewardPage(ctx context.Context, uid, campaign int64, cursor, search string, mine []RechargeTeamView, limit int) (RechargeRewardPage, error) {
	var page RechargeRewardPage
	if (uid > 0) == (campaign > 0) {
		return page, infraerrors.BadRequest("INVALID_SCOPE", "请核对记录范围")
	}
	var before sql.NullTime
	var anchor RechargeTicket
	scope := "e.user_id=$1"
	arg := uid
	if campaign > 0 {
		scope = "c.id=$1"
		arg = campaign
	}
	const source = ` FROM recharge_entries e JOIN recharge_rewards r USING(order_id)
        JOIN recharge_campaigns c ON c.id=CASE WHEN r.slot>0 THEN coalesce(e.draw_campaign_id,e.campaign_id) ELSE e.campaign_id END`
	if cursor != "" {
		a, b, ok := strings.Cut(cursor, ":")
		order, e1 := strconv.ParseInt(a, 10, 64)
		slot, e2 := strconv.Atoi(b)
		bad := infraerrors.BadRequest("INVALID_CURSOR", "请刷新奖励记录")
		if !ok || e1 != nil || e2 != nil || order <= 0 || slot < -1 || slot > 100 {
			return page, bad
		}
		anchor = RechargeTicket{Order: order, Slot: slot}
		err := campaignRow(ctx, s.entClient, "SELECT r.created_at"+source+" WHERE "+scope+" AND r.order_id=$2 AND r.slot=$3", []any{arg, order, slot}, &before)
		if errors.Is(err, sql.ErrNoRows) {
			return page, bad
		}
		if err != nil {
			return page, err
		}
	}
	fields, joins, predicate := "", "", ""
	args := []any{arg, before, anchor.Order, anchor.Slot, limit + 1}
	if campaign > 0 {
		fields = `,'user_id',e.user_id,'email',u.email,'recharge_code',p.recharge_code,'out_trade_no',p.out_trade_no`
		joins = ` JOIN users u ON u.id=e.user_id JOIN payment_orders p ON p.id=e.order_id`
		if search != "" {
			predicate = ` AND ('#'||e.user_id::text=$6 OR e.order_id::text=$6 OR lower(u.email)=lower($6)
               OR p.recharge_code=$6 OR p.out_trade_no=$6)`
			args = append(args, search)
		}
	}
	rows, err := campaignJSON[json.RawMessage](ctx, s.entClient, `SELECT jsonb_build_object(
        'title',coalesce(nullif(r.award_title,''),c.legacy_title,c.rules->>'title'),'cents',r.cents,'slot',r.slot,'order_id',r.order_id,
        'credited',r.credited_at IS NOT NULL,'credited_at',r.credited_at,'time',r.created_at,
        'revealed',r.revealed_at IS NOT NULL`+fields+")"+source+joins+`
        JOIN `+rechargeOrders+` o ON o.id=e.order_id AND o.user_id=e.user_id
        WHERE `+scope+predicate+` AND (r.credited_at IS NOT NULL OR NOT o.refunded)
        AND ($2::timestamptz IS NULL OR (r.created_at,r.order_id,-r.slot)<($2,$3::bigint,-$4::int))
        ORDER BY r.created_at DESC,r.order_id DESC,r.slot LIMIT $5`, args...)
	if err != nil {
		return page, err
	}
	if len(rows) > limit {
		rows = rows[:limit]
		var last RechargeTicket
		if err = json.Unmarshal(rows[limit-1], &last); err != nil {
			return page, err
		}
		page.Next = fmt.Sprintf("%d:%d", last.Order, last.Slot)
	}
	if err = projectTeamCredits(ctx, s.entClient, rows, uid, mine, false); err != nil {
		return page, err
	}
	page.Items = rows
	return page, nil
}
