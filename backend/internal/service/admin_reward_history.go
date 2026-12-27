package service

import (
	"context"
	"fmt"
	"time"
)

// A read-only projection. Slot zero is a team payout, -1 a leader bonus,
// and positive slots are draws (including cards with a separate draw campaign).
// Never generate another balance adjustment or include these in the paid total.
func (s *adminServiceImpl) listRewardHistory(ctx context.Context, userID int64, kind string, offset, limit int) ([]RedeemCode, int64, error) {
	if s.entClient == nil || userID <= 0 {
		return nil, 0, nil
	}
	const events = ` FROM recharge_entries e JOIN recharge_rewards r USING(order_id)
 WHERE e.user_id=$1 AND r.credited_at IS NOT NULL AND r.cents>0
 AND ($2='' OR $2='campaign_reward' OR CASE WHEN r.slot=0 THEN 'team_reward'
 WHEN r.slot=-1 THEN 'leader_reward' ELSE 'draw_reward' END=$2)`
	var total int64
	if err := campaignRow(ctx, s.entClient, "SELECT count(*)"+events, []any{userID, kind}, &total); err != nil {
		return nil, 0, err
	}
	result := []RedeemCode{}
	if int64(offset) >= total {
		return result, total, nil
	}
	rows, err := s.entClient.QueryContext(ctx, `SELECT p.order_id,p.slot,p.cents,p.credited_at,p.created_at,c.rules->>'title'
 FROM (SELECT r.order_id,r.slot,r.cents,r.credited_at,r.created_at,
 CASE WHEN r.slot>0 THEN coalesce(e.draw_campaign_id,e.campaign_id) ELSE e.campaign_id END campaign_id`+events+`
 ORDER BY r.credited_at DESC,r.order_id DESC,r.slot LIMIT $3 OFFSET $4) p
 JOIN recharge_campaigns c ON c.id=p.campaign_id
 ORDER BY p.credited_at DESC,p.order_id DESC,p.slot`, userID, kind, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var order, cents int64
		var slot int
		var credited, created time.Time
		var title string
		if err = rows.Scan(&order, &slot, &cents, &credited, &created, &title); err != nil {
			return nil, 0, err
		}
		typ, code := "team_reward", fmt.Sprintf("PAY-%d", order)
		if slot == -1 {
			typ = "leader_reward"
		} else if slot > 0 {
			typ = "draw_reward"
			code += fmt.Sprintf(" · #%d", slot)
		}
		result = append(result, RedeemCode{ID: -order, Code: code, Type: typ, Value: float64(cents) / 100, Status: StatusUsed, UsedBy: &userID, UsedAt: &credited, CreatedAt: created, Notes: title})
	}
	return result, total, rows.Err()
}
