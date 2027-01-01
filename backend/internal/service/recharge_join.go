package service

import (
	"context"
	"database/sql"
	"errors"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/google/uuid"
)

func (p *RechargeSelection) validTeamTarget() bool {
	switch p.Action {
	case "open":
		return p.Code == ""
	case "join":
		return p.Code != "" && len(p.Code) <= 64
	case "plaza":
		return len(p.Code) == 36 && uuid.Validate(p.Code) == nil
	}
	return false
}
func (p *RechargeSelection) validate(req CreateOrderRequest) error {
	if req.OrderType != payment.OrderTypeBalance || p.Campaign <= 0 || p.Price.Pay <= 0 || p.Price.Credit <= 0 || p.Price.Extra <= 0 ||
		p.Price.Pay > 100000000 || req.Amount != float64(p.Price.Pay)/100 ||
		!p.validTeamTarget() {
		return infraerrors.BadRequest("INVALID_TEAM", "拼团订单参数无效，请重新选择活动")
	}
	return nil
}

// Called inside the payment order transaction, before contacting a provider.
// Normal orders never join a team and team orders never enter the lottery.
func bindRecharge(ctx context.Context, c *dbent.Client, o *dbent.PaymentOrder, req CreateOrderRequest, multiplier, principal float64) error {
	pick := req.Team
	if pick == nil {
		if o.OrderType != payment.OrderTypeBalance {
			return nil
		}
		_, err := c.ExecContext(ctx, `INSERT INTO recharge_entries(order_id,campaign_id,user_id,state,hold_until,draws)
            SELECT $1,id,$2,'reserved',LEAST($3::timestamptz,(rules->>'end')::timestamptz),
            LEAST((rules->>'limit')::int,$4::bigint/(rules->>'face')::bigint)
            FROM recharge_campaigns WHERE enabled AND rules->>'kind'='draw' AND rules->>'currency'=$5
            AND (rules->>'start')::timestamptz<=now() AND (rules->>'end')::timestamptz>now()
            AND $4::bigint >= (rules->>'face')::bigint FOR SHARE`, o.ID, o.UserID, o.ExpiresAt, rechargeCents(principal), req.campaignCurrency)
		if err != nil {
			return err
		}
		return reserveCard(ctx, c, o, req.campaignCurrency, rechargeCents(principal), multiplier)
	}
	if !pick.validTeamTarget() {
		return campaignConflict("请使用邀请链接参团")
	}
	if pick.Action == "open" && !rechargeLinks().configured() {
		return campaignConflict("短链服务暂不可用，无法创建邀请团")
	}
	r, enabled, err := lockedCampaign(ctx, c, pick.Campaign)
	if err != nil {
		return err
	}
	now := time.Now()
	if !enabled || now.Before(r.Start) || !now.Before(r.End) || r.Kind == rechargeDraw || r.Currency != req.campaignCurrency {
		return campaignConflict("活动未开放或支付币种不匹配")
	}
	if err = releaseReservations(ctx, c, pick.Campaign); err != nil {
		return err
	}
	var count int
	var pending bool
	err = campaignRow(ctx, c, `SELECT count(*),coalesce(bool_or(`+rechargeActiveSeat+`),false)
        FROM `+rechargeSeats+` e JOIN recharge_teams t ON t.code=e.team_code
        WHERE e.campaign_id=$1 AND e.user_id=$2 AND e.state<>'released'`, []any{pick.Campaign, o.UserID}, &count, &pending)
	if err != nil {
		return err
	}
	if r.CardRate > 0 {
		var ready int
		if err = campaignRow(ctx, c, "SELECT count(*) FROM recharge_cards WHERE user_id=$1 AND campaign_id=$2 AND state='ready'", []any{o.UserID, pick.Campaign}, &ready); err != nil {
			return err
		}
		if count+ready >= r.Limit && ready > 0 {
			return campaignConflict("你的参与名额已留给获得的团卡，请使用团卡开团")
		}
	}
	if pending || count >= r.Limit {
		return campaignConflict("已参与该活动或有待付款订单，请查看我的拼团")
	}
	code := pick.Code
	deadline := o.ExpiresAt
	if r.End.Before(deadline) {
		deadline = r.End
	}
	if code == "" {
		if r.CardRate > 0 {
			return campaignConflict("该活动仅限使用已获得的团卡开团")
		}
		if r.quote(multiplier) != pick.Price {
			return campaignConflict("充值报价已变化，请刷新后确认")
		}
		err = campaignRow(ctx, c, `SELECT count(*) FROM recharge_teams WHERE campaign_id=$1 AND state<>'expired'`, []any{pick.Campaign}, &count)
		if err != nil {
			return err
		}
		if count >= r.Capacity {
			return campaignConflict("本期可开团数已用完")
		}
		code = uuid.NewString()
		_, err = c.ExecContext(ctx, `INSERT INTO recharge_teams(code,campaign_id,price,state,expires_at,host_user_id)
            VALUES($1,$2,jsonb_build_object('pay',$3::bigint,'credit',$4::bigint,'extra',$5::bigint),'opening',$6,$7)`,
			code, pick.Campaign, pick.Price.Pay, pick.Price.Credit, pick.Price.Extra, deadline, o.UserID)
		if err != nil {
			return err
		}
	} else {
		var resolved string
		var resolveErr error
		if pick.Action == "plaza" {
			// This check shares the campaign lock with visibility changes and seat allocation.
			resolveErr = campaignRow(ctx, c, `SELECT t.code FROM recharge_teams t JOIN recharge_campaigns c ON c.id=t.campaign_id
     WHERE t.display_id=$1 AND c.id=$2 AND t.host_user_id<>$3 AND `+plazaOpen, []any{code, pick.Campaign, o.UserID}, &resolved)
			if errors.Is(resolveErr, sql.ErrNoRows) {
				return campaignConflict("该团已下架或不可加入，请刷新拼团广场")
			}
		} else {
			resolved, resolveErr = resolveRechargeInvite(ctx, c, code)
		}
		if resolveErr != nil {
			return resolveErr
		}
		code = resolved
		var end time.Time
		err = campaignRow(ctx, c, `SELECT t.expires_at FROM recharge_teams t WHERE t.code=$1 AND t.campaign_id=$2 AND t.state='open'
            AND t.price=jsonb_build_object('pay',$3::bigint,'credit',$4::bigint,'extra',$5::bigint)
            AND (SELECT count(*) FROM `+rechargeSeats+` e WHERE e.team_code=t.code AND e.state<>'released')<$6
            AND NOT EXISTS (SELECT FROM recharge_entries e WHERE e.team_code=t.code AND e.state='counted' AND e.user_id=$7) FOR UPDATE`,
			[]any{code, pick.Campaign, pick.Price.Pay, pick.Price.Credit, pick.Price.Extra, r.Size, o.UserID}, &end)
		if errors.Is(err, sql.ErrNoRows) {
			return campaignConflict("拼团已满、已结束或报价已变化")
		}
		if err != nil {
			return err
		}
		if end.Before(deadline) {
			deadline = end
		}
	}
	if !time.Now().Before(deadline) {
		return campaignConflict("已超过拼团截止时间")
	}
	if deadline.Before(o.ExpiresAt) {
		if _, err = c.ExecContext(ctx, "UPDATE payment_orders SET expires_at=$1 WHERE id=$2", deadline, o.ID); err != nil {
			return err
		}
		o.ExpiresAt = deadline
	}
	_, err = c.ExecContext(ctx, `INSERT INTO recharge_entries(order_id,campaign_id,user_id,team_code,state,hold_until)
        VALUES($1,$2,$3,$4,'reserved',$5)`, o.ID, pick.Campaign, o.UserID, code, deadline)
	return err
}

// Preserve seats for confirmed payments while a balance fulfillment is retried.
func releaseReservations(ctx context.Context, c *dbent.Client, id int64) error {
	_, err := c.ExecContext(ctx, `UPDATE recharge_entries e SET state='released' FROM `+rechargeOrders+` o
        WHERE e.campaign_id=$1 AND e.state='reserved' AND e.order_id=o.id AND
        (o.refunded OR o.paid_at>e.hold_until OR (o.paid_at IS NULL AND
         (e.hold_until<=now() OR o.status IN ('CANCELLED','EXPIRED','FAILED'))))`, id)
	if err != nil {
		return err
	}
	_, err = c.ExecContext(ctx, `UPDATE recharge_teams t SET state='expired' FROM recharge_campaigns c
        WHERE c.id=t.campaign_id AND t.campaign_id=$1 AND t.state IN ('opening','open')
        AND (t.state='opening' OR (t.expires_at<=now() AND `+rechargeUnderfilledTeam+`) OR
            NOT EXISTS(SELECT FROM `+rechargeSeats+` e WHERE e.team_code=t.code AND e.state='counted'))
        AND NOT EXISTS(SELECT FROM recharge_entries e WHERE e.team_code=t.code AND e.state='reserved')`, id)
	return err
}
