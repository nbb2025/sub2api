//go:build unit

package service

import (
	"context"
	"errors"
	"math"
	"strconv"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentauditlog"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type pendingRefundProviderTestDouble struct {
	refundProviderTestDouble
	queryStatus string
	refundCalls int
}

func (p *pendingRefundProviderTestDouble) Refund(context.Context, payment.RefundRequest) (*payment.RefundResponse, error) {
	p.refundCalls++
	return &payment.RefundResponse{RefundID: "rf_hold", Status: payment.ProviderStatusPending}, nil
}

func (p *pendingRefundProviderTestDouble) QueryRefund(context.Context, payment.RefundQueryRequest) (*payment.RefundResponse, error) {
	return &payment.RefundResponse{RefundID: "rf_hold", Status: p.queryStatus}, nil
}

// refundHoldWallet 模拟用户余额：DeductAvailableBalance 只能扣到当前余额。
type refundHoldWallet struct {
	balance      float64
	deductCalls  int
	restoreCalls int
}

func (w *refundHoldWallet) repo(userID int64) *mockUserRepo {
	return &mockUserRepo{
		getByIDUser: &User{ID: userID, Balance: w.balance},
		deductAvailableBalanceFn: func(_ context.Context, _ int64, amount float64) (float64, error) {
			w.deductCalls++
			deducted := math.Min(amount, math.Max(w.balance, 0))
			w.balance -= deducted
			return deducted, nil
		},
		updateBalanceFn: func(_ context.Context, _ int64, amount float64) error {
			w.restoreCalls++
			w.balance += amount
			return nil
		},
	}
}

func TestRefundPendingKeepsBalanceDeductedUntilGatewaySettles(t *testing.T) {
	for _, tc := range []struct {
		name        string
		queryStatus string
		wantStatus  string
		wantBalance float64
		wantRestore int
	}{
		{name: "gateway succeeds", queryStatus: payment.ProviderStatusSuccess, wantStatus: OrderStatusRefunded, wantBalance: 0},
		{name: "gateway fails", queryStatus: payment.ProviderStatusFailed, wantStatus: OrderStatusRefundFailed, wantBalance: 100, wantRestore: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			client := newPaymentConfigServiceTestClient(t)
			order := createCompletedRefundableOrderForTest(t, ctx, client, "hold-flow")

			wallet := &refundHoldWallet{balance: 100}
			prov := &pendingRefundProviderTestDouble{queryStatus: tc.queryStatus}
			restore := replacePaymentProviderFactoryForTest(t, prov)
			defer restore()
			svc := &PaymentService{entClient: client, loadBalancer: &captureLoadBalancer{}, userRepo: wallet.repo(order.UserID)}

			plan, early, err := svc.PrepareRefund(ctx, order.ID, 0, "user asked", false, true)
			require.NoError(t, err)
			require.Nil(t, early)
			result, err := svc.ExecuteRefund(ctx, plan)
			require.NoError(t, err)
			require.False(t, result.Success)
			require.Contains(t, result.Warning, "pending confirmation")

			// pending 期间余额必须保持扣减，否则用户可先消费再等网关退款成功。
			require.Zero(t, wallet.balance)
			require.Zero(t, wallet.restoreCalls)
			reloaded, err := client.PaymentOrder.Get(ctx, order.ID)
			require.NoError(t, err)
			require.Equal(t, OrderStatusRefundPending, reloaded.Status)

			// pending 订单不能再次发起退款（会重复扣减并重复调用网关）。
			_, _, err = svc.PrepareRefund(ctx, order.ID, 0, "again", true, true)
			require.Equal(t, "INVALID_STATUS", infraerrors.Reason(err))

			result, err = svc.QueryAndFinalizeRefund(ctx, order.ID)
			require.NoError(t, err)
			require.Equal(t, tc.queryStatus == payment.ProviderStatusSuccess, result.Success)
			if result.Success {
				require.Equal(t, 100.0, result.BalanceDeducted)
			}
			require.Equal(t, 1, wallet.deductCalls, "held deduction must not be applied twice")
			require.Equal(t, tc.wantRestore, wallet.restoreCalls)
			require.Equal(t, tc.wantBalance, wallet.balance)
			require.Equal(t, 1, prov.refundCalls)

			reloaded, err = client.PaymentOrder.Get(ctx, order.ID)
			require.NoError(t, err)
			require.Equal(t, tc.wantStatus, reloaded.Status)

			_, err = svc.QueryAndFinalizeRefund(ctx, order.ID)
			require.Equal(t, "INVALID_STATUS", infraerrors.Reason(err))
			require.Equal(t, tc.wantRestore, wallet.restoreCalls)
		})
	}
}

