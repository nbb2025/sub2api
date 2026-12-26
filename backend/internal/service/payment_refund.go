package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentauditlog"
	"github.com/Wei-Shaw/sub2api/ent/paymentorder"
	"github.com/Wei-Shaw/sub2api/ent/paymentproviderinstance"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/Wei-Shaw/sub2api/internal/payment/provider"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/servertiming"
)

// --- Refund Flow ---

var createPaymentProviderFromInstance = provider.CreateProvider

// getOrderProviderInstance looks up the provider instance that processed this order.
// For legacy orders without provider_instance_id, it resolves only when the
// historical instance is uniquely identifiable from the stored order fields.
func (s *PaymentService) getOrderProviderInstance(ctx context.Context, o *dbent.PaymentOrder) (*dbent.PaymentProviderInstance, error) {
	if s == nil || s.entClient == nil || o == nil {
		return nil, nil
	}

	if snapshot := psOrderProviderSnapshot(o); snapshot != nil {
		return s.resolveSnapshotOrderProviderInstance(ctx, o, snapshot)
	}

	instIDStr := strings.TrimSpace(psStringValue(o.ProviderInstanceID))
	if instIDStr == "" {
		return s.resolveUniqueLegacyOrderProviderInstance(ctx, o)
	}

	instID, err := strconv.ParseInt(instIDStr, 10, 64)
	if err != nil {
		return nil, nil
	}
	return s.entClient.PaymentProviderInstance.Get(ctx, instID)
}

// getRefundOrderProviderInstance resolves the provider instance for refund paths.
// Refunds must be pinned to an explicit historical binding, so legacy
// "best-effort" provider guessing is intentionally not allowed here.
func (s *PaymentService) getRefundOrderProviderInstance(ctx context.Context, o *dbent.PaymentOrder) (*dbent.PaymentProviderInstance, error) {
	if s == nil || s.entClient == nil || o == nil {
		return nil, nil
	}

	if snapshot := psOrderProviderSnapshot(o); snapshot != nil {
		return s.resolveSnapshotOrderProviderInstance(ctx, o, snapshot)
	}

	instIDStr := strings.TrimSpace(psStringValue(o.ProviderInstanceID))
	if instIDStr == "" {
		return nil, nil
	}

	instID, err := strconv.ParseInt(instIDStr, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("order %d refund provider instance id is invalid: %s", o.ID, instIDStr)
	}
	inst, err := s.entClient.PaymentProviderInstance.Get(ctx, instID)
	if err != nil {
		if dbent.IsNotFound(err) {
			return nil, fmt.Errorf("order %d refund provider instance %s is missing", o.ID, instIDStr)
		}
		return nil, err
	}
	return inst, nil
}

func (s *PaymentService) resolveUniqueLegacyOrderProviderInstance(ctx context.Context, o *dbent.PaymentOrder) (*dbent.PaymentProviderInstance, error) {
	paymentType := payment.GetBasePaymentType(strings.TrimSpace(o.PaymentType))
	providerKey := strings.TrimSpace(psStringValue(o.ProviderKey))
	if providerKey != "" {
		instances, err := s.entClient.PaymentProviderInstance.Query().
			Where(paymentproviderinstance.ProviderKeyEQ(providerKey)).
			All(ctx)
		if err != nil {
			return nil, err
		}
		matched := psFilterLegacyOrderProviderInstances(paymentType, instances)
		if len(matched) == 1 {
			return matched[0], nil
		}
		return nil, nil
	}

	if paymentType == "" {
		return nil, nil
	}

	instances, err := s.entClient.PaymentProviderInstance.Query().
		All(ctx)
	if err != nil {
		return nil, err
	}

	matched := psFilterLegacyOrderProviderInstances(paymentType, instances)
	if len(matched) == 1 {
		return matched[0], nil
	}
	return nil, nil
}

func psFilterLegacyOrderProviderInstances(orderPaymentType string, instances []*dbent.PaymentProviderInstance) []*dbent.PaymentProviderInstance {
	if len(instances) == 0 {
		return nil
	}
	if strings.TrimSpace(orderPaymentType) == "" {
		return instances
	}
	var matched []*dbent.PaymentProviderInstance
	for _, inst := range instances {
		if psLegacyOrderMatchesInstance(orderPaymentType, inst) {
			matched = append(matched, inst)
		}
	}
	return matched
}

func psLegacyOrderMatchesInstance(orderPaymentType string, inst *dbent.PaymentProviderInstance) bool {
	if inst == nil {
		return false
	}

	baseType := payment.GetBasePaymentType(strings.TrimSpace(orderPaymentType))
	instanceProviderKey := strings.TrimSpace(inst.ProviderKey)
	if baseType == "" {
		return false
	}

	if baseType == payment.TypeStripe {
		return instanceProviderKey == payment.TypeStripe
	}
	if instanceProviderKey == payment.TypeStripe {
		return false
	}
	if instanceProviderKey == baseType {
		return true
	}
	return payment.InstanceSupportsType(inst.SupportedTypes, baseType)
}

func (s *PaymentService) RequestRefund(ctx context.Context, oid, uid int64, reason string) error {
	o, err := s.validateRefundRequest(ctx, oid, uid)
	if err != nil {
		return err
	}
	u, err := s.userRepo.GetByID(ctx, o.UserID)
	if err != nil {
		return fmt.Errorf("get user: %w", err)
	}
	if u.Balance < o.Amount {
		return infraerrors.BadRequest("BALANCE_NOT_ENOUGH", "refund amount exceeds balance")
	}
	nr := strings.TrimSpace(reason)
	now := time.Now()
	by := fmt.Sprintf("%d", uid)
	c, err := s.entClient.PaymentOrder.Update().Where(paymentorder.IDEQ(oid), paymentorder.UserIDEQ(uid), paymentorder.StatusEQ(OrderStatusCompleted), paymentorder.OrderTypeEQ(payment.OrderTypeBalance)).SetStatus(OrderStatusRefundRequested).SetRefundRequestedAt(now).SetRefundRequestReason(nr).SetRefundRequestedBy(by).SetRefundAmount(o.Amount).Save(ctx)
	if err != nil {
		return fmt.Errorf("update: %w", err)
	}
	if c == 0 {
		return infraerrors.Conflict("CONFLICT", "order status changed")
	}
	s.writeAuditLog(ctx, oid, "REFUND_REQUESTED", fmt.Sprintf("user:%d", uid), map[string]any{"amount": o.Amount, "reason": nr})
	return nil
}

func (s *PaymentService) validateRefundRequest(ctx context.Context, oid, uid int64) (*dbent.PaymentOrder, error) {
	o, err := s.entClient.PaymentOrder.Get(ctx, oid)
	if err != nil {
		return nil, infraerrors.NotFound("NOT_FOUND", "order not found")
	}
	if o.UserID != uid {
		return nil, infraerrors.Forbidden("FORBIDDEN", "no permission")
	}
	if o.OrderType != payment.OrderTypeBalance {
		return nil, infraerrors.BadRequest("INVALID_ORDER_TYPE", "only balance orders can request refund")
	}
	if o.Status != OrderStatusCompleted {
		return nil, infraerrors.BadRequest("INVALID_STATUS", "only completed orders can request refund")
	}
	// Check provider instance allows user refund
	inst, err := s.getRefundOrderProviderInstance(ctx, o)
	if err != nil || inst == nil {
		return nil, infraerrors.Forbidden("USER_REFUND_DISABLED", "refund is not available for this order")
	}
	if !inst.AllowUserRefund {
		return nil, infraerrors.Forbidden("USER_REFUND_DISABLED", "user refund is not enabled for this provider")
	}
	return o, nil
}

func (s *PaymentService) PrepareRefund(ctx context.Context, oid int64, amt float64, reason string, force, deduct bool) (*RefundPlan, *RefundResult, error) {
	return s.PrepareReviewedRefund(ctx, oid, amt, reason, force, deduct, "")
}

