package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/google/uuid"
)

// Re-evaluated under the same campaign lock on checkout. Public identifiers
// are never accepted as invitation tokens and never confer attribution.
const plazaOpen = `c.enabled AND c.plaza_enabled AND t.listing='public' AND t.state='open'
 AND t.expires_at>now() AND (c.rules->>'start')::timestamptz<=now() AND (c.rules->>'end')::timestamptz>now()
 AND EXISTS (SELECT FROM ` + rechargeSeats + ` h JOIN users u ON u.id=h.user_id
    WHERE h.team_code=t.code AND h.user_id=t.host_user_id AND h.state='counted'
    AND h.eligible AND u.deleted_at IS NULL AND u.status='active')`

func (s *PaymentService) RechargePlaza(ctx context.Context, uid, campaign int64, page int) ([]RechargeTeamView, error) {
	if uid <= 0 || campaign <= 0 || page < 1 || page > 10000 {
		return nil, campaignConflict("无效的广场查询")
	}
	// Explicit allowlist, including no short link, internal team code, or member data.
	return campaignJSON[RechargeTeamView](ctx, s.entClient, `SELECT jsonb_build_object(
 'id',c.id,'rules',c.rules-'permanent_aff','price',t.price,'display_id',t.display_id,
 'state','open','server_now',now(),'expires',t.expires_at,'sprint_until',t.sprint_until,
 'paid',m.paid,'reserved',m.held,'relay_roll',t.relay_roll,'available',true)
 FROM recharge_teams t JOIN recharge_campaigns c ON c.id=t.campaign_id
 CROSS JOIN LATERAL (SELECT count(*) FILTER(WHERE e.state='counted' AND e.funded) paid,
 count(*) FILTER(WHERE e.state='reserved' OR (e.state='counted' AND NOT e.funded)) held,
 bool_or(e.user_id=$1) joined FROM `+rechargeSeats+` e WHERE e.team_code=t.code AND e.state<>'released') m
 WHERE t.campaign_id=$2 AND `+plazaOpen+` AND NOT m.joined AND m.paid>0 AND m.paid+m.held<(c.rules->>'size')::int
 AND (SELECT count(*) FROM `+rechargeSeats+` a WHERE a.user_id=$1 AND a.campaign_id=$2 AND a.state<>'released')+
 (SELECT count(*) FROM recharge_cards k WHERE k.user_id=$1 AND k.campaign_id=$2 AND k.state='ready')<(c.rules->>'limit')::int
 AND NOT EXISTS (SELECT FROM `+rechargeSeats+` a JOIN recharge_teams t2 ON t2.code=a.team_code WHERE a.user_id=$1 AND a.campaign_id=$2 AND a.state<>'released'
 AND (a.state='reserved' OR t2.state='opening' OR (t2.state='open' AND t2.expires_at>now())))
 ORDER BY t.expires_at,t.display_id LIMIT 13 OFFSET $3`, uid, campaign, (page-1)*12)
}

type RechargeAdminPage struct {
	Items []json.RawMessage `json:"items"`
	Total int               `json:"total"`
}