func TestFinalizeRefundFailedRestoresHeldDeductionOnce(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	order := createPendingRefundOrderWithDetailForTest(t, ctx, client, "hold-failed-once",
		`{"refundID":"rf_test","deductionHeld":true,"deductionType":"balance","balanceDeducted":60}`)

	wallet := &refundHoldWallet{}
	svc := &PaymentService{entClient: client, userRepo: wallet.repo(order.UserID)}
	plan := svc.refundFinalizePlan(order)
	detail, err := svc.latestRefundPendingDetail(ctx, order.ID)
	require.NoError(t, err)
	detail.applyTo(plan)

	first, err := svc.finalizeRefundFailed(ctx, plan, context.DeadlineExceeded)
	require.NoError(t, err)
	require.False(t, first.Success)
	second, err := svc.finalizeRefundFailed(ctx, plan, context.DeadlineExceeded)
	require.Nil(t, second)
	require.Equal(t, "CONFLICT", infraerrors.Reason(err))

	require.Equal(t, 1, wallet.restoreCalls)
	require.Equal(t, 60.0, wallet.balance)
}

func TestQueryAndFinalizeRefundHeldDeductionWithoutBalanceDeduction(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	// 管理员选择不扣余额时，终态收敛也不能按旧逻辑补扣。
	order := createPendingRefundOrderWithDetailForTest(t, ctx, client, "hold-no-deduct",
		`{"refundID":"rf_test","deductionHeld":true,"deductionType":"none","balanceDeducted":0}`)

	wallet := &refundHoldWallet{balance: 100}
	restore := replacePaymentProviderFactoryForTest(t, &pendingRefundProviderTestDouble{queryStatus: payment.ProviderStatusSuccess})
	defer restore()
	svc := &PaymentService{entClient: client, loadBalancer: &captureLoadBalancer{}, userRepo: wallet.repo(order.UserID)}

	result, err := svc.QueryAndFinalizeRefund(ctx, order.ID)
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Zero(t, wallet.deductCalls)
	require.Equal(t, 100.0, wallet.balance)
}

type successRefundProviderTestDouble struct {
	refundProviderTestDouble
	refundCalls int
}

func (p *successRefundProviderTestDouble) Refund(context.Context, payment.RefundRequest) (*payment.RefundResponse, error) {
	p.refundCalls++
	return &payment.RefundResponse{RefundID: "rf_retry", Status: payment.ProviderStatusSuccess}, nil
}

func countRefundAuditsForTest(t *testing.T, ctx context.Context, client *dbent.Client, orderID int64, action string) int {
	t.Helper()
	n, err := client.PaymentAuditLog.Query().
		Where(paymentauditlog.OrderIDEQ(strconv.FormatInt(orderID, 10)), paymentauditlog.ActionEQ(action)).
		Count(ctx)
	require.NoError(t, err)
	return n
}

