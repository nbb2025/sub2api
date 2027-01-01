package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/shopspring/decimal"
)

const (
	rechargeDiscount = "discount"
	rechargeFixed    = "fixed"
	rechargeDraw     = "draw"
)

// Payment-currency amounts and USD account credits have distinct fields.
// Only currencies with two fractional digits are available for campaigns.
type RechargeCampaign struct {
	Title         string          `json:"title"`
	Kind          string          `json:"kind"`
	Currency      string          `json:"currency"`
	Face          int64           `json:"face"`
	Off           int64           `json:"off"` // percent reduction, 10 = 九折
	Gift          int64           `json:"gift"`
	Size          int             `json:"size"`
	Hours         int             `json:"hours"`
	SprintMinutes int             `json:"sprint_minutes,omitempty"` // zero disables the optional double group bonus
	CardRate      int             `json:"card_rate,omitempty"`      // integer percentage, zero for a regular group
	Relay         bool            `json:"relay,omitempty"`
	Shared        bool            `json:"shared,omitempty"`
	Leader        bool            `json:"leader,omitempty"`
	Report        bool            `json:"report,omitempty"`
	PermanentAff  bool            `json:"permanent_aff,omitempty"`
	Capacity      int             `json:"capacity"` // max groups, including open and reserved groups
	Limit         int             `json:"limit"`    // per user, in groups or draws
	Start         time.Time       `json:"start"`
	End           time.Time       `json:"end"`
	Prizes        []RechargePrize `json:"prizes,omitempty"`
}

type RechargePrize struct {
	Cents int64 `json:"cents"`
	Count int   `json:"count"`
}

type RechargePrice struct {
	Pay    int64 `json:"pay"`
	Credit int64 `json:"credit"`
	Extra  int64 `json:"extra"`
}

type RechargeSelection struct {
	Campaign int64         `json:"campaign"`
	Action   string        `json:"action"` // open, join by private invitation, or plaza by display ID
	Code     string        `json:"code,omitempty"`
	Price    RechargePrice `json:"price"`
	Total    int64         `json:"total"`
}

func (r RechargeCampaign) validate() error {
	bad := func(msg string) error { return infraerrors.BadRequest("INVALID_CAMPAIGN", msg) }
	if r.Title == "" || utf8.RuneCountInString(r.Title) > 64 || !r.End.After(r.Start) || !r.End.After(time.Now()) || r.Start.IsZero() ||
		(r.Currency != "CNY" && r.Currency != "USD") || r.Face < 1 || r.Face > 100000000 || r.Limit < 1 || r.Limit > 10000 {
		return bad("请核对活动名、有效期、币种、金额和每人上限")
	}
	if r.Kind == rechargeDraw {
		if r.PermanentAff || r.CardRate != 0 || r.Relay || r.Shared || r.Leader || r.Report || r.SprintMinutes != 0 || r.Gift != 0 || r.Off != 0 || len(r.Prizes) == 0 || len(r.Prizes) > 20 {
			return bad("请配置抽奖奖池")
		}
		seen := map[int64]bool{}
		sum := 0
		for _, p := range r.Prizes {
			if p.Count < 1 || p.Count > 1000000 || p.Cents < 0 || p.Cents > 10000000 || seen[p.Cents] {
				return bad("奖品金额须唯一，数量须为正整数")
			}
			seen[p.Cents] = true
			sum += p.Count
		}
		if sum > 1000000 || (len(seen) == 1 && seen[0]) || r.Limit > 100 {
			return bad("请检查奖池总数、奖项及个人抽奖上限（最多 100）")
		}
		return nil
	}
	if r.Size < 2 || r.Size > 50 || r.Hours < 1 || r.Hours > 168 || r.Capacity < 1 || r.Capacity > 100000 || len(r.Prizes) != 0 {
		return bad("拼团人数 2–50，时限 1–168 小时，请设置可开团数")
	}
	if r.CardRate < 0 || r.CardRate > 100 || (r.Relay && r.Size < 3) {
		return bad("团卡概率须为 0–100%，接力翻牌至少需要 3 人")
	}
	if r.SprintMinutes < 0 || r.SprintMinutes >= r.Hours*60 {
		return bad("翻倍时限须短于成团时限，填 0 关闭")
	}
	switch r.Kind {
	case rechargeFixed:
		if r.Gift < 1 || r.Gift > 10000000 || r.Off != 0 {
			return bad("请设置成团后每人获得的固定额度")
		}
	case rechargeDiscount:
		if r.Off < 1 || r.Off >= 100 || r.Gift != 0 {
			return bad("请设置 1–99 的优惠百分比")
		}
	default:
		return bad("未知活动类型")
	}
	return nil
}

func rechargeCents(n float64) int64 { return decimal.NewFromFloat(n).Shift(2).Round(0).IntPart() }

func (r RechargeCampaign) quote(multiplier float64) RechargePrice {
	face := float64(r.Face) / 100
	pay := face
	if r.Kind == rechargeDiscount {
		pay = calculateDiscountedPayBase(face, float64(r.Off), r.Currency)
	}
	credit := rechargeCents(calculateCreditedBalance(pay, multiplier))
	extra := r.Gift
	if r.Kind == rechargeDiscount {
		extra = rechargeCents(calculateCreditedBalance(face, multiplier)) - credit
	}
	return RechargePrice{Pay: rechargeCents(pay), Credit: credit, Extra: extra}
}

