package service

import (
	"context"
	"encoding/json"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
)

// Only project credits already posted by an administrator. An audit event
// does not grant a reward. A bad or duplicated event must neither break the
// page nor turn an unrelated balance change into a team bonus.
type postedTeamCredit struct {
	Order int64     `json:"order_id"`
	Team  string    `json:"team"`
	Cents int64     `json:"cents"`
	Time  time.Time `json:"at"`
}

func postedTeamCredits(ctx context.Context, c *dbent.Client, orders []int64, userID int64) (map[int64]postedTeamCredit, error) {
	if len(orders) == 0 {
		return nil, nil
	}
	ids, err := json.Marshal(orders)
	if err != nil {
		return nil, err
	}
	type audit struct {
		Order  int64  `json:"order_id"`
		Team   string `json:"team"`
		Detail string `json:"detail"`
	}
	events, err := campaignJSON[audit](ctx, c, `
 SELECT json_build_object('order_id',e.order_id,'team',t.display_id,'detail',a.detail)
 FROM jsonb_array_elements_text($1::jsonb) k
 JOIN payment_audit_logs a ON a.order_id=k.value AND a.action='TEAM_SPRINT_MAKEUP'
 JOIN recharge_entries e ON e.order_id=k.value::bigint
 JOIN recharge_teams t ON t.code=e.team_code
 JOIN recharge_rewards r ON r.order_id=e.order_id AND r.slot=0 AND r.credited_at IS NOT NULL
 WHERE ($2::bigint=0 OR e.user_id=$2) AND t.state='won'`, string(ids), userID)
	if err != nil || len(events) == 0 {
		return nil, err
	}
	type match struct {
		Order int64  `json:"order_id"`
		ID    int64  `json:"adjustment_id"`
		Cents int64  `json:"bonus_cents"`
		Team  string `json:"team"`
	}
	verified := make([]match, 0, len(events))
	for _, event := range events {
		var m match
		if json.Unmarshal([]byte(event.Detail), &m) != nil || m.ID <= 0 || m.Cents <= 0 || m.Team != event.Team {
			continue
		}
		m.Order = event.Order
		verified = append(verified, m)
	}
	if len(verified) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(verified)
	if err != nil {
		return nil, err
	}
	credits, err := campaignJSON[postedTeamCredit](ctx, c, `
 WITH checks AS (
   SELECT DISTINCT x.adjustment_id,x.order_id,x.team,x.bonus_cents,d.used_at
   FROM jsonb_to_recordset($1::jsonb) x(order_id bigint,adjustment_id bigint,team text,bonus_cents bigint)
   JOIN recharge_entries e ON e.order_id=x.order_id
   JOIN redeem_codes d ON d.id=x.adjustment_id AND d.used_by=e.user_id AND d.value*100=x.bonus_cents
   WHERE d.type='admin_balance' AND d.status='used' AND d.used_at IS NOT NULL AND ($2::bigint=0 OR e.user_id=$2)
 )
 SELECT json_build_object('order_id',order_id,'team',team,'cents',sum(bonus_cents),'at',max(used_at))
 FROM checks WHERE adjustment_id IN (SELECT adjustment_id FROM checks GROUP BY adjustment_id HAVING count(*)=1)
 GROUP BY order_id,team`, string(raw), userID)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]postedTeamCredit, len(credits))
	for _, credit := range credits {
		out[credit.Order] = credit
	}
	return out, nil
}

// Add fields only to the relevant records on the requested page. Neither
// customer nor admin responses need the operator, audit details, or balances.
func attachTeamCredits(ctx context.Context, c *dbent.Client, rows []json.RawMessage, userID int64, mine []RechargeTeamView) error {
	type record struct {
		Order    int64 `json:"order_id"`
		Slot     int   `json:"slot"`
		Credited bool  `json:"credited"`
	}
	// Keep the page as raw JSON so integer IDs and money never pass through
	// a floating point codec. Decode each affected group only once.
	type group struct {
		State   string `json:"state"`
		Members []struct {
			Order int64 `json:"order_id"`
		} `json:"members"`
	}
	index := make([][]int64, len(rows))
	var ids []int64
	for i, raw := range rows {
		if userID > 0 {
			var r record
			if err := json.Unmarshal(raw, &r); err != nil {
				return err
			}
			if r.Slot == 0 && r.Credited {
				index[i] = []int64{r.Order}
			}
		} else {
			var g group
			if err := json.Unmarshal(raw, &g); err != nil {
				return err
			}
			if g.State == "won" {
				for _, m := range g.Members {
					index[i] = append(index[i], m.Order)
				}
			}
		}
		ids = append(ids, index[i]...)
	}
	credits, err := postedTeamCredits(ctx, c, ids, userID)
	if err != nil || len(credits) == 0 {
		return err
	}
	type object = map[string]json.RawMessage
	for i, orders := range index {
		var row object
		var members []object
		for j, id := range orders {
			credit, ok := credits[id]
			if !ok {
				continue
			}
			if row == nil {
				if err = json.Unmarshal(rows[i], &row); err != nil {
					return err
				}
				if userID == 0 {
					if err = json.Unmarshal(row["members"], &members); err != nil {
						return err
					}
				}
			}
			dest := row
			if userID == 0 {
				dest = members[j]
			} else {
				for k := range mine {
					if mine[k].DisplayID == credit.Team {
						mine[k].Makeup = credit.Cents
					}
				}
			}
			dest["makeup"], err = json.Marshal(credit.Cents)
			if err != nil {
				return err
			}
			dest["makeup_at"], err = json.Marshal(credit.Time)
			if err != nil {
				return err
			}
		}
		if row == nil {
			continue
		}
		if userID == 0 {
			row["members"], err = json.Marshal(members)
			if err != nil {
				return err
			}
		}
		rows[i], err = json.Marshal(row)
		if err != nil {
			return err
		}
	}
	return nil
}