// A zero campaign ID is reserved for the separate all-campaigns admin route.
func (s *PaymentService) AdminTeams(ctx context.Context, id int64, filter, search, visibility string, page int) (RechargeAdminPage, error) {
	out := RechargeAdminPage{Items: []json.RawMessage{}}
	search = strings.TrimSpace(search)
	if id < 0 || page < 1 || page > 100000 || len(search) > 256 {
		return out, campaignConflict("无效的查询条件")
	}
	switch filter {
	case "", "open", "opening", "settling", "ended", "won", "expired", "unstarted":
	default:
		return out, campaignConflict("无效的拼团状态")
	}
	switch visibility {
	case "", "private", "public", "hidden":
	default:
		return out, campaignConflict("无效的展示状态")
	}
	// Explicit PAY- and # prefixes should not also match an unrelated user
	// or payment with the same numeric ID.
	mode := ""
	for _, prefix := range []string{"PAY-", "#"} {
		if suffix, ok := strings.CutPrefix(strings.ToUpper(search), prefix); ok && len(suffix) > 0 && strings.Trim(suffix, "0123456789") == "" {
			search, mode = suffix, prefix
			break
		}
	}
	var items []byte
	err := campaignRow(ctx, s.entClient, `WITH scoped AS (
 SELECT t.*,CASE
 WHEN t.state='won' THEN 'won'
 WHEN `+rechargeSettlingTeam+` THEN 'settling'
 WHEN t.state IN ('open','opening') AND t.expires_at>now() THEN t.state
 WHEN t.opened_at IS NOT NULL OR EXISTS (SELECT FROM recharge_entries h WHERE h.team_code=t.code AND h.user_id=t.host_user_id AND h.state='counted') THEN 'expired'
 ELSE 'unstarted' END AS phase
 FROM recharge_teams t JOIN recharge_campaigns c ON c.id=t.campaign_id
 WHERE ($1::bigint=0 OR t.campaign_id=$1) AND ($5='' OR t.listing=$5)
 AND ($2='' OR ($6='' AND (left(t.display_id::text,length($2))=lower($2)
 OR EXISTS (SELECT FROM recharge_team_links l WHERE l.team_code=t.code AND l.short_url=$2)))
 OR EXISTS (SELECT FROM recharge_entries e JOIN users u ON u.id=e.user_id JOIN payment_orders o ON o.id=e.order_id
 WHERE e.team_code=t.code AND (($6<>'#' AND e.order_id::text=$2) OR ($6<>'PAY-' AND e.user_id::text=$2)
 OR ($6='' AND (lower(u.email)=lower($2) OR o.out_trade_no=$2 OR o.recharge_code=$2)))))
 ), matches AS (SELECT * FROM scoped WHERE $4='' OR phase=$4 OR ($4='ended' AND phase IN ('won','expired'))),
 page AS (SELECT * FROM matches ORDER BY created_at DESC,display_id LIMIT 15 OFFSET $3)
 SELECT (SELECT count(*) FROM matches),coalesce(jsonb_agg(jsonb_build_object(
 'campaign',jsonb_build_object('id',c.id,'enabled',c.enabled,'plaza_enabled',c.plaza_enabled,
   'rules',jsonb_build_object('title',c.rules->>'title','size',(c.rules->>'size')::int,'currency',c.rules->>'currency','end',c.rules->>'end')),
 'server_now',now(),'id',t.display_id,'host_id',t.host_user_id,'host_email',u.email,'price',t.price,'revision',t.revision,
 'state',t.phase,
 'created_at',t.created_at,'opened_at',coalesce(t.opened_at,m.host_paid),'expires',t.expires_at,
 'sprint_until',t.sprint_until,'sprint_won',t.sprint_won,'won_at',t.won_at,'bonus_rate',t.bonus_rate,
 'listing',t.listing,'note',t.admin_note,'paid',m.paid,'reserved',m.held,'members',m.members,
 'credited',b.credited,'pending',b.pending,'events',v.events,'released',x.orders)
 ORDER BY t.created_at DESC,t.display_id),'[]'::jsonb)
 FROM page t JOIN recharge_campaigns c ON c.id=t.campaign_id JOIN users u ON u.id=t.host_user_id
 CROSS JOIN LATERAL (SELECT count(*) FILTER(WHERE e.state='counted' AND (e.funded OR t.state='won')) paid,
 count(*) FILTER(WHERE e.state='reserved' OR (e.state='counted' AND NOT e.funded AND t.state<>'won')) held,
 min(e.paid_at) FILTER(WHERE e.user_id=t.host_user_id) host_paid,
 jsonb_agg(jsonb_build_object('order_id',e.order_id,'user_id',e.user_id,'email',mu.email,'paid_at',e.paid_at,'out_trade_no',o.out_trade_no,
 'state',e.state,'status',o.status,'credited',g.credited,'pending',g.pending) ORDER BY e.order_id) members
 FROM `+rechargeSeats+` e JOIN users mu ON mu.id=e.user_id JOIN payment_orders o ON o.id=e.order_id
 CROSS JOIN LATERAL (SELECT coalesce(sum(cents) FILTER(WHERE credited_at IS NOT NULL),0) credited,
 coalesce(sum(cents) FILTER(WHERE credited_at IS NULL AND o.status<>'REFUNDED'),0) pending
 FROM recharge_rewards WHERE order_id=e.order_id AND slot<=0) g
 WHERE e.team_code=t.code AND e.state<>'released') m
 CROSS JOIN LATERAL (SELECT jsonb_agg(z) orders FROM (
 SELECT e.order_id,e.user_id,o.status,o.paid_at,o.out_trade_no FROM recharge_entries e JOIN payment_orders o ON o.id=e.order_id
 WHERE e.team_code=t.code AND (e.state='released' OR
 (o.status='REFUNDED' AND o.refund_at IS NOT NULL AND o.refund_amount>=o.amount AND o.amount>0
 AND NOT EXISTS (SELECT FROM recharge_rewards r WHERE r.order_id=e.order_id AND r.slot=0)))
 ORDER BY (($6<>'#' AND e.order_id::text=$2) OR ($6<>'PAY-' AND e.user_id::text=$2) OR ($6='' AND $2<>'' AND (o.out_trade_no=$2 OR o.recharge_code=$2))) DESC,e.order_id DESC LIMIT 20) z) x
 CROSS JOIN LATERAL (SELECT coalesce(sum(r.cents) FILTER(WHERE r.credited_at IS NOT NULL),0) credited,
 coalesce(sum(r.cents) FILTER(WHERE r.credited_at IS NULL AND NOT o.refunded),0) pending
 FROM recharge_entries e JOIN recharge_rewards r USING(order_id) JOIN `+rechargeOrders+` o ON o.id=e.order_id
 WHERE e.team_code=t.code AND r.slot<=0) b
 CROSS JOIN LATERAL (SELECT jsonb_agg(z) events FROM (
 SELECT actor_id,actor_role,action,created_at,changes FROM recharge_team_events WHERE campaign_id=t.campaign_id AND team_id=t.display_id ORDER BY id DESC LIMIT 10) z) v`,
		[]any{id, search, (page - 1) * 15, filter, visibility, mode}, &out.Total, &items)
	if err == nil {
		err = json.Unmarshal(items, &out.Items)
	}
	if err == nil {
		err = attachTeamCredits(ctx, s.entClient, out.Items, 0, nil)
	}
	return out, err
}