func TestFinalizeRefundFailedRecordsRollbackFailureWhenHeldDeductionCannotBeReturned(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	order := createPendingRefundOrderWithDetailForTest(t, ctx, client, "hold-return-fails",
		`{"refundID":"rf_test","deductionHeld":true,"deductionType":"balance","balanceDeducted":60}`)

	wallet := &refundHoldWallet{balance: 40}
	repo := wallet.repo(order.UserID)
	repo.updateBalanceFn = func(context.Context, int64, float64) error {
		wallet.restoreCalls++
		return errors.New("db unavailable")
	}
	restore := replacePaymentProviderFactoryForTest(t, &pendingRefundProviderTestDouble{queryStatus: payment.ProviderStatusFailed})
	defer restore()
	svc := &PaymentService{entClient: client, loadBalancer: &captureLoadBalancer{}, userRepo: repo}

	result, err := svc.QueryAndFinalizeRefund(ctx, order.ID)
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Warning, "refund deduction rollback failed")
	require.Equal(t, 1, wallet.restoreCalls)
	require.Equal(t, 40.0, wallet.balance)

	reloaded, err := client.PaymentOrder.Get(ctx, order.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusRefundFailed, reloaded.Status)
	require.Equal(t, 1, countRefundAuditsForTest(t, ctx, client, order.ID, "REFUND_ROLLBACK_FAILED"))
	require.Equal(t, 1, countRefundAuditsForTest(t, ctx, client, order.ID, "REFUND_FAILED"))

	// 扣减仍被保留：重试退款必须跳过扣减，否则同一笔退款会扣两次。
	retryProvider := &successRefundProviderTestDouble{}
	restoreRetry := replacePaymentProviderFactoryForTest(t, retryProvider)
	defer restoreRetry()
	plan, early, err := svc.PrepareRefund(ctx, order.ID, 0, "retry", true, true)
	require.NoError(t, err)
	require.Nil(t, early)
	retried, err := svc.ExecuteRefund(ctx, plan)
	require.NoError(t, err)
	require.True(t, retried.Success)
	require.Zero(t, wallet.deductCalls)
	require.Equal(t, 40.0, wallet.balance)
	require.Equal(t, 1, retryProvider.refundCalls)
}

func TestFinalizeRefundFailedReturnsHeldDeductionAtomically(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	order := createPendingRefundOrderWithDetailForTest(t, ctx, client, "hold-return-atomic",
		`{"refundID":"rf_test","deductionHeld":true,"deductionType":"balance","balanceDeducted":60}`)

	wallet := &refundHoldWallet{}
	restore := replacePaymentProviderFactoryForTest(t, &pendingRefundProviderTestDouble{queryStatus: payment.ProviderStatusFailed})
	defer restore()
	svc := &PaymentService{entClient: client, loadBalancer: &captureLoadBalancer{}, userRepo: wallet.repo(order.UserID)}

	result, err := svc.QueryAndFinalizeRefund(ctx, order.ID)
	require.NoError(t, err)
	require.False(t, result.Success)
	require.NotContains(t, result.Warning, "rollback failed")
	require.Equal(t, 1, wallet.restoreCalls)
	require.Equal(t, 60.0, wallet.balance)
	require.Equal(t, 1, countRefundAuditsForTest(t, ctx, client, order.ID, "REFUND_FAILED"))
	require.Zero(t, countRefundAuditsForTest(t, ctx, client, order.ID, "REFUND_ROLLBACK_FAILED"))
}

func TestQueryAndFinalizeRefundRejectsUnreadablePendingAudit(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	// 审计无法解析时不能退化为旧逻辑：成功会二次扣减，失败会吞掉保留的扣减。
	order := createPendingRefundOrderWithDetailForTest(t, ctx, client, "hold-bad-audit", `not-json`)

	for _, queryStatus := range []string{payment.ProviderStatusSuccess, payment.ProviderStatusFailed} {
		wallet := &refundHoldWallet{balance: 100}
		restore := replacePaymentProviderFactoryForTest(t, &pendingRefundProviderTestDouble{queryStatus: queryStatus})
		svc := &PaymentService{entClient: client, loadBalancer: &captureLoadBalancer{}, userRepo: wallet.repo(order.UserID)}

		result, err := svc.QueryAndFinalizeRefund(ctx, order.ID)
		restore()
		require.Error(t, err, queryStatus)
		require.Nil(t, result)
		require.Zero(t, wallet.deductCalls)
		require.Zero(t, wallet.restoreCalls)
		require.Equal(t, 100.0, wallet.balance)
	}

	reloaded, err := client.PaymentOrder.Get(ctx, order.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusRefundPending, reloaded.Status)
}

