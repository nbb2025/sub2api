package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

type RechargeOffer struct {
	PlazaEnabled bool             `json:"plaza_enabled,omitempty"`
	ID           int64            `json:"id"`
	Rules        RechargeCampaign `json:"rules"`
	Price        RechargePrice    `json:"price"`
	Remaining    []RechargePrize  `json:"remaining,omitempty"`
}

type RechargeTeamView struct {
	Makeup   int64  `json:"makeup,omitempty"`
	Settling bool   `json:"settling,omitempty"`
	Listing  string `json:"listing,omitempty"`
	Revision int64  `json:"revision,omitempty"`
	RechargeOffer
	DisplayID   string     `json:"display_id"`
	RelayRoll   int        `json:"relay_roll,omitempty"`
	SharedRoll  int        `json:"shared_roll,omitempty"`
	LeaderRoll  int        `json:"leader_roll,omitempty"`
	BonusRate   int        `json:"bonus_rate,omitempty"`
	ReportTotal int64      `json:"report_total,omitempty"`
	Confirmed   bool       `json:"confirmed,omitempty"`
	IsHost      bool       `json:"is_host,omitempty"`
	ServerNow   time.Time  `json:"server_now"`
	SprintUntil *time.Time `json:"sprint_until,omitempty"`
	SprintWon   bool       `json:"sprint_won"`
	Code        string     `json:"code"`
	State       string     `json:"state"`
	Expires     time.Time  `json:"expires"`
	Paid        int        `json:"paid"`
	Reserved    int        `json:"reserved"`
	Available   bool       `json:"available"`
}
type RechargePlazaInfo struct {
	Currency string    `json:"currency"`
	ID       int64     `json:"id"`
	Title    string    `json:"title"`
	End      time.Time `json:"end"`
}

type RechargeOverview struct {
	Plazas       []RechargePlazaInfo `json:"plazas,omitempty"`
	ServerNow    time.Time           `json:"server_now"`
	NextChangeAt *time.Time          `json:"next_change_at,omitempty"`
	Cards        []RechargeCard      `json:"cards"`
	ShareReady   bool                `json:"share_ready"`
	Offers       []RechargeOffer     `json:"offers"`
	Mine         []RechargeTeamView  `json:"mine"`
	Rewards      []json.RawMessage   `json:"rewards"`
}

const teamViewSQL = `SELECT jsonb_build_object(
  'id',c.id,'rules',CASE WHEN ` + teamReferralWindow + ` THEN c.rules ELSE c.rules-'permanent_aff' END,'price',t.price,'code',t.code,'display_id',t.display_id,'is_host',t.host_user_id=$1,'confirmed',m.confirmed,
  'plaza_enabled',c.plaza_enabled AND c.enabled,
  'listing',CASE WHEN t.host_user_id=$1 THEN t.listing END,
  'revision',CASE WHEN t.host_user_id=$1 THEN t.revision END,
  'relay_roll',t.relay_roll,'shared_roll',t.shared_roll,'bonus_rate',t.bonus_rate,
  'leader_roll',CASE WHEN t.host_user_id=$1 OR (c.rules->>'report')::bool THEN t.leader_roll END,
  'report_total',CASE WHEN t.state='won' AND (c.rules->>'report')::bool THEN
   (SELECT sum(r.cents) FROM recharge_entries e JOIN recharge_rewards r USING(order_id)
     WHERE e.team_code=t.code AND r.slot<=0) END,
  'settling',(t.state='open' AND m.timely>=(c.rules->>'size')::int) OR (t.state='opening' AND m.timely>0),
  'state',CASE WHEN t.state='open' AND t.expires_at<=now() THEN 'expired' ELSE t.state END,
  'server_now',now(),'sprint_until',t.sprint_until,'sprint_won',t.sprint_won,
  'expires',t.expires_at,'paid',m.paid,'reserved',m.held,
  'available',c.enabled AND t.state='open' AND t.expires_at>now() AND m.held+m.paid<(c.rules->>'size')::int)
  FROM recharge_teams t JOIN recharge_campaigns c ON c.id=t.campaign_id
  CROSS JOIN LATERAL (SELECT count(*) FILTER(WHERE e.state='counted' AND (t.state='won' OR ` + rechargeSeatFunded + `)) AS paid,
      count(*) FILTER(WHERE e.state='reserved' OR (e.state='counted' AND t.state<>'won' AND NOT (` + rechargeSeatFunded + `))) AS held,
      count(*) FILTER(WHERE ` + rechargeTimelySeat + `) AS timely,
      bool_or(e.user_id=$1 AND e.state='counted' AND e.eligible) AS confirmed
      FROM ` + rechargeSeats + ` e WHERE e.team_code=t.code AND e.state<>'released') m `

