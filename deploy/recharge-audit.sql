-- psql -X -v ON_ERROR_STOP=1 -f deploy/recharge-audit.sql
-- One consistent, read-only snapshot. No URLs, tokens, emails or IPs in results.
BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY;
SET LOCAL statement_timeout = '30s';
SET LOCAL lock_timeout = '2s';

-- 1. Anomaly counts for order eligibility and group/host prize amounts.
WITH participants AS (
    SELECT e.*, o.order_type, o.status, o.paid_at, o.user_id AS payer,
           t.state AS team_state, t.host_user_id, t.bonus_rate, t.leader_roll,
           (t.price->>'extra')::bigint AS base,
           coalesce((c.rules->>'leader')::boolean,false) AS leader_draw
      FROM recharge_entries e JOIN payment_orders o ON o.id=e.order_id
      JOIN recharge_campaigns c ON c.id=e.campaign_id
      LEFT JOIN recharge_teams t ON t.code=e.team_code
), discrepancies AS (
    SELECT campaign_id, order_id, 'ineligible_counted_order' AS problem FROM participants
     WHERE state='counted' AND (payer<>user_id OR order_type<>'balance'
        OR status<>'COMPLETED' OR paid_at IS NULL OR paid_at>hold_until)
    UNION ALL
    SELECT campaign_id, order_id, 'paid_reservation_pending_10m' FROM participants
     WHERE state='reserved' AND paid_at<=hold_until AND paid_at < now()-interval '10 minutes'
    UNION ALL
    SELECT campaign_id, order_id, 'released_after_timely_payment' FROM participants
     WHERE state='released' AND paid_at<=hold_until AND status='COMPLETED'
    UNION ALL
    SELECT e.campaign_id, e.order_id, 'missing_or_wrong_member_bonus'
      FROM participants e LEFT JOIN recharge_rewards r ON r.order_id=e.order_id AND r.slot=0
     WHERE e.state='counted' AND e.team_state='won'
       AND (e.bonus_rate NOT IN (10,12,15,20,30) OR e.bonus_rate IS NULL
         OR r.cents IS DISTINCT FROM (e.base*e.bonus_rate+5)/10)
    UNION ALL
    SELECT e.campaign_id, e.order_id, 'missing_or_wrong_host_bonus'
      FROM participants e LEFT JOIN recharge_rewards r ON r.order_id=e.order_id AND r.slot=-1
     WHERE e.state='counted' AND e.team_state='won' AND e.leader_draw AND e.host_user_id=e.user_id
       AND (e.leader_roll IS NULL OR e.leader_roll NOT IN (10,12,15,30)
         OR r.cents IS DISTINCT FROM (e.base*(e.leader_roll-10)+5)/10)
    UNION ALL
    SELECT e.campaign_id,e.order_id,'unexpected_bonus' FROM participants e JOIN recharge_rewards r USING(order_id)
     WHERE e.state<>'counted' OR (r.slot<=0 AND (e.team_state IS DISTINCT FROM 'won'
        OR (r.slot=-1 AND (e.host_user_id<>e.user_id OR NOT e.leader_draw))))
    UNION ALL
    SELECT coalesce(e.draw_campaign_id,e.campaign_id),e.order_id,'draw_slots_mismatch'
      FROM participants e LEFT JOIN recharge_rewards r ON r.order_id=e.order_id AND r.slot>0
     WHERE e.state='counted' GROUP BY e.campaign_id,e.draw_campaign_id,e.order_id,e.draws
    HAVING count(r.slot)<>e.draws OR coalesce(max(r.slot),0)<>e.draws
    UNION ALL
    SELECT CASE WHEN r.slot>0 THEN coalesce(e.draw_campaign_id,e.campaign_id) ELSE e.campaign_id END,
           r.order_id,'credit_pending_10m' FROM recharge_rewards r JOIN participants e USING(order_id)
     WHERE r.credited_at IS NULL AND r.created_at < now()-interval '10 minutes'
)
SELECT problem,campaign_id,count(*) AS rows_to_review,min(order_id) AS sample_order
  FROM discrepancies GROUP BY 1,2 ORDER BY 1,2;

-- 2. Stock conservation, including zero-value tickets and orders that later used a group card.
WITH stock AS (
    SELECT id AS campaign_id,(p->>'cents')::bigint AS cents,(p->>'count')::int AS delta
      FROM recharge_campaigns, LATERAL jsonb_array_elements(rules->'prizes') p WHERE rules->>'kind'='draw'
    UNION ALL
    SELECT id,(p->>'cents')::bigint,-(p->>'count')::int
      FROM recharge_campaigns, LATERAL jsonb_array_elements(remaining) p WHERE rules->>'kind'='draw'
    UNION ALL
    SELECT coalesce(e.draw_campaign_id,e.campaign_id),r.cents,-1
      FROM recharge_rewards r JOIN recharge_entries e USING(order_id) WHERE r.slot>0
)
SELECT campaign_id,cents,sum(delta) AS stock_difference FROM stock
 GROUP BY campaign_id,cents HAVING sum(delta)<>0;

