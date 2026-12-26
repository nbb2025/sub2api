//go:build unit

package service

import (
	"strconv"
	"testing"

	"github.com/Wei-Shaw/sub2api/ent/paymentauditlog"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestRefundLegacyReview(t *testing.T) {
	ctx := t.Context()
	client := newPaymentConfigServiceTestClient(t)
	order := createCompletedRefundableOrderForTest(t, ctx, client, "legacy-review")
	oid := strconv.FormatInt(order.ID, 10)
	wallet := &refundHoldWallet{balance: 60}
	provider := &refundAuditTestProvider{status: payment.ProviderStatusFailed}
	defer replacePaymentProviderFactoryForTest(t, provider)()
	svc := &PaymentService{entClient: client, userRepo: wallet.repo(order.UserID), loadBalancer: &captureLoadBalancer{}}
	add := func(action string) string {
		// The legacy text is identical to a rejection. It is not a receipt.
		audit, err := client.PaymentAuditLog.Create().SetOrderID(oid).SetAction(action).
			SetOperator("admin").SetDetail(`{"detail":"payment refund failed: status failed"}`).Save(ctx)
		require.NoError(t, err)
		return strconv.FormatInt(audit.ID, 10)
	}
	request := func(review string, force bool) (*RefundResult, error) {
		p, w, err := svc.PrepareReviewedRefund(ctx, order.ID, 0, "manual action", force, true, review)
		if err != nil || w != nil {
			return w, err
		}
		return svc.ExecuteRefund(ctx, p)
	}
	first := add("REFUND_GATEWAY_FAILED")
	for _, force := range []bool{false, true} {
		w, err := request("", force)
		require.NoError(t, err)
		require.Equal(t, "REFUND_LEGACY_REVIEW_REQUIRED", w.WarningCode)
		require.Equal(t, first, w.LegacyReviewID)
		require.False(t, w.RequireForce)
	}
	p, w, err := svc.PrepareReviewedRefund(ctx, order.ID, 0, "first decision", true, true, first)
	require.NoError(t, err)
	require.Nil(t, w)
	second := add("REFUND_GATEWAY_FAILED:" + first)
	w, err = svc.ExecuteRefund(ctx, p)
	require.NoError(t, err)
	require.Equal(t, second, w.LegacyReviewID)
	w, err = request(second, false)
	require.NoError(t, err)
	require.True(t, w.RequireForce)
	require.Empty(t, w.LegacyReviewID)
	require.Zero(t, wallet.deductCalls)
	require.Zero(t, provider.calls)
	// A failed review audit must roll the claim back and leave the receipt usable.
	_, err = client.ExecContext(ctx, `CREATE TRIGGER reject_approval BEFORE INSERT ON payment_audit_logs
 WHEN NEW.action LIKE 'REFUND_LEGACY_REVIEWED:%' BEGIN SELECT RAISE(ABORT,'audit unavailable'); END`)
	require.NoError(t, err)
	_, err = request(second, true)
	require.Equal(t, "REFUND_REVIEW_REQUIRED", infraerrors.Reason(err))
	require.Zero(t, wallet.deductCalls)
	require.Zero(t, provider.calls)
	_, err = client.ExecContext(ctx, "DROP TRIGGER reject_approval")
	require.NoError(t, err)
	w, err = request(second, true)
	require.NoError(t, err)
	require.False(t, w.Success)
	require.Equal(t, 1, provider.calls)
	require.Equal(t, 1, wallet.deductCalls)
	require.Equal(t, 60.0, wallet.balance)
	review, err := client.PaymentAuditLog.Query().Where(paymentauditlog.OrderIDEQ(oid), paymentauditlog.ActionEQ("REFUND_LEGACY_REVIEWED:"+second)).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, "admin", review.Operator)
	require.Contains(t, review.Detail, `"reviewedFailureID":"`+second+`"`)
	// Replaying the approval after a decline must not become a normal retry.
	provider.status = payment.ProviderStatusSuccess
	_, err = request(second, true)
	require.Equal(t, "REFUND_REVIEW_REQUIRED", infraerrors.Reason(err))
	require.Equal(t, 1, provider.calls)
	require.Equal(t, 1, wallet.deductCalls)
	// A new ordinary admin action may retry the proved decline.
	w, err = request("", true)
	require.NoError(t, err)
	require.True(t, w.Success)
	require.Equal(t, 2, provider.calls)
	require.Equal(t, 2, wallet.deductCalls)
}

func TestRefundLegacyReviewCannotOverrideUnknownOrHeldFunds(t *testing.T) {
	for _, action := range []string{"REFUND_RESULT_UNKNOWN", "REFUND_ROLLBACK_FAILED", "REFUND_SUCCESS"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			client := newPaymentConfigServiceTestClient(t)
			order := createCompletedRefundableOrderForTest(t, ctx, client, "legacy-guard")
			wallet := &refundHoldWallet{balance: 100}
			provider := &refundAuditTestProvider{status: payment.ProviderStatusSuccess}
			defer replacePaymentProviderFactoryForTest(t, provider)()
			svc := &PaymentService{entClient: client, userRepo: wallet.repo(order.UserID), loadBalancer: &captureLoadBalancer{}}
			for _, event := range []string{action, "REFUND_GATEWAY_FAILED"} {
				_, err := client.PaymentAuditLog.Create().SetOrderID(strconv.FormatInt(order.ID, 10)).
					SetAction(event).SetOperator("admin").SetDetail("{}").Save(ctx)
				require.NoError(t, err)
			}
			receipt, err := client.PaymentAuditLog.Query().Where(paymentauditlog.ActionEQ("REFUND_GATEWAY_FAILED")).OnlyID(ctx)
			require.NoError(t, err)
			for _, id := range []string{"", strconv.FormatInt(receipt, 10)} {
				p, w, err := svc.PrepareReviewedRefund(ctx, order.ID, 0, "manual", true, true, id)
				require.NoError(t, err)
				require.Nil(t, w)
				_, err = svc.ExecuteRefund(ctx, p)
				require.Equal(t, "REFUND_REVIEW_REQUIRED", infraerrors.Reason(err))
			}
			require.Zero(t, wallet.deductCalls)
			require.Zero(t, provider.calls)
		})
	}
}