// PrepareReviewedRefund keeps the administrator's acknowledgment separate from
// force. The receipt is checked and consumed only when the order is claimed.
func (s *PaymentService) PrepareReviewedRefund(ctx context.Context, oid int64, amt float64, reason string, force, deduct bool, reviewedFailureID string) (*RefundPlan, *RefundResult, error) {
	o, err := s.entClient.PaymentOrder.Get(ctx, oid)
	if err != nil {
		return nil, nil, infraerrors.NotFound("NOT_FOUND", "order not found")
	}
	// REFUND_PENDING 只能通过 QueryAndFinalizeRefund 收敛：重新发起会重复扣减并向网关重复退款。
	ok := []string{OrderStatusCompleted, OrderStatusRefundRequested, OrderStatusRefundFailed}
	if !psSliceContains(ok, o.Status) {
		return nil, nil, infraerrors.BadRequest("INVALID_STATUS", "order status does not allow refund")
	}
	// Check provider instance allows admin refund
	inst, instErr := s.getRefundOrderProviderInstance(ctx, o)
	if instErr != nil {
		slog.Warn("refund: provider instance lookup failed", "orderID", oid, "error", instErr)
		return nil, nil, infraerrors.InternalServer("PROVIDER_LOOKUP_FAILED", "failed to look up payment provider for this order")
	}
	if inst == nil {
		// Legacy order without provider_instance_id — block refund
		return nil, nil, infraerrors.Forbidden("REFUND_DISABLED", "refund is not available for this order")
	}
	if !inst.RefundEnabled {
		return nil, nil, infraerrors.Forbidden("REFUND_DISABLED", "refund is not enabled for this provider")
	}
	if math.IsNaN(amt) || math.IsInf(amt, 0) {
		return nil, nil, infraerrors.BadRequest("INVALID_AMOUNT", "invalid refund amount")
	}
	if amt <= 0 {
		amt = o.Amount
	}
	orderCurrency := PaymentOrderCurrency(o)
	if paymentAmountExceedsByMoreThanTolerance(amt, o.Amount, orderCurrency) {
		return nil, nil, infraerrors.BadRequest("REFUND_AMOUNT_EXCEEDED", "refund amount exceeds recharge")
	}
	ga := calculateGatewayRefundAmount(o.Amount, o.PayAmount, amt, orderCurrency)
	rr := strings.TrimSpace(reason)
	if rr == "" && o.RefundRequestReason != nil {
		rr = *o.RefundRequestReason
	}
	if rr == "" {
		rr = fmt.Sprintf("refund order:%d", o.ID)
	}
	p := &RefundPlan{OrderID: oid, Order: o, RefundAmount: amt, GatewayAmount: ga, Reason: rr, Force: force, DeductBalance: deduct, DeductionType: payment.DeductionTypeNone}
	if reviewedFailureID != "" && o.OrderType != payment.OrderTypeBalance {
		return nil, nil, refundReviewRequired()
	}
	p.reviewedFailureID = reviewedFailureID
	if deduct {
		if er := s.prepDeduct(ctx, o, p, force); er != nil {
			// A legacy review must be shown before a separate balance override.
			// This read-only check never consumes the acknowledgment.
			if o.OrderType == payment.OrderTypeBalance {
				if _, warning, err := balanceRefundEvidence(ctx, s.entClient, p); err != nil || warning != nil {
					return nil, warning, err
				}
			}
			return nil, er, nil
		}
	}
	return p, nil, nil
}

func (s *PaymentService) prepDeduct(ctx context.Context, o *dbent.PaymentOrder, p *RefundPlan, force bool) *RefundResult {
	if o.OrderType == payment.OrderTypeSubscription {
		p.DeductionType = payment.DeductionTypeSubscription
		if o.SubscriptionGroupID != nil && o.SubscriptionDays != nil {
			p.SubDaysToDeduct = *o.SubscriptionDays
			sub, err := s.subscriptionSvc.GetActiveSubscription(ctx, o.UserID, *o.SubscriptionGroupID)
			if err == nil && sub != nil {
				p.SubscriptionID = sub.ID
			} else if !force {
				return &RefundResult{Success: false, Warning: "cannot find active subscription for deduction, use force", RequireForce: true}
			}
		}
		return nil
	}
	u, err := s.userRepo.GetByID(ctx, o.UserID)
	if err != nil {
		if !force {
			return &RefundResult{Success: false, Warning: "cannot fetch user balance, use force", RequireForce: true}
		}
		return nil
	}
	p.DeductionType = payment.DeductionTypeBalance
	if u.Balance < p.RefundAmount && !force {
		return &RefundResult{Success: false, Warning: "user balance is insufficient for deduction, use force", RequireForce: true}
	}
	p.BalanceToDeduct = math.Max(0, math.Min(p.RefundAmount, u.Balance))
	return nil
}

type availableBalanceDeductor interface {
	DeductAvailableBalance(ctx context.Context, id int64, amount float64) (float64, error)
}

func (s *PaymentService) deductAvailableBalance(ctx context.Context, userID int64, amount float64) (float64, error) {
	repo, ok := s.userRepo.(availableBalanceDeductor)
	if !ok {
		return 0, errors.New("user repository does not support available balance deduction")
	}
	return repo.DeductAvailableBalance(ctx, userID, amount)
}

// invalidateRefundBalanceCache 退款扣减或归还余额后失效计费缓存，否则网关在缓存 TTL 内仍按旧余额放行。
func (s *PaymentService) invalidateRefundBalanceCache(ctx context.Context, userID int64) {
	if s.redeemService == nil {
		return
	}
	s.redeemService.invalidateRedeemCaches(ctx, userID, &RedeemCode{Type: RedeemTypeBalance})
}

const refundReviewCode = "REFUND_REVIEW_REQUIRED"
const refundReviewMessage = "Refund evidence is incomplete or does not match this request. Verify the provider result, amount and local balance before any further refund. Do not retry automatically."

func refundReviewRequired() error {
	return infraerrors.Conflict(refundReviewCode, refundReviewMessage)
}

