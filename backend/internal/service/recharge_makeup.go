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
	Order    int64     `json:"order_id"`
	Team     string    `json:"team"`
	Cents    int64     `json:"cents"`
	Time     time.Time `json:"at"`
	Conflict bool      `json:"conflict"`
}

func postedTeamCredits(ctx context.Context, c *dbent.Client, orders []int64, userID int64, mine []RechargeTeamView) (map[int64]postedTeamCredit, error) {
	// The latest rewards and the user's teams have independent limits. An
	// older team may still be visible after all its rewards have paged out.
	teams := make([]string, 0, len(mine))
	if userID > 0 {
		for _, team := range mine {
			if team.State == "won" {
				teams = append(teams, team.Code)
			}
		}
	}
	if len(orders) == 0 && len(teams) == 0 {
		return nil, nil
	}
	ids, err := json.Marshal(map[string]any{"orders": orders, "teams": teams})
	if err != nil {
		return nil, err
	}
	type audit struct {
		Order    int64  `json:"order_id"`
		Team     string `json:"team"`
		Detail   string `json:"detail"`
		Selected bool   `json:"selected"`
	}
	// A valid adjustment can only match the same recipient. Check other
	// credited team orders for those recipients before applying the page
	// filter. Keep parsing audit detail in Go to tolerate malformed history.
	events, err := campaignJSON[audit](ctx, c, `
 WITH requested AS (
    SELECT value::bigint AS order_id FROM jsonb_array_elements_text(nullif($1::jsonb->'orders','null'::jsonb))
    UNION
    SELECT e.order_id FROM jsonb_array_elements_text($1::jsonb->'teams') k
    JOIN recharge_entries e ON e.team_code=k.value AND e.user_id=$2 AND e.state='counted'
    WHERE $2::bigint>0
 ), recipients AS (
    SELECT DISTINCT e.user_id FROM requested q
    JOIN recharge_entries e ON e.order_id=q.order_id
    JOIN payment_audit_logs a ON a.order_id=q.order_id::text AND a.action='TEAM_SPRINT_MAKEUP'
    WHERE $2::bigint=0 OR e.user_id=$2
 )
 SELECT json_build_object('order_id',e.order_id,'team',t.display_id,'detail',a.detail,'selected',q.order_id IS NOT NULL)
 FROM recipients u
 JOIN recharge_entries e ON e.user_id=u.user_id AND e.team_code IS NOT NULL AND e.state='counted'
 JOIN payment_audit_logs a ON a.order_id=e.order_id::text AND a.action='TEAM_SPRINT_MAKEUP'
 JOIN recharge_teams t ON t.code=e.team_code AND t.state='won'
 JOIN recharge_rewards r ON r.order_id=e.order_id AND r.slot=0 AND r.credited_at IS NOT NULL
 LEFT JOIN requested q ON q.order_id=e.order_id`, string(ids), userID)
	if err != nil || len(events) == 0 {
		return nil, err
	}
	type match struct {
		Order    int64  `json:"order_id"`
		ID       int64  `json:"adjustment_id"`
		Cents    int64  `json:"bonus_cents"`
		Team     string `json:"team"`
		Selected bool   `json:"selected"`
	}
	verified := make([]match, 0, len(events))
	for _, event := range events {
		var m match
		if json.Unmarshal([]byte(event.Detail), &m) != nil || m.ID <= 0 || m.Cents <= 0 || m.Team != event.Team {
			continue
		}
		m.Order = event.Order
		m.Selected = event.Selected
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
   SELECT DISTINCT x.adjustment_id,x.order_id,x.team,x.bonus_cents,d.used_at,x.selected
   FROM jsonb_to_recordset($1::jsonb) x(order_id bigint,adjustment_id bigint,team text,bonus_cents bigint,selected boolean)
   JOIN recharge_entries e ON e.order_id=x.order_id
   JOIN redeem_codes d ON d.id=x.adjustment_id AND d.used_by=e.user_id AND d.value*100=x.bonus_cents
   WHERE d.type='admin_balance' AND d.status='used' AND d.used_at IS NOT NULL AND ($2::bigint=0 OR e.user_id=$2)
 ), counted AS (
   SELECT *,count(*) OVER (PARTITION BY adjustment_id) AS uses FROM checks
 )
 SELECT json_build_object('order_id',order_id,'team',team,'cents',coalesce(sum(bonus_cents) FILTER (WHERE uses=1),0),
   'at',max(used_at) FILTER (WHERE uses=1),'conflict',bool_or(uses>1))
 FROM counted WHERE selected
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
	return projectTeamCredits(ctx, c, rows, userID, mine, userID == 0)
}

// Admin history has one reward per row. The team management page has
// member arrays. Both must use the same verified balance adjustments.
func projectTeamCredits(ctx context.Context, c *dbent.Client, rows []json.RawMessage, userID int64, mine []RechargeTeamView, teamPage bool) error {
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
		if !teamPage {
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
	credits, err := postedTeamCredits(ctx, c, ids, userID, mine)
	if err != nil {
		return err
	}
	if userID > 0 {
		byTeam := make(map[string]int64, len(credits))
		for _, credit := range credits {
			byTeam[credit.Team] += credit.Cents
		}
		for i := range mine {
			mine[i].Makeup = byTeam[mine[i].DisplayID]
		}
	}
	type object = map[string]json.RawMessage
	for i, orders := range index {
		var row object
		var members []object
		for j, id := range orders {
			credit, ok := credits[id]
			if !ok || (userID > 0 && credit.Cents == 0) {
				continue
			}
			if row == nil {
				if err = json.Unmarshal(rows[i], &row); err != nil {
					return err
				}
				if teamPage {
					if err = json.Unmarshal(row["members"], &members); err != nil {
						return err
					}
				}
			}
			dest := row
			if teamPage {
				dest = members[j]
			}
			if userID == 0 && credit.Conflict {
				dest["makeup_conflict"] = json.RawMessage("true")
			}
			if credit.Cents == 0 {
				continue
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
		if teamPage {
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