// Only a member-specific short link is valid. Never infer an AFF
// inviter from a team ID, request body or the presence of a leader.
func resolveRechargeInvite(ctx context.Context, c *dbent.Client, token string) (string, error) {
	var code string
	err := campaignRow(ctx, c, `SELECT l.team_code FROM recharge_team_links l
    JOIN users u ON u.id=l.user_id AND u.deleted_at IS NULL AND u.status='active'
	JOIN recharge_entries e ON e.team_code=l.team_code AND e.user_id=l.user_id AND e.state='counted'
    JOIN `+rechargeOrders+` o ON o.id=e.order_id AND o.user_id=e.user_id AND o.eligible
    WHERE l.token=$1 AND l.short_url IS NOT NULL FOR SHARE OF o`, []any{token}, &code)
	if errors.Is(err, sql.ErrNoRows) {
		return "", infraerrors.NotFound("TEAM_NOT_FOUND", "邀请不存在")
	}
	return code, err
}

// This is also the anonymous projection. Only campaign terms and aggregate counts
// are included. Reading the page never joins a team or holds a payment slot.
func (s *PaymentService) PublicRechargeTeam(ctx context.Context, code string) (*RechargeTeamView, error) {
	resolved, err := resolveRechargeInvite(ctx, s.entClient, code)
	if err != nil {
		return nil, err
	}
	rows, err := campaignJSON[RechargeTeamView](ctx, s.entClient, teamViewSQL+`WHERE t.code=$2 AND t.state<>'opening' AND m.paid>0`, int64(0), resolved)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, infraerrors.NotFound("TEAM_NOT_FOUND", "拼团不存在")
	}
	rows[0].Code = code
	rows[0].Rules.PermanentAff = rows[0].Rules.PermanentAff && s.affiliateService != nil && s.affiliateService.IsEnabled(ctx)
	return &rows[0], nil
}

func (s *PaymentService) RechargeOverview(ctx context.Context, uid int64) (*RechargeOverview, error) {
	cfg, err := s.configService.GetPaymentConfig(ctx)
	if err != nil {
		return nil, err
	}
	// Return the next scheduled transition even when there are no offers yet.
	// One snapshot keeps the clock and visibility decision on the same side
	// of a boundary. No future campaign details are exposed.
	out := &RechargeOverview{ShareReady: rechargeLinks().configured(), Offers: []RechargeOffer{}}
	var next sql.NullTime
	var rawOffers, rawPlazas []byte
	err = campaignRow(ctx, s.entClient, `WITH scheduled AS (
        SELECT id,rules,remaining,plaza_enabled,(rules->>'start')::timestamptz AS starts_at,(rules->>'end')::timestamptz AS ends_at
        FROM recharge_campaigns WHERE enabled AND (rules->>'end')::timestamptz>now()
    ) SELECT now(),min(CASE WHEN starts_at>now() THEN starts_at ELSE ends_at END),
        coalesce(jsonb_agg(jsonb_build_object('id',id,'rules',rules,'remaining',remaining,'plaza_enabled',plaza_enabled) ORDER BY id DESC)
        FILTER (WHERE starts_at<=now() AND (coalesce((rules->>'card_rate')::int,0)=0 OR (
            (SELECT count(*) FROM recharge_cards k WHERE k.campaign_id=c.id AND k.state IN ('ready','used'))<(rules->>'capacity')::int
            AND (SELECT count(*) FROM recharge_cards k WHERE k.campaign_id=c.id AND k.user_id=$1 AND k.state='ready')+
                (SELECT count(*) FROM `+rechargeSeats+` e WHERE e.campaign_id=c.id AND e.user_id=$1 AND e.state<>'released') < (rules->>'limit')::int
        ))), '[]'::jsonb),
        coalesce(jsonb_agg(jsonb_build_object('id',id,'title',rules->>'title','currency',rules->>'currency','end',ends_at) ORDER BY id DESC)
        FILTER (WHERE starts_at<=now() AND plaza_enabled AND rules->>'kind'<>'draw'),'[]'::jsonb)
        FROM scheduled c`, []any{uid}, &out.ServerNow, &next, &rawOffers, &rawPlazas)
	if err != nil {
		return nil, err
	}
	if next.Valid {
		out.NextChangeAt = &next.Time
	}
	// Active public teams can still accept members after the final group card was issued.
	if err := json.Unmarshal(rawPlazas, &out.Plazas); err != nil {
		return nil, err
	}
	var rows []RechargeOffer
	if err := json.Unmarshal(rawOffers, &rows); err != nil {
		return nil, err
	}
	affEnabled := s.affiliateService != nil && s.affiliateService.IsEnabled(ctx)
	for _, item := range rows {
		item.Rules.PermanentAff = item.Rules.PermanentAff && affEnabled
		if item.Rules.CardRate > 0 && !out.ShareReady {
			continue
		}
		if item.Rules.Kind != rechargeDraw {
			item.Price = item.Rules.quote(cfg.BalanceRechargeMultiplier)
			if item.Price.Extra <= 0 || item.Price.Credit <= 0 || item.Price.Pay <= 0 {
				continue
			}
		}
		out.Offers = append(out.Offers, item)
	}
	out.Mine, err = campaignJSON[RechargeTeamView](ctx, s.entClient, teamViewSQL+`WHERE EXISTS (
        SELECT FROM `+rechargeSeats+` x WHERE x.team_code=t.code AND x.user_id=$1 AND x.state<>'released')
        ORDER BY (t.state IN ('opening','open') AND t.expires_at>now()) DESC, t.created_at DESC,t.display_id LIMIT 30`, uid)
	if err != nil {
		return nil, err
	}
	for i := range out.Mine {
		out.Mine[i].Rules.PermanentAff = out.Mine[i].Rules.PermanentAff && affEnabled
	}
	out.Cards, err = campaignJSON[RechargeCard](ctx, s.entClient, `SELECT jsonb_build_object('id',c.id,'rules',c.rules,'price',k.price,'order_id',k.order_id)
        FROM recharge_cards k JOIN recharge_campaigns c ON c.id=k.campaign_id
        JOIN `+rechargeOrders+` o ON o.id=k.order_id AND o.user_id=k.user_id AND o.eligible
        WHERE k.user_id=$1 AND k.state='ready' AND c.enabled AND (c.rules->>'end')::timestamptz>now()
        ORDER BY k.order_id DESC`, uid)
	if err != nil {
		return nil, err
	}
	for i := range out.Cards {
		out.Cards[i].Rules.PermanentAff = out.Cards[i].Rules.PermanentAff && affEnabled
	}
	out.Rewards, err = campaignJSON[json.RawMessage](ctx, s.entClient, `SELECT jsonb_build_object(
        'title',c.rules->>'title','cents',r.cents,'slot',r.slot,'order_id',r.order_id,
        'credited',r.credited_at IS NOT NULL,'time',r.created_at)
        FROM recharge_entries e JOIN recharge_rewards r USING(order_id)
        JOIN recharge_campaigns c ON c.id=CASE WHEN r.slot>0 THEN coalesce(e.draw_campaign_id,e.campaign_id) ELSE e.campaign_id END
        JOIN `+rechargeOrders+` o ON o.id=e.order_id AND o.user_id=e.user_id
        WHERE e.user_id=$1 AND (r.credited_at IS NOT NULL OR NOT o.refunded) ORDER BY r.created_at DESC,r.slot LIMIT 100`, uid)
	if err == nil && uid > 0 {
		err = attachTeamCredits(ctx, s.entClient, out.Rewards, uid, out.Mine)
	}
	return out, err
}