func createCompletedRefundableOrderForTest(t *testing.T, ctx context.Context, client *dbent.Client, suffix string) *dbent.PaymentOrder {
	t.Helper()
	user, err := client.User.Create().
		SetEmail(suffix + "@example.com").
		SetPasswordHash("hash").
		SetUsername(suffix).
		Save(ctx)
	require.NoError(t, err)
	inst, err := client.PaymentProviderInstance.Create().
		SetProviderKey(payment.TypeStripe).
		SetName(suffix + "-provider").
		SetConfig("{}").
		SetSupportedTypes("stripe").
		SetEnabled(true).
		SetRefundEnabled(true).
		Save(ctx)
	require.NoError(t, err)
	order, err := client.PaymentOrder.Create().
		SetUserID(user.ID).
		SetUserEmail(user.Email).
		SetUserName(user.Username).
		SetAmount(100).
		SetPayAmount(100).
		SetFeeRate(0).
		SetRechargeCode("REFUND-" + suffix).
		SetOutTradeNo("sub2_" + suffix).
		SetPaymentType(payment.TypeStripe).
		SetPaymentTradeNo("pi_" + suffix).
		SetOrderType(payment.OrderTypeBalance).
		SetStatus(OrderStatusCompleted).
		SetExpiresAt(time.Now().Add(time.Hour)).
		SetPaidAt(time.Now()).
		SetClientIP("127.0.0.1").
		SetSrcHost("api.example.com").
		SetProviderInstanceID(strconv.FormatInt(inst.ID, 10)).
		Save(ctx)
	require.NoError(t, err)
	return order
}

type refundAuditTestProvider struct {
	refundProviderTestDouble
	status string
	cancel context.CancelFunc
	calls  int
}

func (p *refundAuditTestProvider) Refund(ctx context.Context, _ payment.RefundRequest) (*payment.RefundResponse, error) {
	p.calls++
	if p.cancel != nil {
		p.cancel()
		return nil, ctx.Err()
	}
	return &payment.RefundResponse{Status: p.status}, nil
}

func TestRefundAuditRecovery(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		cancel, hold, unknown bool
	}{
		{"audit offline", false, false, true}, {"request canceled", true, false, true},
		{"unrecorded hold", false, true, false}, {"unknown and unrecorded hold", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			client := newPaymentConfigServiceTestClient(t)
			order := createCompletedRefundableOrderForTest(t, ctx, client, "audit")
			wallet := &refundHoldWallet{balance: 200}
			repo := wallet.repo(order.UserID)
			if tc.hold {
				repo.updateBalanceFn = func(context.Context, int64, float64) error { return errors.New("forced restore failure") }
			}
			prov := &refundAuditTestProvider{status: payment.ProviderStatusFailed}
			if tc.unknown {
				prov.status = "unknown"
			}
			attempt, cancel := context.WithCancel(ctx)
			defer cancel()
			if tc.cancel {
				prov.cancel = cancel
			} else {
				_, err := client.ExecContext(ctx, `CREATE TRIGGER fail_audit BEFORE INSERT ON payment_audit_logs
				    WHEN NEW.action IN ('REFUND_RESULT_UNKNOWN','REFUND_ROLLBACK_FAILED')
				    BEGIN SELECT RAISE(ABORT,'audit unavailable'); END`)
				require.NoError(t, err)
			}
			restore := replacePaymentProviderFactoryForTest(t, prov)
			defer restore()
			svc := &PaymentService{entClient: client, loadBalancer: &captureLoadBalancer{}, userRepo: repo}
			plan, _, err := svc.PrepareRefund(ctx, order.ID, 0, "test", false, true)
			require.NoError(t, err)
			out, err := svc.ExecuteRefund(attempt, plan)
			if tc.cancel {
				require.NoError(t, err)
				require.False(t, out.Success)
				require.NotEmpty(t, out.Warning)
				require.Equal(t, "REFUND_REVIEW_REQUIRED", out.WarningCode)
			} else {
				require.Error(t, err)
				require.Equal(t, "REFUND_REVIEW_REQUIRED", infraerrors.Reason(err))
			}
			reloaded, err := client.PaymentOrder.Get(ctx, order.ID)
			require.NoError(t, err)
			require.NotNil(t, reloaded.FailedAt)
			if tc.hold {
				require.Equal(t, OrderStatusRefundFailed, reloaded.Status)
				require.Equal(t, 100., wallet.balance)
			} else {
				require.Equal(t, OrderStatusCompleted, reloaded.Status)
				require.Equal(t, 1, wallet.restoreCalls)
				require.Equal(t, 200., wallet.balance)
			}
			retry, _, err := svc.PrepareRefund(ctx, order.ID, 0, "retry", true, true)
			require.NoError(t, err)
			_, err = svc.ExecuteRefund(ctx, retry)
			require.Equal(t, "REFUND_REVIEW_REQUIRED", infraerrors.Reason(err))
			require.Equal(t, 1, prov.calls)
			require.Equal(t, 1, wallet.deductCalls)
		})
	}
}

