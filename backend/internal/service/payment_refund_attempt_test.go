//go:build unit

package service

import (
	"math"
	"strconv"
	"testing"

	"github.com/Wei-Shaw/sub2api/ent/paymentauditlog"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
)

func TestRefundAttemptReceiptsAcrossRetries(t *testing.T) {
	for _, tc := range []struct {
		name    string
		indexed bool
	}{{"migration_131", true}, {"legacy_repeated_actions", false}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			c := newPaymentConfigServiceTestClient(t)
			if tc.indexed {
				_, err := c.ExecContext(ctx, "CREATE UNIQUE INDEX idx_payment_audit_logs_order_action_uniq ON payment_audit_logs(order_id,action)")
				require.NoError(t, err)
			}
			order := createCompletedRefundableOrderForTest(t, ctx, c, "attempts")
			oid := strconv.FormatInt(order.ID, 10)
			wallet := &refundHoldWallet{balance: 100}
			provider := &pendingRefundProviderTestDouble{queryStatus: payment.ProviderStatusFailed}
			defer replacePaymentProviderFactoryForTest(t, provider)()
			svc := &PaymentService{entClient: c, userRepo: wallet.repo(order.UserID), loadBalancer: &captureLoadBalancer{}}
			var previous int64
			for i := 1; i <= 3; i++ {
				plan, early, err := svc.PrepareRefund(ctx, order.ID, 0, "manual", false, true)
				require.NoError(t, err)
				require.Nil(t, early)
				result, err := svc.ExecuteRefund(ctx, plan)
				require.NoError(t, err)
				require.False(t, result.Success)
				require.Zero(t, wallet.balance)
				receipt, err := svc.latestRefundPendingDetail(ctx, order.ID)
				require.NoError(t, err)
				require.Greater(t, receipt.auditID, previous)
				if i == 2 {
					for _, other := range []string{"REFUND_PENDING_EXTRA", "REFUND_PENDING:bad", "REFUND_PENDING:0002", "REFUND_PENDING:22:33", "REFUND_PENDING:999999"} {
						_, err = c.PaymentAuditLog.Create().SetOrderID(oid).SetAction(other).SetDetail("unrelated").Save(ctx)
						require.NoError(t, err)
					}
					require.Error(t, checkRefundAttempt(ctx, c, order.ID, &previous))
					require.NoError(t, checkRefundAttempt(ctx, c, order.ID, &receipt.auditID))
				}
				record, err := c.PaymentAuditLog.Get(ctx, receipt.auditID)
				require.NoError(t, err)
				action := "REFUND_PENDING"
				if tc.indexed && previous > 0 {
					action += ":" + strconv.FormatInt(previous, 10)
				}
				require.Equal(t, action, record.Action)
				previous = receipt.auditID
				if i == 3 {
					provider.queryStatus = payment.ProviderStatusSuccess
				}
				result, err = svc.QueryAndFinalizeRefund(ctx, order.ID)
				require.NoError(t, err)
				require.Equal(t, i == 3, result.Success)
				if i != 3 {
					require.Equal(t, 100.0, wallet.balance)
				}
			}
			require.Equal(t, 3, provider.refundCalls)
			require.Equal(t, 3, wallet.deductCalls)
			require.Equal(t, 2, wallet.restoreCalls)
			require.Zero(t, wallet.balance)
			for kind, want := range map[string]int{"REFUND_PENDING": 3, "REFUND_FAILED": 2, "REFUND_DECLINED_RESTORED": 2} {
				if tc.indexed {
					want = 1
				}
				count, err := c.PaymentAuditLog.Query().Where(paymentauditlog.OrderIDEQ(oid), paymentauditlog.ActionEQ(kind)).Count(ctx)
				require.NoError(t, err)
				require.Equal(t, want, count, kind)
			}
		})
	}
}

func TestRefundAttemptActionMustFollowSameKind(t *testing.T) {
	for _, kind := range []string{"REFUND_PENDING", "REFUND_FAILED", "REFUND_DECLINED_RESTORED", "REFUND_DECLINED_NO_DEBIT"} {
		action := kind + ":" + strconv.FormatInt(math.MaxInt64, 10)
		require.LessOrEqual(t, len(action), 50)
		require.True(t, refundActionFollows(action, kind, math.MaxInt64))
		for _, suffix := range []string{"_", ":", ":1:2", ":12", ":011", ":11x", ":+11"} {
			require.False(t, refundActionFollows(kind+suffix, kind, 11))
		}
	}
}