func (s *PaymentService) AdminCampaigns(ctx context.Context) ([]json.RawMessage, error) {
	return campaignJSON[json.RawMessage](ctx, s.entClient, `WITH team_progress AS MATERIALIZED (
        SELECT t.campaign_id,t.state,t.listing,t.expires_at,`+rechargeSettlingTeam+` settling
        FROM recharge_teams t JOIN recharge_campaigns c ON c.id=t.campaign_id
        WHERE t.state IN ('open','opening')
    ), progress AS (
        SELECT campaign_id,count(*) FILTER (WHERE settling) settling,
         count(*) FILTER(WHERE state='open' AND expires_at>now() AND NOT settling) active,
         count(*) FILTER(WHERE state='open' AND expires_at>now() AND NOT settling AND listing='public') listed
         FROM team_progress GROUP BY campaign_id
    ), payouts AS (SELECT CASE WHEN r.slot>0 THEN coalesce(e.draw_campaign_id,e.campaign_id) ELSE e.campaign_id END AS campaign_id,r.*,o.refunded
        FROM recharge_entries e JOIN recharge_rewards r USING(order_id)
        JOIN `+rechargeOrders+` o ON o.id=e.order_id AND o.user_id=e.user_id)
        SELECT jsonb_build_object('id',c.id,'rules',c.rules,'enabled',c.enabled,'plaza_enabled',c.plaza_enabled,
        'cards',(SELECT count(*) FROM recharge_cards k WHERE k.campaign_id=c.id AND k.state IN ('ready','used')),
        'opened',(SELECT count(DISTINCT e.team_code) FROM recharge_entries e WHERE e.campaign_id=c.id AND e.state='counted'),
        'active',coalesce(max(p.active),0),'listed',coalesce(max(p.listed),0),'settling',coalesce(max(p.settling),0),
        'won',(SELECT count(*) FROM recharge_teams WHERE campaign_id=c.id AND state='won'),
        'sprint_wins',(SELECT count(*) FROM recharge_teams WHERE campaign_id=c.id AND sprint_won),
        'paid',(SELECT count(*) FROM recharge_entries e JOIN `+rechargeOrders+` o ON o.id=e.order_id
            WHERE (e.campaign_id=c.id OR e.draw_campaign_id=c.id) AND e.state='counted'
            AND (e.team_code IS NULL OR e.draw_campaign_id=c.id OR o.funded OR
                EXISTS (SELECT FROM recharge_rewards r WHERE r.order_id=e.order_id AND r.slot=0))),
        'credited',coalesce(sum(r.cents) FILTER(WHERE r.credited_at IS NOT NULL),0),
        'pending',count(r.order_id) FILTER(WHERE r.credited_at IS NULL AND NOT r.refunded),'draws',count(*) FILTER(WHERE r.slot>0))
        FROM recharge_campaigns c LEFT JOIN progress p ON p.campaign_id=c.id LEFT JOIN payouts r ON r.campaign_id=c.id GROUP BY c.id ORDER BY c.enabled DESC,c.id DESC`)
}