func TestRefundAuditRecoveryLegacyHold(t *testing.T) {
	ctx := t.Context()
	client := newPaymentConfigServiceTestClient(t)
	order := createCompletedRefundableOrderForTest(t, ctx, client, "legacy")
	_, err := client.PaymentOrder.UpdateOneID(order.ID).SetStatus(OrderStatusRefundFailed).SetFailedAt(time.Now()).Save(ctx)
	require.NoError(t, err)
	require.NoError(t, createPaymentAuditLogTx(ctx, client, order.ID, "REFUND_ROLLBACK_FAILED", map[string]any{
		"gatewayError": "payment refund failed: status failed", "balanceDeducted": 100,
	}))
	prov := &successRefundProviderTestDouble{}
	defer replacePaymentProviderFactoryForTest(t, prov)()
	wallet := &refundHoldWallet{balance: 100}
	svc := &PaymentService{entClient: client, loadBalancer: &captureLoadBalancer{}, userRepo: wallet.repo(order.UserID)}
	plan, _, err := svc.PrepareRefund(ctx, order.ID, 0, "retry", true, true)
	require.NoError(t, err)
	_, err = svc.ExecuteRefund(ctx, plan)
	require.Equal(t, "REFUND_REVIEW_REQUIRED", infraerrors.Reason(err))
	require.Zero(t, prov.refundCalls)
	require.Zero(t, wallet.deductCalls)
}

func TestRefundAuditRecoveryLegacyPending(t *testing.T) {
	for _, tc := range []struct {
		name, detail, outcome string
		allow                 bool
	}{
		{"returned", `{"deductionRollbackOK":true}`, payment.ProviderStatusFailed, true},
		{"unknown", `{"deductionRollbackOK":true}`, "unknown", false},
		{"unreturned", `{"deductionRollbackOK":false}`, payment.ProviderStatusFailed, false},
		{"missing", "", payment.ProviderStatusFailed, false},
		{"unspecified", "{}", payment.ProviderStatusFailed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			client := newPaymentConfigServiceTestClient(t)
			order := createPendingRefundOrderWithDetailForTest(t, ctx, client, "legacy", tc.detail)
			if tc.detail == "" {
				_, err := client.PaymentAuditLog.Delete().Where(paymentauditlog.OrderIDEQ(strconv.FormatInt(order.ID, 10))).Exec(ctx)
				require.NoError(t, err)
			}
			wallet := &refundHoldWallet{balance: 200}
			svc := &PaymentService{entClient: client, loadBalancer: &captureLoadBalancer{}, userRepo: wallet.repo(order.UserID)}
			defer replacePaymentProviderFactoryForTest(t, &pendingRefundProviderTestDouble{queryStatus: tc.outcome})()
			result, err := svc.QueryAndFinalizeRefund(ctx, order.ID)
			require.NoError(t, err)
			require.False(t, result.Success)
			if !tc.allow {
				require.Equal(t, "REFUND_REVIEW_REQUIRED", result.WarningCode)
				require.NotEmpty(t, result.Warning)
			}
			require.Zero(t, wallet.restoreCalls)
			require.Zero(t, wallet.deductCalls)
			prov := &successRefundProviderTestDouble{}
			defer replacePaymentProviderFactoryForTest(t, prov)()
			plan, _, err := svc.PrepareRefund(ctx, order.ID, 0, "retry", true, true)
			require.NoError(t, err)
			_, err = svc.ExecuteRefund(ctx, plan)
			if tc.allow {
				require.NoError(t, err)
				require.Equal(t, 1, prov.refundCalls)
				require.Equal(t, 1, wallet.deductCalls)
				require.Equal(t, 100., wallet.balance)
			} else {
				require.Equal(t, "REFUND_REVIEW_REQUIRED", infraerrors.Reason(err))
				require.Zero(t, prov.refundCalls)
				require.Zero(t, wallet.deductCalls)
			}
		})
	}
}

