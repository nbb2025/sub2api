//go:build unit

package service

import (
	"strconv"
	"testing"

	"github.com/Wei-Shaw/sub2api/ent/paymentauditlog"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
)

func TestRefundAttemptObservationIsBestEffort(t *testing.T) {
	for _, index := range []bool{true, false} {
		t.Run("indexed_"+strconv.FormatBool(index), func(t *testing.T) {
			ctx := t.Context()
			c := newPaymentConfigServiceTestClient(t)
			if index {
				_, err := c.ExecContext(ctx, "CREATE UNIQUE INDEX idx_payment_audit_logs_order_action_uniq ON payment_audit_logs(order_id,action)")
				require.NoError(t, err)
			}
			order := createPendingRefundOrderWithDetailForTest(t, ctx, c, "observation", `{"refundID":"first","deductionHeld":true,"deductionType":"balance","balanceDeducted":60}`)
			wallet := &refundHoldWallet{balance: 40}
			prov := &pendingRefundProviderTestDouble{queryStatus: payment.ProviderStatusPending}
			defer replacePaymentProviderFactoryForTest(t, prov)()
			svc := &PaymentService{entClient: c, userRepo: wallet.repo(order.UserID), loadBalancer: &captureLoadBalancer{}}
			detail, err := svc.latestRefundPendingDetail(ctx, order.ID)
			require.NoError(t, err)
			_, err = c.ExecContext(ctx, "CREATE TRIGGER no_observation BEFORE INSERT ON payment_audit_logs WHEN NEW.action='REFUND_QUERY_PENDING' BEGIN SELECT RAISE(ABORT,'synthetic write failure'); END")
			require.NoError(t, err)
			require.ErrorContains(t, svc.recordPendingRefundObservation(ctx, order.ID, detail.auditID, "first"), "synthetic write failure")
			poll := func() {
				result, e := svc.QueryAndFinalizeRefund(ctx, order.ID)
				require.NoError(t, e)
				require.False(t, result.Success)
				require.Contains(t, result.Warning, "pending")
			}
			poll()
			require.Zero(t, countRefundAuditsForTest(t, ctx, c, order.ID, "REFUND_QUERY_PENDING"))
			_, err = c.ExecContext(ctx, "DROP TRIGGER no_observation")
			require.NoError(t, err)
			poll()
			require.NoError(t, svc.recordPendingRefundObservation(ctx, order.ID, detail.auditID, "second"))
			poll()
			row, err := c.PaymentAuditLog.Query().Where(paymentauditlog.OrderIDEQ(strconv.FormatInt(order.ID, 10)), paymentauditlog.ActionEQ("REFUND_QUERY_PENDING")).Only(ctx)
			require.NoError(t, err)
			require.JSONEq(t, `{"refundID":"rf_hold","pendingAuditID":`+strconv.FormatInt(detail.auditID, 10)+"}", row.Detail)
			require.Zero(t, prov.refundCalls)
			require.Zero(t, wallet.restoreCalls)
			require.Zero(t, wallet.deductCalls)
			require.Equal(t, 40., wallet.balance)
		})
	}
}