type TeamEdit struct {
	Revision    *int64     `json:"revision"`
	Listing     *string    `json:"listing"`
	Note        *string    `json:"note"`
	SprintUntil *time.Time `json:"sprint_until"`
	Expires     *time.Time `json:"expires"`
	Close       bool       `json:"close"`
	Paid        *int       `json:"paid"`
	Reason      string     `json:"reason"`
}

func teamEvent(ctx context.Context, c *dbent.Client, cid int64, team string, uid int64, role, action string, changes any) error {
	raw, err := json.Marshal(changes)
	if err != nil {
		return err
	}
	_, err = c.ExecContext(ctx, `INSERT INTO recharge_team_events(campaign_id,team_id,actor_id,actor_role,action,changes)
 VALUES($1,nullif($2,'')::uuid,$3,$4,$5,$6::jsonb)`, cid, team, uid, role, action, string(raw))
	return err
}

func (s *PaymentService) SetCampaignPlaza(ctx context.Context, id, actor int64, enabled bool) error {
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	c := tx.Client()
	r, _, err := lockedCampaign(ctx, c, id)
	if err != nil {
		return err
	}
	if actor <= 0 || r.Kind == rechargeDraw || enabled && !r.End.After(time.Now()) {
		return campaignConflict("不是可开放广场的拼团活动")
	}
	res, err := c.ExecContext(ctx, "UPDATE recharge_campaigns SET plaza_enabled=$1 WHERE id=$2 AND plaza_enabled<>$1", enabled, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 0 {
		if err = teamEvent(ctx, c, id, "", actor, "admin", "plaza", map[string]bool{"enabled": enabled}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *PaymentService) EditRechargeTeam(ctx context.Context, cid, actor int64, team string, admin bool, p TeamEdit) error {
	p.Reason = strings.TrimSpace(p.Reason)
	if actor <= 0 || cid <= 0 || len(team) != 36 || uuid.Validate(team) != nil || p.Revision == nil || utf8.RuneCountInString(p.Reason) > 200 {
		return campaignConflict("请刷新后重新选择拼团")
	}
	if !admin && (p.Listing == nil || p.Note != nil || p.Expires != nil || p.SprintUntil != nil || p.Close || p.Reason != "") {
		return campaignConflict("仅可操作自己的拼团展示")
	}
	if p.Close && (p.Reason == "" || p.Paid == nil || p.Expires != nil || p.SprintUntil != nil || p.Listing != nil || p.Note != nil) {
		return campaignConflict("请核对人数并单独提交提前结束原因")
	}
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	c := tx.Client()
	r, enabled, err := lockedCampaign(ctx, c, cid)
	if err != nil {
		return err
	}
	var host, revision int64
	var state, listing, note string
	var until, now time.Time
	var sprint sql.NullTime
	var plaza bool
	err = campaignRow(ctx, c, `SELECT t.host_user_id,t.revision,t.state,t.listing,t.admin_note,t.expires_at,t.sprint_until,c.plaza_enabled,clock_timestamp()
 FROM recharge_teams t JOIN recharge_campaigns c ON c.id=t.campaign_id WHERE t.campaign_id=$1 AND t.display_id=$2 FOR UPDATE OF t`,
		[]any{cid, team}, &host, &revision, &state, &listing, &note, &until, &sprint, &plaza, &now)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !admin && actor != host {
		return campaignConflict("拼团不存在或无操作权限")
	}
	if err != nil {
		return err
	}
	if revision != *p.Revision {
		return campaignConflict("拼团已被修改，请刷新后重试")
	}
	role := "admin"
	if !admin {
		role = "host"
	}
	if state != "open" || !until.After(now) {
		if !admin || p.Note == nil || p.Listing != nil || p.SprintUntil != nil || p.Expires != nil || p.Close {
			return campaignConflict("该团未开放或已结束，只可更新备注")
		}
	}
	changes := map[string]any{}
	action := "edit"
	if p.Listing != nil {
		v := *p.Listing
		validListing := v == "private" || v == "public" || (admin && v == "hidden")
		if !validListing || (!admin && listing == "hidden") {
			return campaignConflict("该团暂不能更改展示状态")
		}
		if v == "public" {
			if !plaza || !enabled || !r.End.After(now) {
				return campaignConflict("活动或拼团广场尚未开放")
			}
			var ok bool
			err = campaignRow(ctx, c, `SELECT EXISTS(SELECT FROM `+rechargeSeats+` e JOIN recharge_teams t ON e.team_code=t.code
     JOIN users u ON u.id=e.user_id WHERE t.display_id=$1 AND e.user_id=t.host_user_id AND e.state='counted'
     AND e.eligible AND u.deleted_at IS NULL AND u.status='active')`, []any{team}, &ok)
			if err != nil {
				return err
			}
			if !ok {
				return campaignConflict("团长订单未确认")
			}
		}
		if v != listing {
			changes["listing"] = []string{listing, v}
			listing = v
		}
	}
	if p.Note != nil {
		v := strings.TrimSpace(*p.Note)
		if utf8.RuneCountInString(v) > 200 {
			return campaignConflict("内部备注最多 200 字")
		}
		if v != note {
			changes["note"] = []string{note, v}
			note = v
		}
	}
	originalDeadline := until
	if p.Expires != nil {
		if !p.Expires.After(until) || p.Expires.After(r.End) {
			return campaignConflict("仅可延长成团时间，不能超过活动截止时间")
		}
		changes["expires"] = []time.Time{until, *p.Expires}
		until = *p.Expires
	}
	if p.SprintUntil != nil {
		if !sprint.Valid || !p.SprintUntil.After(now) || !p.SprintUntil.After(sprint.Time) || p.SprintUntil.After(until) || p.SprintUntil.After(r.End) {
			return campaignConflict("仅能延长已有翻倍活动，翻倍截止不能超过成团或活动截止")
		}
		changes["sprint_until"] = []time.Time{sprint.Time, *p.SprintUntil}
		sprint.Time = *p.SprintUntil
	}
	if p.Close || p.SprintUntil != nil || p.Expires != nil {
		// Serialize with payment confirmation and refund changes just as settlement does.
		if _, err = c.ExecContext(ctx, `SELECT o.id FROM payment_orders o JOIN recharge_entries e ON e.order_id=o.id
 JOIN recharge_teams t ON t.code=e.team_code WHERE t.display_id=$1 AND e.state<>'released' ORDER BY o.id FOR SHARE OF o`, team); err != nil {
			return err
		}
		var paid, held, timely int
		err = campaignRow(ctx, c, `SELECT count(*) FILTER(WHERE e.state='counted' AND e.eligible),count(*) FILTER(WHERE e.state='reserved' OR NOT e.eligible),
    count(*) FILTER(WHERE `+rechargeTimelySeat+`),clock_timestamp()
    FROM `+rechargeSeats+` e JOIN recharge_teams t ON t.code=e.team_code WHERE t.display_id=$1 AND e.state<>'released'`, []any{team}, &paid, &held, &timely, &now)
		if err != nil {
			return err
		}
		if timely >= r.Size {
			return campaignConflict("该团已满，请等待结算")
		}
		if !originalDeadline.After(now) || p.SprintUntil != nil && !p.SprintUntil.After(now) {
			return campaignConflict("该团或所选翻倍时间已截止，请刷新")
		}
		if p.Close {
			if held != 0 || paid != *p.Paid {
				return campaignConflict("有人待付款、订单处理中或人数已变化，请刷新后重试")
			}
			action = "close"
			state = "expired"
			listing = "private"
			changes["expires"] = []time.Time{until, now}
			until = now
			if sprint.Valid && sprint.Time.After(now) {
				changes["sprint_until"] = []time.Time{sprint.Time, now}
				sprint.Time = now
			}
		}
	}
	if len(changes) == 0 {
		return campaignConflict("未修改任何设置")
	}
	if p.Reason != "" {
		changes["reason"] = p.Reason
	}
	_, err = c.ExecContext(ctx, `UPDATE recharge_teams SET state=$2,listing=$3,admin_note=$4,expires_at=$5,sprint_until=$6,revision=revision+1 WHERE display_id=$1`, team, state, listing, note, until, sprint)
	if err != nil {
		return err
	}
	if err = teamEvent(ctx, c, cid, team, actor, role, action, changes); err != nil {
		return err
	}
	return tx.Commit()
}
