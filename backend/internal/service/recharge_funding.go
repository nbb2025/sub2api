package service

// Keep the original orders, settled entries and ledger immutable. Only a
// successful full refund cancels an unpaid award or frees a seat. A provisional
// refund retains the reservation and cannot initiate a new benefit. A pending
// refund that was explicitly declined needs proof that its deduction was
// returned in the same transaction, for this exact attempt.
// A user request has not debited the principal. Keep it in the paid
// roster without releasing the applicant's own unsettled benefits.
const rechargeOrders = `(SELECT q.*, (q.funded AND q.status<>'REFUND_REQUESTED') AS eligible FROM
    (SELECT p.id,p.user_id,p.status,p.order_type,p.paid_at,
    (p.status='REFUNDED' AND p.refund_at IS NOT NULL AND p.refund_amount>=p.amount AND p.amount>0) AS refunded,
    (p.order_type='balance' AND p.paid_at IS NOT NULL AND p.refund_at IS NULL
      AND NOT EXISTS (SELECT FROM payment_audit_logs a WHERE a.order_id=p.id::text
          AND a.action IN ('REFUND_SUCCESS','REFUND_ROLLBACK_FAILED','REFUND_RESULT_UNKNOWN'))
      AND ((p.status IN ('COMPLETED','REFUND_REQUESTED') AND p.failed_at IS NULL)
        OR (p.status IN ('COMPLETED','REFUND_REQUESTED','REFUND_FAILED') AND p.failed_at IS NOT NULL
          AND EXISTS (SELECT FROM payment_audit_logs a WHERE a.order_id=p.id::text
            AND a.created_at=p.failed_at AND (
               a.action IN ('REFUND_DECLINED_RESTORED','REFUND_DECLINED_NO_DEBIT')
               OR EXISTS (SELECT
                   FROM payment_audit_logs prior WHERE prior.order_id=a.order_id AND prior.id<a.id
                     AND prior.action ~ '^REFUND_DECLINED_(RESTORED|NO_DEBIT)(:[1-9][0-9]{0,18})?$'
                     AND a.action=split_part(prior.action,':',1)||':'||prior.id::text)))))) AS funded
    FROM payment_orders p) q)`

// A posted group reward (slot zero) identifies a member at settlement.
// Preserve that roster even if the order is refunded later. A host who
// left before settlement must not reappear when the remaining members win.
const rechargeSeats = `(SELECT e.*,o.paid_at,o.funded,o.eligible FROM recharge_entries e JOIN ` + rechargeOrders + ` o
    ON o.id=e.order_id AND o.user_id=e.user_id WHERE NOT o.refunded OR
    EXISTS (SELECT FROM recharge_rewards r WHERE r.order_id=e.order_id AND r.slot=0))`

// Keep provisional seats reserved. A final payment decision may arrive
// after the original group deadline. Reconsider a full roster under the
// campaign lock without reopening it to new participants.
// Settlement is asynchronous. An on-time payment already fixes the bonus
// window, even if the last balance credit or a refund decision is pending.
// Use only with rechargeSeats: a completed full refund frees the seat.
const rechargeTimelySeat = `(e.state='counted' OR (e.state='reserved' AND e.paid_at<=e.hold_until))`

// Keep the admin summaries and the team list on the same boundary, also
// when a worker finishes after the original group deadline.
const rechargeSettlingTeam = `(CASE WHEN t.state IN ('open','opening') THEN
    (SELECT count(*) FROM ` + rechargeSeats + ` e WHERE e.team_code=t.code AND ` + rechargeTimelySeat + `)
      >= CASE WHEN t.state='opening' THEN 1 ELSE (c.rules->>'size')::int END
    ELSE false END)`

const rechargeSeatFunded = `e.funded`
const rechargeReadyTeam = `(SELECT count(*) FROM ` + rechargeSeats + ` e
    WHERE e.team_code=t.code AND e.state='counted' AND ` + rechargeSeatFunded + `)=(c.rules->>'size')::int`
const rechargeUnderfilledTeam = `(SELECT count(*) FROM ` + rechargeSeats + ` e
    WHERE e.team_code=t.code AND e.state='counted')<(c.rules->>'size')::int`

// A timely paid opening can still start when a delayed worker runs.
// Only let an expired open team stop blocking another participation.
const rechargeActiveSeat = `e.state='reserved' OR t.state='opening' OR (t.state='open' AND t.expires_at>now())`