// Claim and inspect this order in one transaction. A failed audit read must
// never be treated as permission to deduct the same money again.
func (s *PaymentService) claimRefund(ctx context.Context, p *RefundPlan) (bool, *RefundResult, error) {
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return false, nil, fmt.Errorf("begin refund claim: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	claim := tx.PaymentOrder.UpdateOneID(p.OrderID).Where(
		paymentorder.StatusIn(OrderStatusCompleted, OrderStatusRefundRequested, OrderStatusRefundFailed))
	if p.Order.OrderType == payment.OrderTypeBalance {
		claim.Where(paymentorder.StatusEQ(p.Order.Status))
	}
	if p.reviewedFailureID != "" {
		if p.OrderID != p.Order.ID || p.Order.OrderType != payment.OrderTypeBalance {
			return false, nil, refundReviewRequired()
		}
		// SQLite may round-trip the same instant with another time-zone
		// spelling. Compare instants, while PostgreSQL locks the original row.
		q := tx.PaymentOrder.Query().Where(paymentorder.IDEQ(p.OrderID))
		if paymentAuditDialect(s.entClient) == dialect.Postgres {
			q.ForUpdate()
		}
		current, readErr := q.Only(ctx)
		if readErr != nil {
			return false, nil, refundReviewRequired()
		}
		if !current.UpdatedAt.Equal(p.Order.UpdatedAt) {
			return false, nil, infraerrors.Conflict("CONFLICT", "order status changed")
		}
	}
	locked, err := claim.SetStatus(OrderStatusRefunding).Select(paymentorder.FieldFailedAt).Save(ctx)
	if dbent.IsNotFound(err) {
		return false, nil, infraerrors.Conflict("CONFLICT", "order status changed")
	}
	if err != nil {
		return false, nil, fmt.Errorf("lock: %w", err)
	}
	var held float64
	if p.Order.OrderType == payment.OrderTypeBalance {
		// A prepared plan can become stale even if the visible status returned to COMPLETED.
		if (locked.FailedAt == nil) != (p.Order.FailedAt == nil) || (locked.FailedAt != nil && !locked.FailedAt.Equal(*p.Order.FailedAt)) {
			return false, nil, infraerrors.Conflict("CONFLICT", "order status changed")
		}
		var warning *RefundResult
		held, warning, err = balanceRefundEvidence(ctx, tx.Client(), p)
		if err != nil || warning != nil {
			return false, warning, err
		}
		if id := p.reviewedFailureID; id != "" {
			// Keep the decision and the claim atomic. A replay of the same
			// receipt must not authorize another debit after a local rollback.
			if err = createPaymentAuditLogTx(ctx, tx.Client(), p.OrderID, legacyReviewPrefix+id, map[string]any{
				"reviewedFailureID": id, "refundAmount": p.RefundAmount, "deductBalance": p.DeductBalance, "force": p.Force,
			}); err != nil {
				slog.Error("legacy refund review unavailable", "orderID", p.OrderID, "error", err)
				return false, nil, refundReviewRequired()
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return false, nil, err
	}
	p.carriedBalance = held
	return held > 0, nil, nil
}

const (
	gatewayFailure     = "REFUND_GATEWAY_FAILED"
	legacyReviewPrefix = "REFUND_LEGACY_REVIEWED:"
)

// Read in receipt order, including all stronger safety signals. Never
// authorize a debit from a preflight read outside the claim transaction.
func balanceRefundEvidence(ctx context.Context, client *dbent.Client, p *RefundPlan) (float64, *RefundResult, error) {
	audits, e := client.PaymentAuditLog.Query().Where(paymentauditlog.OrderIDEQ(strconv.FormatInt(p.OrderID, 10)),
		paymentauditlog.Or(
			paymentauditlog.ActionIn("REFUND_ROLLBACK_FAILED", "REFUND_RESULT_UNKNOWN", "REFUND_DECLINED_RESTORED", "REFUND_DECLINED_NO_DEBIT", "REFUND_SUCCESS", gatewayFailure),
			paymentauditlog.ActionHasPrefix(gatewayFailure+":"),
			paymentauditlog.ActionHasPrefix("REFUND_DECLINED_RESTORED:"),
			paymentauditlog.ActionHasPrefix("REFUND_DECLINED_NO_DEBIT:"),
			paymentauditlog.ActionHasPrefix(legacyReviewPrefix),
		)).Order(paymentauditlog.ByID(sql.OrderAsc())).
		Select(paymentauditlog.FieldID, paymentauditlog.FieldAction, paymentauditlog.FieldCreatedAt, paymentauditlog.FieldDetail).All(ctx)
	if e != nil {
		slog.Error("refund evidence unavailable", "orderID", p.OrderID, "error", e)
		return 0, nil, refundReviewRequired()
	}
	var held float64
	var legacyID string
	restored := false
	proofIDs := map[string]int64{}
	for _, a := range audits {
		base, _, _ := strings.Cut(a.Action, ":")
		switch {
		case a.Action == gatewayFailure || strings.HasPrefix(a.Action, gatewayFailure+":"):
			p.previousGatewayFailure = a.ID
			var outcome struct {
				NotApplied *bool `json:"refundNotApplied"`
			}
			if json.Unmarshal([]byte(a.Detail), &outcome) != nil || outcome.NotApplied == nil {
				// Old records only stored a free-form detail, shared by a proved
				// decline and a timeout. Neither the text nor force is evidence.
				legacyID = strconv.FormatInt(a.ID, 10)
			} else if !*outcome.NotApplied {
				return 0, nil, refundReviewRequired()
			}
		case strings.HasPrefix(a.Action, legacyReviewPrefix):
			var review struct {
				ID string `json:"reviewedFailureID"`
			}
			if legacyID == "" || a.Action != legacyReviewPrefix+legacyID || json.Unmarshal([]byte(a.Detail), &review) != nil || review.ID != legacyID {
				return 0, nil, refundReviewRequired()
			}
			legacyID = ""
		case a.Action == "REFUND_ROLLBACK_FAILED":
			// Legacy holds alone cannot prove that the gateway rejected
			// the refund. Never interpret its free-form error message.
			var detail struct {
				RefundNotApplied bool    `json:"refundNotApplied"`
				RefundAmount     float64 `json:"refundAmount"`
				BalanceDeducted  float64 `json:"balanceDeducted"`
			}
			// A forced refund may have held less than requested. Compare
			// the original request, never the user's remaining balance.
			if json.Unmarshal([]byte(a.Detail), &detail) != nil || !detail.RefundNotApplied ||
				p.Order.Status != OrderStatusRefundFailed || !p.DeductBalance || p.DeductionType != payment.DeductionTypeBalance ||
				detail.RefundAmount != p.RefundAmount || detail.BalanceDeducted <= 0 || detail.BalanceDeducted > detail.RefundAmount ||
				(held > 0 && held != detail.BalanceDeducted) {
				return 0, nil, refundReviewRequired()
			}
			held = detail.BalanceDeducted
		case base == "REFUND_DECLINED_RESTORED", base == "REFUND_DECLINED_NO_DEBIT":
			if !refundActionFollows(a.Action, base, proofIDs[base]) {
				continue
			}
			proofIDs[base] = a.ID
			restored = restored || (p.Order.FailedAt != nil && a.CreatedAt.Equal(*p.Order.FailedAt))
		case a.Action == "REFUND_SUCCESS", a.Action == "REFUND_RESULT_UNKNOWN":
			return 0, nil, refundReviewRequired()
		}
	}
	if (p.Order.Status == OrderStatusRefundFailed || p.Order.FailedAt != nil) && !restored && held == 0 {
		return 0, nil, refundReviewRequired()
	}
	if legacyID != "" {
		if held > 0 || p.Order.FailedAt != nil || p.Order.Status == OrderStatusRefundFailed {
			return 0, nil, refundReviewRequired()
		}
		if p.reviewedFailureID != legacyID {
			return 0, &RefundResult{
				WarningCode: "REFUND_LEGACY_REVIEW_REQUIRED", LegacyReviewID: legacyID,
				Warning: "An earlier refund has no verified result. Check all earlier attempts with the provider and confirm no refund was issued and the local balance was restored before submitting again. Do not retry automatically.",
			}, nil
		}
	} else if p.reviewedFailureID != "" {
		// An acknowledgment is specific to one order and one prior failure.
		// Never turn a replay into an ordinary refund.
		return 0, nil, refundReviewRequired()
	}
	return held, nil, nil
}

func (s *PaymentService) ExecuteRefund(ctx context.Context, p *RefundPlan) (*RefundResult, error) {
	held, warning, err := s.claimRefund(ctx, p)
	if err != nil || warning != nil {
		return warning, err
	}
	// A retry can encounter another explicit decline. Keep the original
	// failed hold recoverable without deducting or restoring it again.
	p.deductionHeld = held
	if p.DeductionType == payment.DeductionTypeBalance && p.BalanceToDeduct > 0 {
		if !held {
			deducted, err := s.deductAvailableBalance(ctx, p.Order.UserID, p.BalanceToDeduct)
			if err != nil {
				if restoreErr := s.restoreStatus(ctx, p, false); restoreErr != nil {
					return nil, refundReviewRequired()
				}
				return nil, fmt.Errorf("deduction: %w", err)
			}
			p.BalanceToDeduct = deducted
			s.invalidateRefundBalanceCache(ctx, p.Order.UserID)
		} else {
			slog.Warn("skipping balance deduction on retry (previous rollback failed)", "orderID", p.OrderID)
			p.BalanceToDeduct = 0
		}
	}
	if p.DeductionType == payment.DeductionTypeSubscription && p.SubDaysToDeduct > 0 && p.SubscriptionID > 0 {
		if !s.hasAuditLog(ctx, p.OrderID, "REFUND_ROLLBACK_FAILED") {
			_, err := s.subscriptionSvc.ExtendSubscription(ctx, p.SubscriptionID, -p.SubDaysToDeduct)
			if err != nil {
				if errors.Is(err, ErrAdjustWouldExpire) {
					// Deduction would expire the subscription — revoke it entirely
					slog.Info("subscription deduction would expire, revoking", "orderID", p.OrderID, "subID", p.SubscriptionID, "days", p.SubDaysToDeduct)
					if revokeErr := s.subscriptionSvc.RevokeSubscription(ctx, p.SubscriptionID); revokeErr != nil {
						if restoreErr := s.restoreStatus(ctx, p, false); restoreErr != nil {
							return nil, refundReviewRequired()
						}
						return nil, fmt.Errorf("revoke subscription: %w", revokeErr)
					}
				} else {
					// Other errors (DB failure, not found) — abort refund
					if restoreErr := s.restoreStatus(ctx, p, false); restoreErr != nil {
						return nil, refundReviewRequired()
					}
					return nil, fmt.Errorf("deduct subscription days: %w", err)
				}
			}
		} else {
			slog.Warn("skipping subscription deduction on retry (previous rollback failed)", "orderID", p.OrderID)
			p.SubDaysToDeduct = 0
		}
	}
	resp, err := s.gwRefund(ctx, p)
	// Finish only local bookkeeping if the administrator disconnected
	// during the gateway request. Never issue another refund or charge.
	if p.Order.OrderType == payment.OrderTypeBalance {
		local, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		ctx = local
	}
	if err != nil {
		return s.handleGwFail(ctx, p, err)
	}
	return s.finishRefund(ctx, p, resp)
}

func (s *PaymentService) gwRefund(ctx context.Context, p *RefundPlan) (*payment.RefundResponse, error) {
	if p.Order.PaymentTradeNo == "" {
		s.writeAuditLog(ctx, p.Order.ID, "REFUND_NO_TRADE_NO", "admin", map[string]any{"detail": "skipped"})
		return &payment.RefundResponse{Status: payment.ProviderStatusSuccess}, nil
	}

	// Use the exact provider instance that created this order, not a random one
	// from the registry. Each instance has its own merchant credentials.
	prov, err := s.getRefundProvider(ctx, p.Order)
	if err != nil {
		return nil, fmt.Errorf("get refund provider: %w", err)
	}
	if err := validateProviderSnapshotMetadata(p.Order, prov.ProviderKey(), providerMerchantIdentityMetadata(prov)); err != nil {
		s.writeAuditLog(ctx, p.Order.ID, "REFUND_PROVIDER_METADATA_MISMATCH", "admin", map[string]any{
			"detail": err.Error(),
		})
		return nil, err
	}
	finishProviderCall := servertiming.ObserveDependency(ctx, "payment")
	resp, err := prov.Refund(ctx, payment.RefundRequest{
		TradeNo: p.Order.PaymentTradeNo,
		OrderID: p.Order.OutTradeNo,
		Amount:  formatGatewayRefundAmount(p.GatewayAmount, p.Order),
		Reason:  p.Reason,
	})
	finishProviderCall()
	if err != nil {
		if resp != nil && strings.TrimSpace(resp.Status) == payment.ProviderStatusPending {
			return resp, nil
		}
		return nil, refundGatewayError(p, resp, err)
	}
	if err := validateRefundProviderResponse(resp); err != nil {
		return nil, refundGatewayError(p, resp, err)
	}
	return resp, nil
}

// Only a response from the gateway can be ambiguous. Local preflight
// errors and an explicit decline do not mean money might have moved.
type unconfirmedBalanceRefund struct{ error }

func (e *unconfirmedBalanceRefund) Unwrap() error { return e.error }

func refundGatewayError(p *RefundPlan, resp *payment.RefundResponse, err error) error {
	if p.Order.OrderType == payment.OrderTypeBalance && (resp == nil || strings.TrimSpace(resp.Status) != payment.ProviderStatusFailed) {
		return &unconfirmedBalanceRefund{err}
	}
	return err
}

func formatGatewayRefundAmount(amount float64, order *dbent.PaymentOrder) string {
	return payment.FormatAmountForCurrency(amount, PaymentOrderCurrency(order))
}

var errRefundExplicitlyDeclined = errors.New("payment refund failed: status " + payment.ProviderStatusFailed)

func validateRefundProviderResponse(resp *payment.RefundResponse) error {
	if resp == nil {
		return fmt.Errorf("payment refund response missing")
	}
	status := strings.TrimSpace(resp.Status)
	switch status {
	case payment.ProviderStatusSuccess, payment.ProviderStatusRefunded, payment.ProviderStatusPending:
		return nil
	case payment.ProviderStatusFailed:
		return errRefundExplicitlyDeclined
	default:
		return fmt.Errorf("payment refund returned unknown status: %s", status)
	}
}

func (s *PaymentService) finishRefund(ctx context.Context, p *RefundPlan, resp *payment.RefundResponse) (*RefundResult, error) {
	if err := validateRefundProviderResponse(resp); err != nil {
		return s.handleGwFail(ctx, p, refundGatewayError(p, resp, err))
	}
	switch strings.TrimSpace(resp.Status) {
	case payment.ProviderStatusSuccess, payment.ProviderStatusRefunded:
		return s.markRefundOk(ctx, p)
	case payment.ProviderStatusPending:
		return s.markRefundPending(ctx, p, resp)
	default:
		return s.handleGwFail(ctx, p, fmt.Errorf("payment refund returned unknown status: %s", strings.TrimSpace(resp.Status)))
	}
}

func (s *PaymentService) QueryAndFinalizeRefund(ctx context.Context, oid int64) (*RefundResult, error) {
	// Read the receipt on both sides of the order snapshot. Do not hold
	// the order lock while waiting for a provider.
	pendingDetail, pendingErr := s.latestRefundPendingDetail(ctx, oid)
	o, err := s.entClient.PaymentOrder.Get(ctx, oid)
	if err != nil {
		return nil, infraerrors.NotFound("NOT_FOUND", "order not found")
	}
	if o.Status != OrderStatusRefundPending {
		return nil, infraerrors.BadRequest("INVALID_STATUS", "only refund pending orders can be finalized")
	}

	prov, err := s.getRefundProvider(ctx, o)
	if err != nil {
		return nil, fmt.Errorf("get refund provider: %w", err)
	}
	queryProvider, ok := prov.(payment.RefundQueryProvider)
	if !ok {
		return nil, infraerrors.BadRequest("REFUND_QUERY_UNSUPPORTED", "this payment provider does not support refund status query; please verify manually")
	}

	if pendingErr != nil {
		return nil, pendingErr
	}
	if err := checkRefundAttempt(ctx, s.entClient, oid, &pendingDetail.auditID); err != nil {
		return nil, err
	}
	if held := pendingDetail.CarriedBalance; held != 0 && (o.OrderType != payment.OrderTypeBalance ||
		!pendingDetail.DeductionHeld || pendingDetail.DeductionType != payment.DeductionTypeBalance ||
		held < 0 || held > o.RefundAmount || pendingDetail.BalanceDeducted != 0 || pendingDetail.DeductionRollbackOK != nil) {
		return nil, refundReviewRequired()
	}
	finishProviderCall := servertiming.ObserveDependency(ctx, "payment")
	resp, err := queryProvider.QueryRefund(ctx, payment.RefundQueryRequest{
		TradeNo:     o.PaymentTradeNo,
		OrderID:     o.OutTradeNo,
		RefundID:    pendingDetail.RefundID,
		Amount:      formatGatewayRefundAmount(o.RefundAmount, o),
		RequestedAt: pendingDetail.requestedAt,
	})
	finishProviderCall()
	if err != nil {
		return nil, fmt.Errorf("query refund: %w", err)
	}
	plan := s.refundFinalizePlan(o)
	plan.pendingAuditID = &pendingDetail.auditID
	plan.priorDeductionReturned = !pendingDetail.DeductionHeld && pendingDetail.DeductionRollbackOK != nil && *pendingDetail.DeductionRollbackOK
	switch {
	case pendingDetail.DeductionHeld:
		pendingDetail.applyTo(plan)
	case pendingDetail.DeductionRollbackOK != nil && !*pendingDetail.DeductionRollbackOK:
		plan.BalanceToDeduct = 0
		plan.SubDaysToDeduct = 0
	case o.OrderType == payment.OrderTypeSubscription:
		if early := s.prepDeduct(ctx, o, plan, true); early != nil {
			return early, nil
		}
	}
	if err := validateRefundProviderResponse(resp); err != nil {
		return s.finalizeRefundFailed(ctx, plan, err)
	}
	switch strings.TrimSpace(resp.Status) {
	case payment.ProviderStatusSuccess, payment.ProviderStatusRefunded:
		return s.finalizePendingRefundSuccess(ctx, plan)
	case payment.ProviderStatusPending:
		if err := checkRefundAttempt(ctx, s.entClient, oid, plan.pendingAuditID); err != nil {
			return nil, err
		}
		if err := s.recordPendingRefundObservation(ctx, oid, pendingDetail.auditID, resp.RefundID); err != nil {
			slog.Error("audit log failed", "orderID", oid, "action", "REFUND_QUERY_PENDING", "error", err)
		}
		return &RefundResult{Success: false, Warning: "gateway refund is still pending confirmation"}, nil
	default:
		return s.finalizeRefundFailed(ctx, plan, fmt.Errorf("payment refund returned unknown status: %s", strings.TrimSpace(resp.Status)))
	}
}

// Polling is observational. Keep the first observation only, without
// replacing its detail or weakening any of the financial audit writes.
func (s *PaymentService) recordPendingRefundObservation(ctx context.Context, oid, receipt int64, refundID string) error {
	orderID := strconv.FormatInt(oid, 10)
	// Once observed, subsequent polls are a single read.
	seen, err := s.entClient.PaymentAuditLog.Query().Where(paymentauditlog.OrderIDEQ(orderID), paymentauditlog.ActionEQ("REFUND_QUERY_PENDING")).Exist(ctx)
	if err != nil || seen {
		return err
	}
	detail, err := json.Marshal(map[string]any{"refundID": refundID, "pendingAuditID": receipt})
	if err != nil {
		return err
	}
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// Serialize only the first observers. Neither the order nor a balance
	// row is locked, including legacy orders without an index or a receipt.
	if paymentAuditDialect(s.entClient) == dialect.Postgres {
		if _, err = tx.Client().ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('refund_query_pending:' || $1::text, 0))`, orderID); err != nil {
			return err
		}
	}
	result, err := tx.Client().ExecContext(ctx, `INSERT INTO payment_audit_logs(order_id,action,operator,detail,created_at)
 SELECT $1,'REFUND_QUERY_PENDING','admin',$2,$3 WHERE NOT EXISTS (
   SELECT 1 FROM payment_audit_logs WHERE order_id=$4 AND action='REFUND_QUERY_PENDING'
 ) ON CONFLICT DO NOTHING`, orderID, string(detail), time.Now(), orderID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		// An unrelated conflict must still surface as an audit failure.
		if _, err = tx.PaymentAuditLog.Query().Where(paymentauditlog.OrderIDEQ(orderID), paymentauditlog.ActionEQ("REFUND_QUERY_PENDING")).FirstID(ctx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *PaymentService) finalizePendingRefundSuccess(ctx context.Context, p *RefundPlan) (_ *RefundResult, err error) {
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin refund finalization: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	txCtx := dbent.NewTxContext(ctx, tx)

	claimed, err := tx.PaymentOrder.Update().
		Where(paymentorder.IDEQ(p.OrderID), paymentorder.StatusEQ(OrderStatusRefundPending)).
		SetStatus(OrderStatusRefunding).
		Save(txCtx)
	if err != nil {
		return nil, fmt.Errorf("claim pending refund: %w", err)
	}
	if claimed == 0 {
		return nil, infraerrors.Conflict("CONFLICT", "order status changed")
	}
	if err := checkRefundAttempt(txCtx, tx.Client(), p.OrderID, p.pendingAuditID); err != nil {
		return nil, err
	}

	if err := s.applyRefundFinalDeduction(txCtx, p); err != nil {
		return nil, err
	}
	result, err := s.markRefundOkTx(txCtx, tx.Client(), p)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit refund finalization: %w", err)
	}
	if !p.deductionHeld && p.DeductionType == payment.DeductionTypeBalance && p.BalanceToDeduct > 0 {
		s.invalidateRefundBalanceCache(ctx, p.Order.UserID)
	}
	return result, nil
}

func (s *PaymentService) refundFinalizePlan(o *dbent.PaymentOrder) *RefundPlan {
	refundAmount := o.RefundAmount
	reason := strings.TrimSpace(psStringValue(o.RefundReason))
	if reason == "" {
		reason = fmt.Sprintf("refund order:%d", o.ID)
	}
	return &RefundPlan{
		OrderID:       o.ID,
		Order:         o,
		RefundAmount:  refundAmount,
		GatewayAmount: calculateGatewayRefundAmount(o.Amount, o.PayAmount, refundAmount, PaymentOrderCurrency(o)),
		Reason:        reason,
		Force:         o.ForceRefund,
		DeductBalance: true,
		DeductionType: payment.DeductionTypeBalance,
		BalanceToDeduct: func() float64 {
			if o.OrderType == payment.OrderTypeBalance {
				return refundAmount
			}
			return 0
		}(),
	}
}

func (s *PaymentService) applyRefundFinalDeduction(ctx context.Context, p *RefundPlan) error {
	if p.deductionHeld {
		// 进入 pending 时扣减已保留，终态成功无需再扣。
		return nil
	}
	if p.DeductionType == payment.DeductionTypeBalance && p.BalanceToDeduct > 0 {
		deducted, err := s.deductAvailableBalance(ctx, p.Order.UserID, p.BalanceToDeduct)
		if err != nil {
			return fmt.Errorf("deduction: %w", err)
		}
		p.BalanceToDeduct = deducted
	}
	if p.DeductionType == payment.DeductionTypeSubscription && p.SubDaysToDeduct > 0 && p.SubscriptionID > 0 {
		if _, err := s.subscriptionSvc.ExtendSubscription(ctx, p.SubscriptionID, -p.SubDaysToDeduct); err != nil {
			if errors.Is(err, ErrAdjustWouldExpire) {
				if revokeErr := s.subscriptionSvc.RevokeSubscription(ctx, p.SubscriptionID); revokeErr != nil {
					return fmt.Errorf("revoke subscription: %w", revokeErr)
				}
			} else {
				return fmt.Errorf("deduct subscription days: %w", err)
			}
		}
	}
	return nil
}

// A failed earlier rollback is not a fresh debit. Older pending records
// can also say "held" with no amount. Neither proves a successful return.
func (p *RefundPlan) declinedBalanceProof() string {
	switch {
	case p.carriedBalance != 0:
		return ""
	case p.priorDeductionReturned || (p.deductionHeld && p.DeductionType == payment.DeductionTypeBalance && p.BalanceToDeduct > 0):
		return "REFUND_DECLINED_RESTORED"
	case p.explicitNoDebit:
		return "REFUND_DECLINED_NO_DEBIT"
	default:
		return ""
	}
}

// finalizeRefundFailed 将 REFUND_PENDING 收敛为 REFUND_FAILED，并归还进入 pending 时保留的扣减。
// 认领状态、归还扣减与审计在同一事务内完成：两者分开提交时，进程在中间退出会留下
// 已失败但扣减未归还、且没有 REFUND_ROLLBACK_FAILED 标记的订单，重试退款会再扣一次。
func (s *PaymentService) finalizeRefundFailed(ctx context.Context, p *RefundPlan, gErr error) (*RefundResult, error) {
	warning := "gateway refund failed: " + psErrMsg(gErr)
	returnErr, err := s.finalizeRefundFailedTx(ctx, p, gErr, nil)
	if err != nil {
		return nil, err
	}
	if returnErr == nil {
		if p.deductionHeld && p.DeductionType == payment.DeductionTypeBalance && p.BalanceToDeduct > 0 {
			s.invalidateRefundBalanceCache(ctx, p.Order.UserID)
		}
		if p.Order.OrderType == payment.OrderTypeBalance &&
			(!errors.Is(gErr, errRefundExplicitlyDeclined) || p.declinedBalanceProof() == "") {
			return &RefundResult{Warning: refundReviewMessage, WarningCode: refundReviewCode}, nil
		}
		return &RefundResult{Success: false, Warning: warning}, nil
	}

	// 归还失败（整个事务已回滚，订单仍为 REFUND_PENDING）：仍收敛为 REFUND_FAILED，
	// 并同事务写入 REFUND_ROLLBACK_FAILED，使重试退款跳过扣减，避免二次扣减。
	slog.Error("[CRITICAL] refund failed but held deduction could not be returned", "orderID", p.OrderID, "error", returnErr)
	if _, err := s.finalizeRefundFailedTx(ctx, p, gErr, returnErr); err != nil {
		return nil, err
	}
	if p.Order.OrderType == payment.OrderTypeBalance {
		return &RefundResult{Warning: refundReviewMessage + " (refund deduction rollback failed)", WarningCode: refundReviewCode}, nil
	}
	return &RefundResult{Success: false, Warning: warning + "; refund deduction rollback failed"}, nil
}

// finalizeRefundFailedTx 在单个事务内认领 REFUND_PENDING → REFUND_FAILED。rollbackErr 为 nil 时同事务
// 归还保留的扣减，归还失败则回滚整个事务并通过 returnErr 返回；rollbackErr 非 nil 时不再归还，
// 改为同事务记录 REFUND_ROLLBACK_FAILED。
func (s *PaymentService) finalizeRefundFailedTx(ctx context.Context, p *RefundPlan, gErr, rollbackErr error) (returnErr error, err error) {
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin refund failure finalization: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	txCtx := dbent.NewTxContext(ctx, tx)

	failedAt := time.Now().UTC().Truncate(time.Microsecond)
	claimed, err := tx.PaymentOrder.Update().
		Where(paymentorder.IDEQ(p.OrderID), paymentorder.StatusEQ(OrderStatusRefundPending)).
		SetStatus(OrderStatusRefundFailed).
		SetFailedAt(failedAt).
		SetFailedReason(psErrMsg(gErr)).
		Save(txCtx)
	if err != nil {
		return nil, fmt.Errorf("mark refund failed: %w", err)
	}
	if claimed == 0 {
		return nil, infraerrors.Conflict("CONFLICT", "order status changed")
	}
	if err := checkRefundAttempt(txCtx, tx.Client(), p.OrderID, p.pendingAuditID); err != nil {
		return nil, err
	}

	if p.deductionHeld && p.carriedBalance == 0 && rollbackErr == nil {
		if err := s.returnHeldRefundDeduction(txCtx, p); err != nil {
			return err, nil
		}
	}
	if rollbackErr != nil {
		if err := createPaymentAuditLogTx(txCtx, tx.Client(), p.OrderID, "REFUND_ROLLBACK_FAILED", map[string]any{
			"refundNotApplied": errors.Is(gErr, errRefundExplicitlyDeclined),
			"refundAmount":     p.RefundAmount,
			"gatewayError":     psErrMsg(gErr),
			"rollbackError":    psErrMsg(rollbackErr),
			"balanceDeducted":  p.BalanceToDeduct,
			"subDaysDeducted":  p.SubDaysToDeduct,
		}); err != nil {
			return nil, err
		}
	}
	// Missing or unknown gateway responses also lead to REFUND_FAILED.
	// Only a proved return or an explicit no-debit plan can reopen
	// eligibility after an authoritative decline.
	if proof := p.declinedBalanceProof(); rollbackErr == nil && proof != "" && errors.Is(gErr, errRefundExplicitlyDeclined) &&
		p.Order != nil && p.Order.OrderType == payment.OrderTypeBalance && p.Order.RefundAt == nil {
		err = appendRefundAttemptAudit(txCtx, tx.Client(), p.OrderID, proof, "system", "{}", failedAt)
		if err != nil {
			return nil, fmt.Errorf("record returned refund hold: %w", err)
		}
	}
	if !errors.Is(gErr, errRefundExplicitlyDeclined) && p.Order != nil && p.Order.OrderType == payment.OrderTypeBalance {
		if err := createPaymentAuditLogTx(txCtx, tx.Client(), p.OrderID, "REFUND_RESULT_UNKNOWN", map[string]any{}); err != nil {
			return nil, err
		}
	}
	failure, err := json.Marshal(map[string]string{"detail": psErrMsg(gErr)})
	if err != nil {
		return nil, err
	}
	if err = appendRefundAttemptAudit(txCtx, tx.Client(), p.OrderID, "REFUND_FAILED", "admin", string(failure), failedAt); err != nil {
		return nil, fmt.Errorf("record failed refund: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit refund failure finalization: %w", err)
	}
	committed = true
	return nil, nil
}

// returnHeldRefundDeduction 归还进入 REFUND_PENDING 时保留的扣减；ctx 携带事务时随事务提交或回滚。
func (s *PaymentService) returnHeldRefundDeduction(ctx context.Context, p *RefundPlan) error {
	if p.DeductionType == payment.DeductionTypeBalance && p.BalanceToDeduct > 0 {
		if err := s.userRepo.UpdateBalance(ctx, p.Order.UserID, p.BalanceToDeduct); err != nil {
			return fmt.Errorf("return held balance deduction: %w", err)
		}
	}
	if p.DeductionType == payment.DeductionTypeSubscription && p.SubDaysToDeduct > 0 && p.SubscriptionID > 0 {
		if _, err := s.subscriptionSvc.ExtendSubscription(ctx, p.SubscriptionID, p.SubDaysToDeduct); err != nil {
			return fmt.Errorf("return held subscription deduction: %w", err)
		}
	}
	return nil
}

func createPaymentAuditLogTx(ctx context.Context, client *dbent.Client, oid int64, action string, detail map[string]any) error {
	raw, err := json.Marshal(detail)
	if err != nil {
		return fmt.Errorf("marshal %s audit: %w", action, err)
	}
	if _, err := client.PaymentAuditLog.Create().
		SetOrderID(strconv.FormatInt(oid, 10)).
		SetAction(action).
		SetDetail(string(raw)).
		SetOperator("admin").
		Save(ctx); err != nil {
		return fmt.Errorf("write %s audit: %w", action, err)
	}
	return nil
}

// refundPendingAuditDetail 记录在 REFUND_PENDING 审计日志中。DeductionHeld 为 true 表示
// 进入 pending 时扣减被保留；旧记录没有该字段，扣减已在 pending 时归还（DeductionRollbackOK）。
type refundPendingAuditDetail struct {
	RefundID            string  `json:"refundID"`
	RefundAmount        float64 `json:"refundAmount"`
	Reason              string  `json:"reason"`
	Force               bool    `json:"force"`
	DeductionRollbackOK *bool   `json:"deductionRollbackOK,omitempty"`
	DeductionHeld       bool    `json:"deductionHeld,omitempty"`
	DeductionType       string  `json:"deductionType,omitempty"`
	BalanceDeducted     float64 `json:"balanceDeducted"`
	CarriedBalance      float64 `json:"carriedBalance,omitempty"`
	SubDaysDeducted     int     `json:"subDaysDeducted"`
	SubscriptionID      int64   `json:"subscriptionID,omitempty"`
	// requestedAt 取自审计记录的创建时间，不参与序列化。
	requestedAt time.Time
	auditID     int64
}

func (d refundPendingAuditDetail) applyTo(p *RefundPlan) {
	p.deductionHeld = true
	p.DeductionType = d.DeductionType
	if p.DeductionType == "" {
		p.DeductionType = payment.DeductionTypeNone
	}
	p.BalanceToDeduct = d.BalanceDeducted
	p.carriedBalance = d.CarriedBalance
	p.explicitNoDebit = d.DeductionType == payment.DeductionTypeNone && d.BalanceDeducted == 0 && d.CarriedBalance == 0
	p.SubDaysToDeduct = d.SubDaysDeducted
	p.SubscriptionID = d.SubscriptionID
}

// A retry refers to the immediately preceding receipt of the same kind
// on this order. Plain actions are kept for older databases without the
// uniqueness constraint. A shared prefix alone is never a receipt.
func refundActionFollows(action, kind string, previous int64) bool {
	return action == kind || (previous > 0 && action == kind+":"+strconv.FormatInt(previous, 10))
}

func latestRefundAttemptAudit(ctx context.Context, client *dbent.Client, oid int64, kind string) (*dbent.PaymentAuditLog, error) {
	rows, err := client.PaymentAuditLog.Query().Where(paymentauditlog.OrderIDEQ(strconv.FormatInt(oid, 10)),
		paymentauditlog.Or(paymentauditlog.ActionEQ(kind), paymentauditlog.ActionHasPrefix(kind+":"))).
		Order(paymentauditlog.ByID(sql.OrderAsc())).All(ctx)
	if err != nil {
		return nil, err
	}
	var last *dbent.PaymentAuditLog
	var previous int64
	for _, row := range rows {
		if refundActionFollows(row.Action, kind, previous) {
			last, previous = row, row.ID
		}
	}
	if last == nil && len(rows) > 0 {
		return nil, errors.New("missing original refund receipt")
	}
	return last, nil
}

// The caller holds the payment-order lock. Migration 131 enforces
// UNIQUE(order_id, action) for affiliate idempotency. Never replace an old
// receipt. Append only on a real conflict and stay below the 50-byte limit.
func appendRefundAttemptAudit(ctx context.Context, c *dbent.Client, oid int64, action, operator, detail string, at time.Time) error {
	orderID := strconv.FormatInt(oid, 10)
	result, err := c.ExecContext(ctx, `INSERT INTO payment_audit_logs(order_id,action,operator,detail,created_at)
 VALUES($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, orderID, action, operator, detail, at)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 1 {
		return nil
	}
	prior, err := latestRefundAttemptAudit(ctx, c, oid, action)
	if err != nil {
		return err
	}
	if n != 0 || prior == nil || prior.ID <= 0 {
		return errors.New("missing previous refund receipt")
	}
	row, err := c.PaymentAuditLog.Create().SetOrderID(orderID).SetAction(action + ":" + strconv.FormatInt(prior.ID, 10)).
		SetOperator(operator).SetDetail(detail).SetCreatedAt(at).Save(ctx)
	if err != nil {
		return err
	}
	if row.ID <= prior.ID {
		return errors.New("non-increasing refund receipt id")
	}
	return nil
}

func checkRefundAttempt(ctx context.Context, client *dbent.Client, oid int64, expected *int64) error {
	if expected == nil {
		return nil
	}
	row, err := latestRefundAttemptAudit(ctx, client, oid, "REFUND_PENDING")
	if err != nil {
		return fmt.Errorf("verify pending refund: %w", err)
	}
	var id int64
	if row != nil {
		id = row.ID
	}
	if id != *expected {
		return infraerrors.Conflict("CONFLICT", "refund attempt changed")
	}
	return nil
}

// latestRefundPendingDetail 读取最近一次 REFUND_PENDING 审计。没有记录视为旧订单（扣减已在
// pending 时归还）；读取或解析失败必须返回错误：误判为旧记录会让保留的扣减被重复扣减或不再归还。
func (s *PaymentService) latestRefundPendingDetail(ctx context.Context, oid int64) (refundPendingAuditDetail, error) {
	var detail refundPendingAuditDetail
	logEntry, err := latestRefundAttemptAudit(ctx, s.entClient, oid, "REFUND_PENDING")
	if err != nil {
		return refundPendingAuditDetail{}, fmt.Errorf("load refund pending audit: %w", err)
	}
	if logEntry == nil {
		return detail, nil
	}
	if err := json.Unmarshal([]byte(logEntry.Detail), &detail); err != nil {
		return refundPendingAuditDetail{}, fmt.Errorf("parse refund pending audit: %w", err)
	}
	detail.RefundID = strings.TrimSpace(detail.RefundID)
	detail.auditID = logEntry.ID
	detail.requestedAt = logEntry.CreatedAt
	return detail, nil
}

// getRefundProvider creates a provider using the order's original instance config.
// Delegates to getOrderProvider which handles instance lookup and fallback.
func (s *PaymentService) getRefundProvider(ctx context.Context, o *dbent.PaymentOrder) (payment.Provider, error) {
	inst, err := s.getRefundOrderProviderInstance(ctx, o)
	if err != nil {
		return nil, err
	}
	if inst == nil {
		return nil, fmt.Errorf("refund provider instance is unavailable for order %d", o.ID)
	}
	return s.createProviderFromInstance(ctx, inst)
}

func (s *PaymentService) handleGwFail(ctx context.Context, p *RefundPlan, gErr error) (*RefundResult, error) {
	var unknown *unconfirmedBalanceRefund
	uncertain := errors.As(gErr, &unknown)
	var auditErr error
	if uncertain {
		_, auditErr = s.entClient.PaymentAuditLog.Create().SetOrderID(strconv.FormatInt(p.OrderID, 10)).
			SetAction("REFUND_RESULT_UNKNOWN").SetOperator("system").SetDetail("{}").Save(ctx)
		if auditErr != nil {
			slog.Error("refund outcome audit unavailable", "orderID", p.OrderID, "error", auditErr)
		}
	}
	if s.RollbackRefund(ctx, p, gErr) {
		if err := s.restoreStatus(ctx, p, uncertain); err != nil {
			slog.Error("refund state restoration failed", "orderID", p.OrderID, "error", err)
			return nil, refundReviewRequired()
		}
		action, detail := gatewayFailure, map[string]any{"detail": psErrMsg(gErr)}
		if p.Order.OrderType == payment.OrderTypeBalance {
			detail["refundNotApplied"] = !uncertain
			// Migration 131 enforces UNIQUE(order_id, action). Preserve the
			// original record and append subsequent outcomes under distinct keys.
			if p.previousGatewayFailure > 0 {
				action += ":" + strconv.FormatInt(p.previousGatewayFailure, 10)
			}
		}
		s.writeAuditLog(ctx, p.OrderID, action, "admin", detail)
		if auditErr != nil {
			return nil, refundReviewRequired()
		}
		if uncertain || p.deductionHeld {
			return &RefundResult{Warning: refundReviewMessage, WarningCode: refundReviewCode}, nil
		}
		return &RefundResult{Success: false, Warning: "gateway failed: " + psErrMsg(gErr) + ", rolled back"}, nil
	}
	now := time.Now()
	reason := psErrMsg(gErr)
	if p.Order.OrderType == payment.OrderTypeBalance {
		reason = refundReviewMessage
	}
	_, err := s.entClient.PaymentOrder.UpdateOneID(p.OrderID).Where(paymentorder.StatusEQ(OrderStatusRefunding)).SetStatus(OrderStatusRefundFailed).SetFailedAt(now).SetFailedReason(reason).Save(ctx)
	if err != nil {
		return nil, refundReviewRequired()
	}
	s.writeAuditLog(ctx, p.OrderID, "REFUND_FAILED", "admin", map[string]any{"detail": psErrMsg(gErr)})
	if p.Order.OrderType == payment.OrderTypeBalance {
		return nil, infraerrors.InternalServer(refundReviewCode, reason)
	}
	return nil, infraerrors.InternalServer("REFUND_FAILED", reason)
}

func (p *RefundPlan) refundSuccessAudit() map[string]any {
	detail := map[string]any{"refundAmount": p.RefundAmount, "reason": p.Reason, "balanceDeducted": p.BalanceToDeduct, "force": p.Force}
	if p.carriedBalance > 0 {
		detail["carriedBalance"] = p.carriedBalance
	}
	return detail
}

func (s *PaymentService) markRefundOk(ctx context.Context, p *RefundPlan) (*RefundResult, error) {
	fs := OrderStatusRefunded
	if p.RefundAmount < p.Order.Amount {
		fs = OrderStatusPartiallyRefunded
	}
	now := time.Now()
	_, err := s.entClient.PaymentOrder.UpdateOneID(p.OrderID).SetStatus(fs).SetRefundAmount(p.RefundAmount).SetRefundReason(p.Reason).SetRefundAt(now).SetForceRefund(p.Force).Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("mark refund: %w", err)
	}
	s.writeAuditLog(ctx, p.OrderID, "REFUND_SUCCESS", "admin", p.refundSuccessAudit())
	return &RefundResult{Success: true, BalanceDeducted: p.BalanceToDeduct, SubDaysDeducted: p.SubDaysToDeduct}, nil
}

func (s *PaymentService) markRefundOkTx(ctx context.Context, client *dbent.Client, p *RefundPlan) (*RefundResult, error) {
	fs := OrderStatusRefunded
	if p.RefundAmount < p.Order.Amount {
		fs = OrderStatusPartiallyRefunded
	}
	now := time.Now()
	_, err := client.PaymentOrder.UpdateOneID(p.OrderID).SetStatus(fs).SetRefundAmount(p.RefundAmount).SetRefundReason(p.Reason).SetRefundAt(now).SetForceRefund(p.Force).Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("mark refund: %w", err)
	}
	detail, err := json.Marshal(p.refundSuccessAudit())
	if err != nil {
		return nil, fmt.Errorf("marshal refund audit: %w", err)
	}
	if _, err := client.PaymentAuditLog.Create().
		SetOrderID(strconv.FormatInt(p.OrderID, 10)).
		SetAction("REFUND_SUCCESS").
		SetDetail(string(detail)).
		SetOperator("admin").
		Save(ctx); err != nil {
		return nil, fmt.Errorf("write refund audit: %w", err)
	}
	return &RefundResult{Success: true, BalanceDeducted: p.BalanceToDeduct, SubDaysDeducted: p.SubDaysToDeduct}, nil
}