func TestRefundAuditRecoveryHoldTerms(t *testing.T) {
	for _, tc := range []struct {
		name          string
		first, second float64
		deduct, allow bool
	}{
		{"same amount", 100, 100, true, true},
		{"same partial", 60, 60, true, true},
		{"full to partial", 100, 60, true, false},
		{"partial to full", 60, 100, true, false},
		{"different partial", 60, 40, true, false},
		{"no further deduction", 100, 100, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			client := newPaymentConfigServiceTestClient(t)
			order := createCompletedRefundableOrderForTest(t, ctx, client, "terms")
			wallet := &refundHoldWallet{balance: 200}
			repo := wallet.repo(order.UserID)
			repo.updateBalanceFn = func(context.Context, int64, float64) error { return errors.New("restore failed") }
			prov := &refundAuditTestProvider{status: payment.ProviderStatusFailed}
			defer replacePaymentProviderFactoryForTest(t, prov)()
			svc := &PaymentService{entClient: client, loadBalancer: &captureLoadBalancer{}, userRepo: repo}
			run := func(amount float64, deduct bool) error {
				p, _, e := svc.PrepareRefund(ctx, order.ID, amount, "review", true, deduct)
				require.NoError(t, e)
				_, e = svc.ExecuteRefund(ctx, p)
				return e
			}
			require.Error(t, run(tc.first, true))
			prov.status = payment.ProviderStatusSuccess
			err := run(tc.second, tc.deduct)
			if tc.allow {
				require.NoError(t, err)
				require.Equal(t, 2, prov.calls)
			} else {
				require.Equal(t, "REFUND_REVIEW_REQUIRED", infraerrors.Reason(err))
				require.Equal(t, 1, prov.calls)
				now, e := client.PaymentOrder.Get(ctx, order.ID)
				require.NoError(t, e)
				require.Equal(t, OrderStatusRefundFailed, now.Status)
			}
			require.Equal(t, 1, wallet.deductCalls)
			require.Equal(t, 200-tc.first, wallet.balance)
		})
	}
}

func TestRefundAuditRecoveryInheritedPending(t *testing.T) {
	for _, tc := range []struct {
		name, outcome string
		legacy        bool
	}{
		{"declined", payment.ProviderStatusFailed, false},
		{"legacy zero amount", payment.ProviderStatusFailed, true},
		{"unknown", "unknown", false},
		{"succeeded", payment.ProviderStatusSuccess, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			client := newPaymentConfigServiceTestClient(t)
			order := createCompletedRefundableOrderForTest(t, ctx, client, "retry-pending")
			wallet := &refundHoldWallet{balance: 60}
			repo := wallet.repo(order.UserID)
			restoreBalance := repo.updateBalanceFn
			repo.updateBalanceFn = func(context.Context, int64, float64) error { return errors.New("return failed") }
			svc := &PaymentService{entClient: client, loadBalancer: &captureLoadBalancer{}, userRepo: repo}
			approve := func() error {
				p, _, e := svc.PrepareRefund(ctx, order.ID, 100, "manual", true, true)
				require.NoError(t, e)
				_, e = svc.ExecuteRefund(ctx, p)
				return e
			}
			defer replacePaymentProviderFactoryForTest(t, &refundAuditTestProvider{status: payment.ProviderStatusFailed})()
			require.Error(t, approve())
			require.Zero(t, wallet.balance)
			repo.updateBalanceFn = restoreBalance
			wallet.balance = 40
			prov := &pendingRefundProviderTestDouble{queryStatus: tc.outcome}
			defer replacePaymentProviderFactoryForTest(t, prov)()
			require.NoError(t, approve())
			detail, err := svc.latestRefundPendingDetail(ctx, order.ID)
			require.NoError(t, err)
			require.Equal(t, 100., detail.RefundAmount)
			require.Equal(t, 60., detail.CarriedBalance)
			require.Zero(t, detail.BalanceDeducted)
			if tc.legacy {
				_, err = client.PaymentAuditLog.Update().Where(paymentauditlog.OrderIDEQ(strconv.FormatInt(order.ID, 10)), paymentauditlog.ActionEQ("REFUND_PENDING")).SetDetail(`{"refundAmount":100,"deductionHeld":true,"deductionType":"balance","balanceDeducted":0}`).Save(ctx)
				require.NoError(t, err)
			}
			result, err := svc.QueryAndFinalizeRefund(ctx, order.ID)
			require.NoError(t, err)
			require.Equal(t, tc.outcome == payment.ProviderStatusSuccess, result.Success)
			if !result.Success {
				require.Equal(t, "REFUND_REVIEW_REQUIRED", result.WarningCode)
			}
			_, err = svc.QueryAndFinalizeRefund(ctx, order.ID)
			require.Equal(t, "INVALID_STATUS", infraerrors.Reason(err))
			require.Zero(t, countRefundAuditsForTest(t, ctx, client, order.ID, "REFUND_DECLINED_RESTORED"))
			require.Equal(t, 1, wallet.deductCalls)
			require.Zero(t, wallet.restoreCalls)
			require.Equal(t, 40., wallet.balance)
		})
	}
}

