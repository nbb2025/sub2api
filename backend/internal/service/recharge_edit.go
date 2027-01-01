package service

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const campaignBoundSQL = `(EXISTS(SELECT FROM recharge_entries e WHERE e.campaign_id=c.id OR e.draw_campaign_id=c.id)
    OR EXISTS(SELECT FROM recharge_teams t WHERE t.campaign_id=c.id)
    OR EXISTS(SELECT FROM recharge_cards k WHERE k.campaign_id=c.id))`
const campaignAwaitingDrawSQL = `(c.rules->>'kind'='draw' AND EXISTS(
    SELECT FROM recharge_entries e WHERE e.campaign_id=c.id AND e.draws>0 AND e.state='reserved'))`

type RechargeCampaignEdit struct {
	Revision *int64           `json:"revision"`
	Rules    RechargeCampaign `json:"rules"`
}

// Counts edited by an operator are original totals, never a refill of
// consumed tickets. Zero-value outcomes consume a slot in exactly the
// same way as a winning draw, even if its credit is still pending.
func editedInventory(original, left, desired []RechargePrize) ([]RechargePrize, error) {
	conflict := campaignConflict("奖池数量与历史抽取记录不一致，请刷新后重试")
	if len(original) != len(left) {
		return nil, conflict
	}
	used := map[int64]int{}
	for i, p := range original {
		if p.Cents != left[i].Cents || left[i].Count < 0 || left[i].Count > p.Count {
			return nil, conflict
		}
		if p.Count > left[i].Count {
			used[p.Cents] = p.Count - left[i].Count
		}
	}
	result := make([]RechargePrize, len(desired))
	for i, p := range desired {
		p.Count -= used[p.Cents]
		if p.Count < 0 {
			return nil, campaignConflict("奖项总份数不能少于已抽取份数")
		}
		delete(used, p.Cents)
		result[i] = p
	}
	if len(used) != 0 {
		return nil, campaignConflict("不能删除或改价已抽取的奖项，请保留原档位")
	}
	return result, nil
}

func checkBoundRules(old, next RechargeCampaign, awaiting bool) error {
	if old.Kind != next.Kind || old.Currency != next.Currency || !old.Start.Equal(next.Start) {
		return campaignConflict("已有订单，不能更改活动类型、币种或开始时间")
	}
	if old.Kind == rechargeDraw {
		// The draw count and payment deadline of each existing order were
		// captured at checkout. Only new orders use a new threshold.
		if awaiting && (!slices.Equal(old.Prizes, next.Prizes) || old.Limit != next.Limit) {
			return campaignConflict("还有待结算的抽奖订单，请待其完成或超时后再改奖池或次数上限")
		}
		return nil
	}
	// Existing teams, invitations and cards use the same campaign ID.
	if next.End.Before(old.End) || next.Capacity < old.Capacity || next.Limit < old.Limit {
		return campaignConflict("已有拼团或团卡，只可延长活动、增加开团数或每人上限")
	}
	old.Title, old.End, old.Start, old.Limit, old.Capacity = next.Title, next.End, next.Start, next.Limit, next.Capacity
	if len(next.Prizes) == 0 {
		next.Prizes = nil
		old.Prizes = nil
	}
	if !reflect.DeepEqual(old, next) {
		return campaignConflict("已有拼团或团卡，不能变更已承诺的价格、人数和奖励规则")
	}
	return nil
}

func (s *PaymentService) EditCampaign(ctx context.Context, id, actor int64, change RechargeCampaignEdit) error {
	if id <= 0 || actor <= 0 || change.Revision == nil || *change.Revision < 0 {
		return infraerrors.BadRequest("INVALID_CAMPAIGN", "请刷新活动后再编辑")
	}
	next := change.Rules
	next.Title = strings.TrimSpace(next.Title)
	if err := s.validateCampaign(ctx, next); err != nil {
		return err
	}
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	c := tx.Client()
	// Same lock order as activation, then serialize against drawing,
	// reservation and group settlement before inspecting the inventory.
	if _, err = c.ExecContext(ctx, "SELECT pg_advisory_xact_lock(531274069)"); err != nil {
		return err
	}
	old, enabled, err := lockedCampaign(ctx, c, id)
	if err != nil {
		return err
	}
	var rev int64
	var bound, awaiting bool
	var raw []byte
	err = campaignRow(ctx, c, `SELECT revision,remaining,`+campaignBoundSQL+","+campaignAwaitingDrawSQL+`
        FROM recharge_campaigns c WHERE id=$1`, []any{id}, &rev, &raw, &bound, &awaiting)
	if err != nil {
		return err
	}
	if rev != *change.Revision {
		return campaignConflict("活动已被修改，请刷新后再编辑")
	}
	if bound {
		if err = checkBoundRules(old, next, awaiting); err != nil {
			return err
		}
	}
	if enabled {
		if err = s.checkCampaignActivation(ctx, c, id, next); err != nil {
			return err
		}
	}
	var left []RechargePrize
	if err = json.Unmarshal(raw, &left); err != nil {
		return err
	}
	remaining, err := editedInventory(old.Prizes, left, next.Prizes)
	if err != nil {
		return err
	}
	if bound && next.Kind == rechargeDraw && next.Limit < old.Limit {
		var peak int64
		err = campaignRow(ctx, c, `SELECT coalesce(max(used),0) FROM (
          SELECT sum(draws) used FROM recharge_entries WHERE coalesce(draw_campaign_id,campaign_id)=$1
          AND draws>0 AND state='counted' GROUP BY user_id) v`, []any{id}, &peak)
		if err != nil {
			return err
		}
		if peak > int64(next.Limit) {
			return campaignConflict("每人上限不能低于已有用户的实际抽奖次数")
		}
	}
	rules, err := json.Marshal(next)
	if err != nil {
		return err
	}
	inventory, err := json.Marshal(remaining)
	if err != nil {
		return err
	}
	_, err = c.ExecContext(ctx, `UPDATE recharge_campaigns SET legacy_title=coalesce(legacy_title,rules->>'title'),rules=$2,remaining=$3,
        plaza_enabled=plaza_enabled AND ($2::jsonb->>'kind')<>'draw',revision=revision+1 WHERE id=$1`, id, string(rules), string(inventory))
	if err != nil {
		if strings.Contains(err.Error(), "recharge_one_draw") {
			return infraerrors.Conflict("DRAW_EXISTS", "同币种只能开启一个抽奖活动，请先关闭原活动")
		}
		return err
	}
	if err = teamEvent(ctx, c, id, "", actor, "admin", "edit_campaign", map[string]any{
		"revision": rev + 1, "before": old, "after": next, "remaining": remaining,
	}); err != nil {
		return err
	}
	return tx.Commit()
}