func campaignRow(ctx context.Context, c *dbent.Client, query string, args []any, dest ...any) error {
	rows, err := c.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err = rows.Err(); err != nil {
			return err
		}
		return sql.ErrNoRows
	}
	return rows.Scan(dest...)
}

func campaignJSON[T any](ctx context.Context, c *dbent.Client, query string, args ...any) ([]T, error) {
	rows, err := c.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []T{}
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		var item T
		if err = json.Unmarshal(raw, &item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *PaymentService) validateCampaign(ctx context.Context, r RechargeCampaign) error {
	if err := r.validate(); err != nil {
		return err
	}
	if r.Kind != rechargeDraw {
		cfg, err := s.configService.GetPaymentConfig(ctx)
		if err != nil {
			return err
		}
		price := r.quote(cfg.BalanceRechargeMultiplier)
		if price.Credit <= 0 || price.Pay <= 0 || price.Extra <= 0 {
			return infraerrors.BadRequest("INVALID_PRICE", "当前档位无法产生有效的拼团优惠")
		}
		if _, err = s.validateOrderInput(ctx, CreateOrderRequest{OrderType: payment.OrderTypeBalance, Amount: float64(price.Pay) / 100}, cfg); err != nil {
			return err
		}
	}
	return nil
}

func (s *PaymentService) checkCampaignActivation(ctx context.Context, c *dbent.Client, id int64, r RechargeCampaign) error {
	if r.PermanentAff && (s.affiliateService == nil || !s.affiliateService.IsEnabled(ctx)) {
		return campaignConflict("请先开启系统邀请返利，再开启含永久 AFF 的活动")
	}
	if r.CardRate > 0 {
		var peak int
		err := campaignRow(ctx, c, `WITH events AS (
			    SELECT (rules->>'start')::timestamptz a,(rules->>'end')::timestamptz b,(rules->>'card_rate')::int rate
			    FROM recharge_campaigns WHERE id<>$1 AND enabled AND rules->>'currency'=$2 AND (rules->>'card_rate')::int>0
			), points AS (SELECT $3::timestamptz ts UNION SELECT a FROM events WHERE a>=$3 AND a<$4)
			SELECT coalesce(max((SELECT sum(rate) FROM events WHERE a<=ts AND b>ts)),0) FROM points`, []any{id, r.Currency, r.Start, r.End}, &peak)
		if err != nil {
			return err
		}
		if peak+r.CardRate > 100 {
			return campaignConflict("同币种同一时段团卡掉落概率合计不能超过 100%")
		}
	}
	return nil
}

func (s *PaymentService) CreateCampaign(ctx context.Context, r RechargeCampaign) (int64, error) {
	r.Title = strings.TrimSpace(r.Title)
	if err := s.validateCampaign(ctx, r); err != nil {
		return 0, err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return 0, err
	}
	var id int64
	err = campaignRow(ctx, s.entClient, `INSERT INTO recharge_campaigns(rules,remaining)
        VALUES($1,coalesce($1::jsonb->'prizes','[]'::jsonb)) RETURNING id`, []any{string(raw)}, &id)
	return id, err
}

func (s *PaymentService) EnableCampaign(ctx context.Context, id int64, enabled bool) error {
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	c := tx.Client()
	if enabled {
		// Serialize configuration changes so overlapping drop windows can
		// never allocate more than the 100 available percentage points.
		if _, err = c.ExecContext(ctx, "SELECT pg_advisory_xact_lock(531274069)"); err != nil {
			return err
		}
		r, _, err := lockedCampaign(ctx, c, id)
		if err != nil {
			return err
		}
		if err = s.checkCampaignActivation(ctx, c, id, r); err != nil {
			return err
		}
	}
	res, err := c.ExecContext(ctx, `UPDATE recharge_campaigns SET enabled=$2,revision=revision+(enabled<>$2)::int WHERE id=$1
        AND (NOT $2 OR (rules->>'end')::timestamptz > now())`, id, enabled)
	if err != nil {
		if strings.Contains(err.Error(), "recharge_one_draw") {
			return infraerrors.Conflict("DRAW_EXISTS", "同币种只能开启一个抽奖活动，请先关闭原活动")
		}
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return infraerrors.NotFound("CAMPAIGN_NOT_FOUND", "活动不存在或已经结束")
	}
	return tx.Commit()
}

func campaignConflict(msg string) error { return infraerrors.Conflict("CAMPAIGN_UNAVAILABLE", msg) }

func lockedCampaign(ctx context.Context, c *dbent.Client, id int64) (RechargeCampaign, bool, error) {
	var r RechargeCampaign
	var raw []byte
	var enabled bool
	err := campaignRow(ctx, c, `SELECT rules,enabled FROM recharge_campaigns WHERE id=$1 FOR UPDATE`, []any{id}, &raw, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, campaignConflict("活动不存在")
	}
	if err != nil {
		return r, false, err
	}
	if err = json.Unmarshal(raw, &r); err != nil {
		return r, false, fmt.Errorf("invalid stored recharge rule: %w", err)
	}
	return r, enabled, nil
}