func TestRefundAuditRecoveryExplicitNoDebit(t *testing.T) {
	ctx := t.Context()
	client := newPaymentConfigServiceTestClient(t)
	order := createPendingRefundOrderWithDetailForTest(t, ctx, client, "no-debit", `{"deductionHeld":true,"deductionType":"none","balanceDeducted":0}`)
	wallet := &refundHoldWallet{balance: 100}
	svc := &PaymentService{entClient: client, loadBalancer: &captureLoadBalancer{}, userRepo: wallet.repo(order.UserID)}
	defer replacePaymentProviderFactoryForTest(t, &pendingRefundProviderTestDouble{queryStatus: payment.ProviderStatusFailed})()
	result, err := svc.QueryAndFinalizeRefund(ctx, order.ID)
	require.NoError(t, err)
	require.Empty(t, result.WarningCode)
	require.Equal(t, 1, countRefundAuditsForTest(t, ctx, client, order.ID, "REFUND_DECLINED_NO_DEBIT"))
	require.Zero(t, countRefundAuditsForTest(t, ctx, client, order.ID, "REFUND_DECLINED_RESTORED"))
	require.Zero(t, wallet.restoreCalls)
	require.Equal(t, 100., wallet.balance)
}

type switchedRefundAttempt struct {
	refundProviderTestDouble
	beforeReply func()
	status      string
}

func (p *switchedRefundAttempt) QueryRefund(context.Context, payment.RefundQueryRequest) (*payment.RefundResponse, error) {
	p.beforeReply()
	return &payment.RefundResponse{RefundID: "same", Status: p.status}, nil
}