// markRefundPending 在网关未给出终态时保留已执行的扣减：若此时归还，用户可在 pending 期间
// 消费这部分余额，终态成功时只能扣到剩余余额。网关确认失败后由 finalizeRefundFailed 归还。
// 订单状态与审计记录同事务写入，确保终态收敛时能读到保留的扣减。
func (s *PaymentService) markRefundPending(ctx context.Context, p *RefundPlan, resp *payment.RefundResponse) (_ *RefundResult, err error) {
	detail, err := json.Marshal(refundPendingAuditDetail{
		RefundID:      refundResponseID(resp),
		RefundAmount:  p.RefundAmount,
		Reason:        p.Reason,
		Force:         p.Force,
		DeductionHeld: true,
		DeductionType: p.DeductionType,
		// Old readers may return balanceDeducted, so never include a prior hold in it.
		BalanceDeducted: p.BalanceToDeduct,
		CarriedBalance:  p.carriedBalance,
		SubDaysDeducted: p.SubDaysToDeduct,
		SubscriptionID:  p.SubscriptionID,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal refund pending audit: %w", err)
	}

	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin mark refund pending: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
			slog.Error("[CRITICAL] gateway refund pending but order not marked", "orderID", p.OrderID, "error", err)
		}
	}()
	_, err = tx.PaymentOrder.UpdateOneID(p.OrderID).
		SetStatus(OrderStatusRefundPending).
		SetRefundAmount(p.RefundAmount).
		SetRefundReason(p.Reason).
		ClearRefundAt().
		SetForceRefund(p.Force).
		ClearFailedAt().
		ClearFailedReason().
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("mark refund pending: %w", err)
	}
	if err = appendRefundAttemptAudit(ctx, tx.Client(), p.OrderID, "REFUND_PENDING", "admin", string(detail), time.Now()); err != nil {
		return nil, fmt.Errorf("write refund pending audit: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit mark refund pending: %w", err)
	}
	return &RefundResult{Success: false, Warning: "gateway refund is pending confirmation"}, nil
}