-- 3. Group capacity, card owner and assignment integrity.
SELECT t.campaign_id, t.display_id, t.state, count(*) FILTER(WHERE e.state='counted') AS confirmed,
       count(*) FILTER(WHERE e.state='reserved') AS held
  FROM recharge_teams t JOIN recharge_campaigns c ON c.id=t.campaign_id
  LEFT JOIN recharge_entries e ON e.team_code=t.code AND e.state<>'released'
 GROUP BY t.code, c.id
HAVING count(e.order_id)>(c.rules->>'size')::int
    OR (t.state='won' AND count(*) FILTER(WHERE e.state='counted')<>(c.rules->>'size')::int)
    OR (t.state IN ('won','open') AND count(*) FILTER(WHERE e.state='counted' AND e.user_id=t.host_user_id)<>1);

SELECT k.campaign_id,k.order_id,k.state FROM recharge_cards k
  JOIN payment_orders o ON k.order_id=o.id LEFT JOIN recharge_teams t ON k.team_code=t.code
  LEFT JOIN recharge_entries e ON k.order_id=e.order_id
 WHERE k.state IN ('used','ready') AND (o.user_id<>k.user_id OR o.order_type<>'balance'
    OR o.status<>'COMPLETED' OR o.paid_at IS NULL OR o.paid_at>k.hold_until
    OR (k.state='used' AND (t.host_user_id IS DISTINCT FROM k.user_id OR t.campaign_id<>k.campaign_id
       OR e.team_code IS DISTINCT FROM k.team_code OR e.state IS DISTINCT FROM 'counted')));

-- 4. Referral drift, repeat accrual and credit assigned to the wrong pair.
SELECT i.invitee_id, i.inviter_id, a.inviter_id AS current_inviter
  FROM recharge_permanent_invites i JOIN recharge_team_links l ON l.token=i.token
  LEFT JOIN user_affiliates a ON a.user_id=i.invitee_id
 WHERE i.inviter_id<>l.user_id OR a.inviter_id IS DISTINCT FROM i.inviter_id OR l.short_url IS NULL
    OR NOT EXISTS (SELECT FROM recharge_entries e WHERE e.team_code=l.team_code AND e.user_id=i.inviter_id AND e.state='counted');

SELECT l.source_order_id,count(*) AS entries,sum(l.amount) AS amount
  FROM user_affiliate_ledger l JOIN payment_orders o ON o.id=l.source_order_id
  LEFT JOIN recharge_permanent_invites i ON i.invitee_id=o.user_id
 WHERE l.action='accrue' AND (i.invitee_id IS NOT NULL OR EXISTS (SELECT FROM recharge_entries e WHERE e.order_id=o.id))
 GROUP BY l.source_order_id
HAVING count(*)>1 OR bool_or(o.paid_at IS NULL OR l.source_user_id IS DISTINCT FROM o.user_id
       OR (i.inviter_id IS NOT NULL AND l.user_id<>i.inviter_id));

-- 5. Review signals only. Shared NAT or a household can produce these results.
-- Inspect receipts in the payment system. Do not automatically block or debit.
SELECT t.campaign_id,t.display_id,count(DISTINCT e.user_id) AS members,
       count(DISTINCT o.client_ip) AS distinct_ips,
       count(*) FILTER(WHERE i.inviter_id=t.host_user_id) AS invited_by_host
  FROM recharge_teams t JOIN recharge_entries e ON t.code=e.team_code AND e.state='counted'
  JOIN payment_orders o ON o.id=e.order_id
  LEFT JOIN recharge_permanent_invites i ON i.invitee_id=e.user_id
 WHERE t.state='won' AND t.won_at>=now()-interval '7 days'
 GROUP BY t.code
HAVING count(DISTINCT e.user_id)>=3 AND count(DISTINCT o.client_ip)=1 AND min(o.client_ip)<>'';

SELECT min(o.id) AS first_order, max(o.id) AS last_order, count(*) AS same_trade
  FROM payment_orders o
 WHERE o.status='COMPLETED' AND o.payment_trade_no<>'' AND o.provider_instance_id IS NOT NULL
   AND o.paid_at>=now()-interval '7 days'
 GROUP BY o.provider_instance_id,o.payment_trade_no
HAVING count(*)>1 AND bool_or(EXISTS (SELECT FROM recharge_entries e WHERE e.order_id=o.id));
COMMIT;