func TestRefundAuditRecoveryStaleAttempt(t *testing.T) {
	for _, status := range []string{payment.ProviderStatusSuccess, payment.ProviderStatusFailed, "unknown", payment.ProviderStatusPending} {
		t.Run(status, func(t *testing.T) {
			ctx := t.Context()
			client := newPaymentConfigServiceTestClient(t)
			const detail = `{"refundID":"same","deductionHeld":true,"deductionType":"balance","balanceDeducted":60}`
			order := createPendingRefundOrderWithDetailForTest(t, ctx, client, "overlap", detail)
			wallet := &refundHoldWallet{balance: 40}
			svc := &PaymentService{entClient: client, loadBalancer: &captureLoadBalancer{}, userRepo: wallet.repo(order.UserID)}
			original, err := svc.latestRefundPendingDetail(ctx, order.ID)
			require.NoError(t, err)
			prov := &switchedRefundAttempt{status: status, beforeReply: func() {
				// A new attempt has exactly the same timestamps and amounts.
				_, e := client.PaymentAuditLog.Create().SetOrderID(strconv.FormatInt(order.ID, 10)).SetAction("REFUND_PENDING").
					SetCreatedAt(original.requestedAt).SetDetail(detail).SetOperator("admin").Save(ctx)
				require.NoError(t, e)
			}}
			defer replacePaymentProviderFactoryForTest(t, prov)()
			_, err = svc.QueryAndFinalizeRefund(ctx, order.ID)
			require.Equal(t, "CONFLICT", infraerrors.Reason(err))
			live, err := client.PaymentOrder.Get(ctx, order.ID)
			require.NoError(t, err)
			require.Equal(t, OrderStatusRefundPending, live.Status)
			require.Zero(t, wallet.deductCalls)
			require.Zero(t, wallet.restoreCalls)
			require.Equal(t, 40., wallet.balance)
			for _, action := range []string{"REFUND_SUCCESS", "REFUND_FAILED", "REFUND_QUERY_PENDING"} {
				require.Zero(t, countRefundAuditsForTest(t, ctx, client, order.ID, action))
			}
			prov.beforeReply = func() {}
			prov.status = payment.ProviderStatusSuccess
			result, err := svc.QueryAndFinalizeRefund(ctx, order.ID)
			require.NoError(t, err)
			require.True(t, result.Success)
			require.Equal(t, 40., wallet.balance)
		})
	}
}

type refundSubscriptionFailure struct {
	UserSubscriptionRepository
	revoke bool
	fail   func() error
}

func (r *refundSubscriptionFailure) GetByIDForUpdate(context.Context, int64) (*UserSubscription, error) {
	if r.revoke {
		return &UserSubscription{ExpiresAt: time.Now().Add(time.Hour)}, nil
	}
	return nil, r.fail()
}

func (r *refundSubscriptionFailure) GetByID(context.Context, int64) (*UserSubscription, error) {
	return nil, r.fail()
}

func TestRefundSubscriptionDeductionFailureRequiresVerifiedRestore(t *testing.T) {
	for _, tc := range []struct {
		name   string
		revoke bool
		raced  bool
	}{
		{"adjust", false, false}, {"revoke", true, false},
		{"adjust with conflicting status", false, true}, {"revoke with conflicting status", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			client := newPaymentConfigServiceTestClient(t)
			order := createCompletedRefundableOrderForTest(t, ctx, client, "sub-restore")
			order, err := client.PaymentOrder.UpdateOneID(order.ID).SetOrderType(payment.OrderTypeSubscription).Save(ctx)
			require.NoError(t, err)
			prov := &pendingRefundProviderTestDouble{}
			defer replacePaymentProviderFactoryForTest(t, prov)()
			repo := &refundSubscriptionFailure{revoke: tc.revoke, fail: func() error {
				if tc.raced {
					// A concurrent status change must not be overwritten or reported as a routine deduction failure.
					require.NoError(t, client.PaymentOrder.UpdateOneID(order.ID).SetStatus(OrderStatusRefundPending).Exec(ctx))
				}
				return errors.New("subscription update unavailable")
			}}
			svc := &PaymentService{entClient: client, subscriptionSvc: &SubscriptionService{userSubRepo: repo}}
			result, err := svc.ExecuteRefund(ctx, &RefundPlan{OrderID: order.ID, Order: order,
				DeductionType: payment.DeductionTypeSubscription, SubscriptionID: 7, SubDaysToDeduct: 2})
			require.Error(t, err)
			require.Nil(t, result)
			require.Zero(t, prov.refundCalls)
			current, reloadErr := client.PaymentOrder.Get(ctx, order.ID)
			require.NoError(t, reloadErr)
			if tc.raced {
				require.Equal(t, OrderStatusRefundPending, current.Status)
				require.Equal(t, "REFUND_REVIEW_REQUIRED", infraerrors.Reason(err))
			} else {
				require.Equal(t, OrderStatusCompleted, current.Status)
				if tc.revoke {
					require.ErrorContains(t, err, "revoke subscription")
				} else {
					require.ErrorIs(t, err, ErrSubscriptionNotFound)
				}
			}
		})
	}
}