func refundResponseID(resp *payment.RefundResponse) string {
	if resp == nil {
		return ""
	}
	return strings.TrimSpace(resp.RefundID)
}

func (s *PaymentService) RollbackRefund(ctx context.Context, p *RefundPlan, gErr error) bool {
	if p.DeductionType == payment.DeductionTypeBalance && p.BalanceToDeduct > 0 {
		if err := s.userRepo.UpdateBalance(ctx, p.Order.UserID, p.BalanceToDeduct); err != nil {
			slog.Error("[CRITICAL] rollback failed", "orderID", p.OrderID, "amount", p.BalanceToDeduct, "error", err)
			var unknown *unconfirmedBalanceRefund
			s.writeAuditLog(ctx, p.OrderID, "REFUND_ROLLBACK_FAILED", "admin", map[string]any{
				"gatewayError": psErrMsg(gErr), "rollbackError": psErrMsg(err),
				"balanceDeducted": p.BalanceToDeduct, "refundAmount": p.RefundAmount,
				"refundNotApplied": !errors.As(gErr, &unknown),
			})
			return false
		}
		s.invalidateRefundBalanceCache(ctx, p.Order.UserID)
	}
	if p.DeductionType == payment.DeductionTypeSubscription && p.SubDaysToDeduct > 0 && p.SubscriptionID > 0 {
		if _, err := s.subscriptionSvc.ExtendSubscription(ctx, p.SubscriptionID, p.SubDaysToDeduct); err != nil {
			slog.Error("[CRITICAL] subscription rollback failed", "orderID", p.OrderID, "subID", p.SubscriptionID, "days", p.SubDaysToDeduct, "error", err)
			s.writeAuditLog(ctx, p.OrderID, "REFUND_ROLLBACK_FAILED", "admin", map[string]any{"gatewayError": psErrMsg(gErr), "rollbackError": psErrMsg(err), "subDaysDeducted": p.SubDaysToDeduct})
			return false
		}
	}
	return true
}

func (s *PaymentService) restoreStatus(ctx context.Context, p *RefundPlan, uncertain bool) error {
	rs := OrderStatusCompleted
	if p.Order.Status == OrderStatusRefundRequested {
		rs = OrderStatusRefundRequested
	} else if p.deductionHeld && !uncertain {
		rs = OrderStatusRefundFailed
	}
	restore := s.entClient.PaymentOrder.UpdateOneID(p.OrderID).Where(paymentorder.StatusEQ(OrderStatusRefunding)).SetStatus(rs)
	if uncertain {
		// Persist the uncertainty in the very same row update as
		// COMPLETED. No reader can observe an unguarded restoration.
		restore.SetFailedAt(time.Now()).SetFailedReason(refundReviewMessage)
	}
	_, err := restore.Save(ctx)
	return err
}
