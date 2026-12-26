//go:build unit

package service

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/stretchr/testify/require"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	_ "modernc.org/sqlite"
)

type paymentOrderLifecycleQueryProvider struct {
	key               string
	lastQueryTradeNo  string
	lastCancelTradeNo string
	queryCalls        int
	cancelCalls       int
	responses         []*payment.QueryOrderResponse
	resp              *payment.QueryOrderResponse
	queryErr          error
	onQuery           func()
	onCancel          func() error
}

type paymentOrderLifecycleRedeemRepo struct {
	codesByCode map[string]*RedeemCode
	useCalls    []struct {
		id     int64
		userID int64
	}
}

func (p *paymentOrderLifecycleQueryProvider) Name() string {
	return "payment-order-lifecycle-query-provider"
}

func (p *paymentOrderLifecycleQueryProvider) ProviderKey() string {
	if p.key != "" {
		return p.key
	}
	return payment.TypeAlipay
}

func (p *paymentOrderLifecycleQueryProvider) SupportedTypes() []payment.PaymentType {
	return []payment.PaymentType{p.ProviderKey()}
}

func (p *paymentOrderLifecycleQueryProvider) CreatePayment(context.Context, payment.CreatePaymentRequest) (*payment.CreatePaymentResponse, error) {
	panic("unexpected call")
}

func (p *paymentOrderLifecycleQueryProvider) QueryOrder(_ context.Context, tradeNo string) (*payment.QueryOrderResponse, error) {
	p.lastQueryTradeNo = tradeNo
	p.queryCalls++
	if p.onQuery != nil {
		p.onQuery()
	}
	if p.queryErr != nil {
		return nil, p.queryErr
	}
	if len(p.responses) > 0 {
		resp := p.responses[0]
		if len(p.responses) > 1 {
			p.responses = p.responses[1:]
		}
		return resp, nil
	}
	return p.resp, nil
}

func (p *paymentOrderLifecycleQueryProvider) VerifyNotification(context.Context, string, map[string]string) (*payment.PaymentNotification, error) {
	panic("unexpected call")
}

func (p *paymentOrderLifecycleQueryProvider) Refund(context.Context, payment.RefundRequest) (*payment.RefundResponse, error) {
	panic("unexpected call")
}

func (p *paymentOrderLifecycleQueryProvider) CancelPayment(_ context.Context, tradeNo string) error {
	p.lastCancelTradeNo = tradeNo
	p.cancelCalls++
	if p.onCancel != nil {
		return p.onCancel()
	}
	return nil
}

func (r *paymentOrderLifecycleRedeemRepo) Create(context.Context, *RedeemCode) error {
	panic("unexpected call")
}

func (r *paymentOrderLifecycleRedeemRepo) CreateBatch(context.Context, []RedeemCode) error {
	panic("unexpected call")
}

func (r *paymentOrderLifecycleRedeemRepo) GetByID(_ context.Context, id int64) (*RedeemCode, error) {
	for _, code := range r.codesByCode {
		if code.ID != id {
			continue
		}
		cloned := *code
		return &cloned, nil
	}
	return nil, ErrRedeemCodeNotFound
}

func (r *paymentOrderLifecycleRedeemRepo) GetByCode(_ context.Context, code string) (*RedeemCode, error) {
	redeemCode, ok := r.codesByCode[code]
	if !ok {
		return nil, ErrRedeemCodeNotFound
	}
	cloned := *redeemCode
	return &cloned, nil
}

func (r *paymentOrderLifecycleRedeemRepo) Update(context.Context, *RedeemCode) error {
	panic("unexpected call")
}

func (r *paymentOrderLifecycleRedeemRepo) BatchUpdate(context.Context, []int64, RedeemCodeBatchUpdateFields) (int64, error) {
	panic("unexpected call")
}

func (r *paymentOrderLifecycleRedeemRepo) Delete(context.Context, int64) error {
	panic("unexpected call")
}

func (r *paymentOrderLifecycleRedeemRepo) Use(_ context.Context, id, userID int64) error {
	for code, redeemCode := range r.codesByCode {
		if redeemCode.ID != id {
			continue
		}
		now := time.Now().UTC()
		redeemCode.Status = StatusUsed
		redeemCode.UsedBy = &userID
		redeemCode.UsedAt = &now
		r.codesByCode[code] = redeemCode
		r.useCalls = append(r.useCalls, struct {
			id     int64
			userID int64
		}{id: id, userID: userID})
		return nil
	}
	return ErrRedeemCodeNotFound
}

func (r *paymentOrderLifecycleRedeemRepo) List(context.Context, pagination.PaginationParams) ([]RedeemCode, *pagination.PaginationResult, error) {
	panic("unexpected call")
}

func (r *paymentOrderLifecycleRedeemRepo) ListWithFilters(context.Context, pagination.PaginationParams, string, string, string) ([]RedeemCode, *pagination.PaginationResult, error) {
	panic("unexpected call")
}

func (r *paymentOrderLifecycleRedeemRepo) ListByUser(context.Context, int64, int) ([]RedeemCode, error) {
	panic("unexpected call")
}

func (r *paymentOrderLifecycleRedeemRepo) ListByUserPaginated(context.Context, int64, pagination.PaginationParams, string) ([]RedeemCode, *pagination.PaginationResult, error) {
	panic("unexpected call")
}

func (r *paymentOrderLifecycleRedeemRepo) SumPositiveBalanceByUser(context.Context, int64) (float64, error) {
	panic("unexpected call")
}

func TestVerifyOrderByOutTradeNoBackfillsTradeNoFromPaidQuery(t *testing.T) {
	ctx := context.Background()
	client := newPaymentOrderLifecycleTestClient(t)

	user, err := client.User.Create().
		SetEmail("checkpaid@example.com").
		SetPasswordHash("hash").
		SetUsername("checkpaid-user").
		Save(ctx)
	require.NoError(t, err)

	order, err := client.PaymentOrder.Create().
		SetUserID(user.ID).
		SetUserEmail(user.Email).
		SetUserName(user.Username).
		SetAmount(88).
		SetPayAmount(88).
		SetFeeRate(0).
		SetRechargeCode("CHECKPAID-UPSTREAM-TRADE-NO").
		SetOutTradeNo("sub2_checkpaid_trade_no_missing").
		SetPaymentType(payment.TypeAlipay).
		SetPaymentTradeNo("").
		SetOrderType(payment.OrderTypeBalance).
		SetStatus(OrderStatusPending).
		SetExpiresAt(time.Now().Add(time.Hour)).
		SetClientIP("127.0.0.1").
		SetSrcHost("api.example.com").
		Save(ctx)
	require.NoError(t, err)

	userRepo := &mockUserRepo{
		getByIDUser: &User{
			ID:       user.ID,
			Email:    user.Email,
			Username: user.Username,
			Balance:  0,
		},
	}
	userRepo.updateBalanceFn = func(ctx context.Context, id int64, amount float64) error {
		require.Equal(t, user.ID, id)
		if userRepo.getByIDUser != nil {
			userRepo.getByIDUser.Balance += amount
		}
		return nil
	}
	redeemRepo := &paymentOrderLifecycleRedeemRepo{
		codesByCode: map[string]*RedeemCode{
			order.RechargeCode: {
				ID:     1,
				Code:   order.RechargeCode,
				Type:   RedeemTypeBalance,
				Value:  order.Amount,
				Status: StatusUnused,
			},
		},
	}
	redeemService := NewRedeemService(
		redeemRepo,
		userRepo,
		nil,
		nil,
		nil,
		client,
		nil,
		nil,
	)
	registry := payment.NewRegistry()
	provider := &paymentOrderLifecycleQueryProvider{
		resp: &payment.QueryOrderResponse{
			TradeNo: "upstream-trade-123",
			Status:  payment.ProviderStatusPaid,
			Amount:  88,
		},
	}
	registry.Register(provider)

	svc := &PaymentService{
		entClient:       client,
		registry:        registry,
		redeemService:   redeemService,
		userRepo:        userRepo,
		providersLoaded: true,
	}

	got, err := svc.VerifyOrderByOutTradeNo(ctx, order.OutTradeNo, user.ID)
	require.NoError(t, err)
	require.Equal(t, order.OutTradeNo, provider.lastQueryTradeNo)
	require.Equal(t, OrderStatusCompleted, got.Status)
	require.Equal(t, "upstream-trade-123", got.PaymentTradeNo)

	reloaded, err := client.PaymentOrder.Get(ctx, order.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusCompleted, reloaded.Status)
	require.Equal(t, "upstream-trade-123", reloaded.PaymentTradeNo)

	require.Equal(t, 88.0, userRepo.getByIDUser.Balance)
	require.Len(t, redeemRepo.useCalls, 1)
	require.Equal(t, int64(1), redeemRepo.useCalls[0].id)
	require.Equal(t, user.ID, redeemRepo.useCalls[0].userID)
}

func TestVerifyOrderByOutTradeNoRetriesZeroAmountPaidQueryOnce(t *testing.T) {
	ctx := context.Background()
	client := newPaymentOrderLifecycleTestClient(t)

	user, err := client.User.Create().
		SetEmail("checkpaid-retry@example.com").
		SetPasswordHash("hash").
		SetUsername("checkpaid-retry-user").
		Save(ctx)
	require.NoError(t, err)

	order, err := client.PaymentOrder.Create().
		SetUserID(user.ID).
		SetUserEmail(user.Email).
		SetUserName(user.Username).
		SetAmount(88).
		SetPayAmount(88).
		SetFeeRate(0).
		SetRechargeCode("CHECKPAID-UPSTREAM-RETRY").
		SetOutTradeNo("sub2_checkpaid_retry_zero_amount").
		SetPaymentType(payment.TypeAlipay).
		SetPaymentTradeNo("").
		SetOrderType(payment.OrderTypeBalance).
		SetStatus(OrderStatusPending).
		SetExpiresAt(time.Now().Add(time.Hour)).
		SetClientIP("127.0.0.1").
		SetSrcHost("api.example.com").
		Save(ctx)
	require.NoError(t, err)

	userRepo := &mockUserRepo{
		getByIDUser: &User{
			ID:       user.ID,
			Email:    user.Email,
			Username: user.Username,
			Balance:  0,
		},
	}
	userRepo.updateBalanceFn = func(ctx context.Context, id int64, amount float64) error {
		require.Equal(t, user.ID, id)
		if userRepo.getByIDUser != nil {
			userRepo.getByIDUser.Balance += amount
		}
		return nil
	}
	redeemRepo := &paymentOrderLifecycleRedeemRepo{
		codesByCode: map[string]*RedeemCode{
			order.RechargeCode: {
				ID:     1,
				Code:   order.RechargeCode,
				Type:   RedeemTypeBalance,
				Value:  order.Amount,
				Status: StatusUnused,
			},
		},
	}
	redeemService := NewRedeemService(
		redeemRepo,
		userRepo,
		nil,
		nil,
		nil,
		client,
		nil,
		nil,
	)
	registry := payment.NewRegistry()
	provider := &paymentOrderLifecycleQueryProvider{
		responses: []*payment.QueryOrderResponse{
			{
				TradeNo: "upstream-trade-zero",
				Status:  payment.ProviderStatusPaid,
				Amount:  0,
			},
			{
				TradeNo: "upstream-trade-retry",
				Status:  payment.ProviderStatusPaid,
				Amount:  88,
			},
		},
	}
	registry.Register(provider)

	svc := &PaymentService{
		entClient:       client,
		registry:        registry,
		redeemService:   redeemService,
		userRepo:        userRepo,
		providersLoaded: true,
	}

	got, err := svc.VerifyOrderByOutTradeNo(ctx, order.OutTradeNo, user.ID)
	require.NoError(t, err)
	require.Equal(t, 2, provider.queryCalls)
	require.Equal(t, OrderStatusCompleted, got.Status)
	require.Equal(t, "upstream-trade-retry", got.PaymentTradeNo)
}

func TestVerifyOrderByOutTradeNoRejectsPaidQueryWithZeroAmount(t *testing.T) {
	ctx := context.Background()
	client := newPaymentOrderLifecycleTestClient(t)

	user, err := client.User.Create().
		SetEmail("checkpaid-zero-amount@example.com").
		SetPasswordHash("hash").
		SetUsername("checkpaid-zero-amount-user").
		Save(ctx)
	require.NoError(t, err)

	order, err := client.PaymentOrder.Create().
		SetUserID(user.ID).
		SetUserEmail(user.Email).
		SetUserName(user.Username).
		SetAmount(88).
		SetPayAmount(88).
		SetFeeRate(0).
		SetRechargeCode("CHECKPAID-ZERO-AMOUNT").
		SetOutTradeNo("sub2_checkpaid_zero_amount").
		SetPaymentType(payment.TypeAlipay).
		SetPaymentTradeNo("").
		SetOrderType(payment.OrderTypeBalance).
		SetStatus(OrderStatusPending).
		SetExpiresAt(time.Now().Add(time.Hour)).
		SetClientIP("127.0.0.1").
		SetSrcHost("api.example.com").
		Save(ctx)
	require.NoError(t, err)

	userRepo := &mockUserRepo{
		getByIDUser: &User{
			ID:       user.ID,
			Email:    user.Email,
			Username: user.Username,
			Balance:  0,
		},
	}
	redeemRepo := &paymentOrderLifecycleRedeemRepo{
		codesByCode: map[string]*RedeemCode{
			order.RechargeCode: {
				ID:     1,
				Code:   order.RechargeCode,
				Type:   RedeemTypeBalance,
				Value:  order.Amount,
				Status: StatusUnused,
			},
		},
	}
	redeemService := NewRedeemService(
		redeemRepo,
		userRepo,
		nil,
		nil,
		nil,
		client,
		nil,
		nil,
	)
	registry := payment.NewRegistry()
	provider := &paymentOrderLifecycleQueryProvider{
		resp: &payment.QueryOrderResponse{
			TradeNo: "upstream-trade-zero",
			Status:  payment.ProviderStatusPaid,
			Amount:  0,
		},
	}
	registry.Register(provider)

	svc := &PaymentService{
		entClient:       client,
		registry:        registry,
		redeemService:   redeemService,
		userRepo:        userRepo,
		providersLoaded: true,
	}

	got, err := svc.VerifyOrderByOutTradeNo(ctx, order.OutTradeNo, user.ID)
	require.NoError(t, err)
	require.Equal(t, order.OutTradeNo, provider.lastQueryTradeNo)
	require.Equal(t, OrderStatusPending, got.Status)
	require.Empty(t, got.PaymentTradeNo)

	reloaded, err := client.PaymentOrder.Get(ctx, order.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPending, reloaded.Status)
	require.Empty(t, reloaded.PaymentTradeNo)

	require.Equal(t, 0.0, userRepo.getByIDUser.Balance)
	require.Empty(t, redeemRepo.useCalls)
}

func TestVerifyOrderByOutTradeNoDoesNotCancelUnpaidUpstreamOrder(t *testing.T) {
	ctx := context.Background()
	client := newPaymentOrderLifecycleTestClient(t)

	user, err := client.User.Create().
		SetEmail("checkpaid-pending@example.com").
		SetPasswordHash("hash").
		SetUsername("checkpaid-pending-user").
		Save(ctx)
	require.NoError(t, err)

	order, err := client.PaymentOrder.Create().
		SetUserID(user.ID).
		SetUserEmail(user.Email).
		SetUserName(user.Username).
		SetAmount(88).
		SetPayAmount(88).
		SetFeeRate(0).
		SetRechargeCode("CHECKPAID-PENDING").
		SetOutTradeNo("sub2_checkpaid_pending").
		SetPaymentType(payment.TypeAlipay).
		SetPaymentTradeNo("").
		SetOrderType(payment.OrderTypeBalance).
		SetStatus(OrderStatusPending).
		SetExpiresAt(time.Now().Add(time.Hour)).
		SetClientIP("127.0.0.1").
		SetSrcHost("api.example.com").
		Save(ctx)
	require.NoError(t, err)

	registry := payment.NewRegistry()
	provider := &paymentOrderLifecycleQueryProvider{
		resp: &payment.QueryOrderResponse{
			TradeNo: order.OutTradeNo,
			Status:  payment.ProviderStatusPending,
			Amount:  0,
		},
	}
	registry.Register(provider)

	svc := &PaymentService{
		entClient:       client,
		registry:        registry,
		providersLoaded: true,
	}

	got, err := svc.VerifyOrderByOutTradeNo(ctx, order.OutTradeNo, user.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPending, got.Status)
	require.Equal(t, order.OutTradeNo, provider.lastQueryTradeNo)
	require.Zero(t, provider.cancelCalls)

	reloaded, err := client.PaymentOrder.Get(ctx, order.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPending, reloaded.Status)
}

func TestCancelOrderStillClosesUnpaidUpstreamOrder(t *testing.T) {
	ctx := context.Background()
	client := newPaymentOrderLifecycleTestClient(t)

	user, err := client.User.Create().
		SetEmail("cancel-pending@example.com").
		SetPasswordHash("hash").
		SetUsername("cancel-pending-user").
		Save(ctx)
	require.NoError(t, err)

	order, err := client.PaymentOrder.Create().
		SetUserID(user.ID).
		SetUserEmail(user.Email).
		SetUserName(user.Username).
		SetAmount(88).
		SetPayAmount(88).
		SetFeeRate(0).
		SetRechargeCode("CANCEL-PENDING").
		SetOutTradeNo("sub2_cancel_pending").
		SetPaymentType(payment.TypeAlipay).
		SetPaymentTradeNo("").
		SetOrderType(payment.OrderTypeBalance).
		SetStatus(OrderStatusPending).
		SetExpiresAt(time.Now().Add(time.Hour)).
		SetClientIP("127.0.0.1").
		SetSrcHost("api.example.com").
		Save(ctx)
	require.NoError(t, err)

	registry := payment.NewRegistry()
	provider := &paymentOrderLifecycleQueryProvider{
		resp: &payment.QueryOrderResponse{
			TradeNo: order.OutTradeNo,
			Status:  payment.ProviderStatusPending,
			Amount:  0,
		},
	}
	registry.Register(provider)

	svc := &PaymentService{
		entClient:       client,
		registry:        registry,
		providersLoaded: true,
	}

	outcome, err := svc.CancelOrder(ctx, order.ID, user.ID)
	require.NoError(t, err)
	require.Equal(t, checkPaidResultCancelled, outcome)
	require.Equal(t, order.OutTradeNo, provider.lastCancelTradeNo)
	require.Equal(t, 1, provider.cancelCalls)

	reloaded, err := client.PaymentOrder.Get(ctx, order.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusCancelled, reloaded.Status)
}

func TestReconcilePendingPaymentOrdersBackfillsPaidOrder(t *testing.T) {
	ctx := context.Background()
	client := newPaymentOrderLifecycleTestClient(t)

	user, err := client.User.Create().
		SetEmail("wxpay-reconcile@example.com").
		SetPasswordHash("hash").
		SetUsername("wxpay-reconcile-user").
		Save(ctx)
	require.NoError(t, err)

	order, err := client.PaymentOrder.Create().
		SetUserID(user.ID).
		SetUserEmail(user.Email).
		SetUserName(user.Username).
		SetAmount(50).
		SetPayAmount(50).
		SetFeeRate(0).
		SetRechargeCode("WXPAY-RECONCILE").
		SetOutTradeNo("sub2_wxpay_reconcile").
		SetPaymentType(payment.TypeWxpay).
		SetPaymentTradeNo("").
		SetOrderType(payment.OrderTypeBalance).
		SetStatus(OrderStatusPending).
		SetExpiresAt(time.Now().Add(time.Hour)).
		SetClientIP("127.0.0.1").
		SetSrcHost("api.example.com").
		Save(ctx)
	require.NoError(t, err)

	userRepo := &mockUserRepo{
		getByIDUser: &User{
			ID:       user.ID,
			Email:    user.Email,
			Username: user.Username,
			Balance:  0,
		},
	}
	userRepo.updateBalanceFn = func(ctx context.Context, id int64, amount float64) error {
		require.Equal(t, user.ID, id)
		if userRepo.getByIDUser != nil {
			userRepo.getByIDUser.Balance += amount
		}
		return nil
	}
	redeemRepo := &paymentOrderLifecycleRedeemRepo{
		codesByCode: map[string]*RedeemCode{
			order.RechargeCode: {
				ID:     1,
				Code:   order.RechargeCode,
				Type:   RedeemTypeBalance,
				Value:  order.Amount,
				Status: StatusUnused,
			},
		},
	}
	redeemService := NewRedeemService(
		redeemRepo,
		userRepo,
		nil,
		nil,
		nil,
		client,
		nil,
		nil,
	)
	registry := payment.NewRegistry()
	provider := &paymentOrderLifecycleQueryProvider{
		key: payment.TypeWxpay,
		resp: &payment.QueryOrderResponse{
			TradeNo: "wxpay-upstream-trade-123",
			Status:  payment.ProviderStatusPaid,
			Amount:  50,
			Metadata: map[string]string{
				"trade_state": "SUCCESS",
			},
		},
	}
	registry.Register(provider)

	svc := &PaymentService{
		entClient:       client,
		registry:        registry,
		redeemService:   redeemService,
		userRepo:        userRepo,
		providersLoaded: true,
	}

	recovered, err := svc.ReconcilePendingPaymentOrders(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, recovered)
	require.Equal(t, order.OutTradeNo, provider.lastQueryTradeNo)
	require.Zero(t, provider.cancelCalls)

	reloaded, err := client.PaymentOrder.Get(ctx, order.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusCompleted, reloaded.Status)
	require.Equal(t, "wxpay-upstream-trade-123", reloaded.PaymentTradeNo)
	require.Equal(t, 50.0, userRepo.getByIDUser.Balance)
	require.Len(t, redeemRepo.useCalls, 1)
}

func TestReconcilePendingPaymentOrdersQueriesAlipayOrder(t *testing.T) {
	ctx := context.Background()
	client := newPaymentOrderLifecycleTestClient(t)

	user, err := client.User.Create().
		SetEmail("alipay-reconcile@example.com").
		SetPasswordHash("hash").
		SetUsername("alipay-reconcile-user").
		Save(ctx)
	require.NoError(t, err)

	order, err := client.PaymentOrder.Create().
		SetUserID(user.ID).
		SetUserEmail(user.Email).
		SetUserName(user.Username).
		SetAmount(50).
		SetPayAmount(50).
		SetFeeRate(0).
		SetRechargeCode("ALIPAY-RECONCILE").
		SetOutTradeNo("sub2_alipay_reconcile").
		SetPaymentType(payment.TypeAlipay).
		SetPaymentTradeNo("").
		SetOrderType(payment.OrderTypeBalance).
		SetStatus(OrderStatusPending).
		SetExpiresAt(time.Now().Add(time.Hour)).
		SetClientIP("127.0.0.1").
		SetSrcHost("api.example.com").
		Save(ctx)
	require.NoError(t, err)

	registry := payment.NewRegistry()
	provider := &paymentOrderLifecycleQueryProvider{
		key: payment.TypeAlipay,
		resp: &payment.QueryOrderResponse{
			TradeNo: order.OutTradeNo,
			Status:  payment.ProviderStatusPending,
		},
	}
	registry.Register(provider)

	svc := &PaymentService{
		entClient:       client,
		registry:        registry,
		providersLoaded: true,
	}

	recovered, err := svc.ReconcilePendingPaymentOrders(ctx)
	require.NoError(t, err)
	require.Zero(t, recovered)
	require.Equal(t, 1, provider.queryCalls)
	require.Equal(t, order.OutTradeNo, provider.lastQueryTradeNo)
}

func TestReconcilePendingPaymentOrders_OneCentOffsetFulfillsAndMismatchDoesNotCountRecovered(t *testing.T) {
	ctx := context.Background()
	client := newPaymentOrderLifecycleTestClient(t)

	user, err := client.User.Create().
		SetEmail("reconcile-tolerance@example.com").
		SetPasswordHash("hash").
		SetUsername("reconcile-tolerance-user").
		Save(ctx)
	require.NoError(t, err)

	// Order 1: expected 20.00, upstream paid 20.01 (exact 1-cent float boundary #9521) -> fulfills.
	orderOK, err := client.PaymentOrder.Create().
		SetUserID(user.ID).
		SetUserEmail(user.Email).
		SetUserName(user.Username).
		SetAmount(20).
		SetPayAmount(20.00).
		SetFeeRate(0).
		SetRechargeCode("WXPAY-2001").
		SetOutTradeNo("sub2_wxpay_2001").
		SetPaymentType(payment.TypeWxpay).
		SetPaymentTradeNo("").
		SetOrderType(payment.OrderTypeBalance).
		SetStatus(OrderStatusPending).
		SetExpiresAt(time.Now().Add(time.Hour)).
		SetClientIP("127.0.0.1").
		SetSrcHost("api.example.com").
		Save(ctx)
	require.NoError(t, err)

	// Order 2: expected 20.00, upstream paid 15.00 (true mismatch) -> must NOT count as recovered,
	// and CancelOrder must NOT cancel an order that upstream reports as paid.
	orderMismatch, err := client.PaymentOrder.Create().
		SetUserID(user.ID).
		SetUserEmail(user.Email).
		SetUserName(user.Username).
		SetAmount(20).
		SetPayAmount(20.00).
		SetFeeRate(0).
		SetRechargeCode("ALIPAY-MISMATCH").
		SetOutTradeNo("sub2_alipay_mismatch").
		SetPaymentType(payment.TypeAlipay).
		SetPaymentTradeNo("").
		SetOrderType(payment.OrderTypeBalance).
		SetStatus(OrderStatusPending).
		SetExpiresAt(time.Now().Add(time.Hour)).
		SetClientIP("127.0.0.1").
		SetSrcHost("api.example.com").
		Save(ctx)
	require.NoError(t, err)

	userRepo := &mockUserRepo{
		getByIDUser: &User{ID: user.ID, Email: user.Email, Username: user.Username, Balance: 0},
	}
	userRepo.updateBalanceFn = func(ctx context.Context, id int64, amount float64) error {
		userRepo.getByIDUser.Balance += amount
		return nil
	}
	redeemRepo := &paymentOrderLifecycleRedeemRepo{
		codesByCode: map[string]*RedeemCode{
			orderOK.RechargeCode:       {ID: 101, Code: orderOK.RechargeCode, Type: RedeemTypeBalance, Value: 20, Status: StatusUnused},
			orderMismatch.RechargeCode: {ID: 102, Code: orderMismatch.RechargeCode, Type: RedeemTypeBalance, Value: 20, Status: StatusUnused},
		},
	}
	redeemService := NewRedeemService(redeemRepo, userRepo, nil, nil, nil, client, nil, nil)

	registry := payment.NewRegistry()
	wxProvider := &paymentOrderLifecycleQueryProvider{
		key: payment.TypeWxpay,
		resp: &payment.QueryOrderResponse{
			TradeNo: "wx-trade-2001",
			Status:  payment.ProviderStatusPaid,
			Amount:  20.01,
		},
	}
	alipayProvider := &paymentOrderLifecycleQueryProvider{
		key: payment.TypeAlipay,
		resp: &payment.QueryOrderResponse{
			TradeNo: "ali-trade-mismatch",
			Status:  payment.ProviderStatusPaid,
			Amount:  15.00,
		},
	}
	registry.Register(wxProvider)
	registry.Register(alipayProvider)

	svc := &PaymentService{
		entClient:       client,
		registry:        registry,
		redeemService:   redeemService,
		userRepo:        userRepo,
		providersLoaded: true,
	}

	recovered, err := svc.ReconcilePendingPaymentOrders(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, recovered, "only fulfilled order should count as recovered")

	reloadedOK, err := client.PaymentOrder.Get(ctx, orderOK.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusCompleted, reloadedOK.Status)
	require.Equal(t, 20.0, userRepo.getByIDUser.Balance)

	reloadedMismatch, err := client.PaymentOrder.Get(ctx, orderMismatch.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPending, reloadedMismatch.Status)

	cancelOutcome, err := svc.CancelOrder(ctx, orderMismatch.ID, user.ID)
	require.NoError(t, err)
	require.Equal(t, checkPaidResultAlreadyPaid, cancelOutcome)
	reloadedAfterCancel, err := client.PaymentOrder.Get(ctx, orderMismatch.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPending, reloadedAfterCancel.Status)
}

func TestVerifyOrderByOutTradeNoUsesOutTradeNoWhenPaymentTradeNoAlreadyExistsForAlipay(t *testing.T) {
	ctx := context.Background()
	client := newPaymentOrderLifecycleTestClient(t)

	user, err := client.User.Create().
		SetEmail("checkpaid-existing-trade@example.com").
		SetPasswordHash("hash").
		SetUsername("checkpaid-existing-trade-user").
		Save(ctx)
	require.NoError(t, err)

	order, err := client.PaymentOrder.Create().
		SetUserID(user.ID).
		SetUserEmail(user.Email).
		SetUserName(user.Username).
		SetAmount(88).
		SetPayAmount(88).
		SetFeeRate(0).
		SetRechargeCode("CHECKPAID-EXISTING-TRADE-NO").
		SetOutTradeNo("sub2_checkpaid_use_out_trade_no").
		SetPaymentType(payment.TypeAlipay).
		SetPaymentTradeNo("upstream-trade-existing").
		SetOrderType(payment.OrderTypeBalance).
		SetStatus(OrderStatusPending).
		SetExpiresAt(time.Now().Add(time.Hour)).
		SetClientIP("127.0.0.1").
		SetSrcHost("api.example.com").
		Save(ctx)
	require.NoError(t, err)

	userRepo := &mockUserRepo{
		getByIDUser: &User{
			ID:       user.ID,
			Email:    user.Email,
			Username: user.Username,
			Balance:  0,
		},
	}
	userRepo.updateBalanceFn = func(ctx context.Context, id int64, amount float64) error {
		require.Equal(t, user.ID, id)
		if userRepo.getByIDUser != nil {
			userRepo.getByIDUser.Balance += amount
		}
		return nil
	}
	redeemRepo := &paymentOrderLifecycleRedeemRepo{
		codesByCode: map[string]*RedeemCode{
			order.RechargeCode: {
				ID:     1,
				Code:   order.RechargeCode,
				Type:   RedeemTypeBalance,
				Value:  order.Amount,
				Status: StatusUnused,
			},
		},
	}
	redeemService := NewRedeemService(
		redeemRepo,
		userRepo,
		nil,
		nil,
		nil,
		client,
		nil,
		nil,
	)
	registry := payment.NewRegistry()
	provider := &paymentOrderLifecycleQueryProvider{
		resp: &payment.QueryOrderResponse{
			TradeNo: "upstream-trade-existing",
			Status:  payment.ProviderStatusPaid,
			Amount:  88,
		},
	}
	registry.Register(provider)

	svc := &PaymentService{
		entClient:       client,
		registry:        registry,
		redeemService:   redeemService,
		userRepo:        userRepo,
		providersLoaded: true,
	}

	got, err := svc.VerifyOrderByOutTradeNo(ctx, order.OutTradeNo, user.ID)
	require.NoError(t, err)
	require.Equal(t, order.OutTradeNo, provider.lastQueryTradeNo)
	require.Equal(t, "upstream-trade-existing", got.PaymentTradeNo)
}

func TestPaymentOrderAllowsRegistryFallbackOnlyForLegacyOrdersWithoutPinnedProviderState(t *testing.T) {
	t.Parallel()

	require.True(t, paymentOrderAllowsRegistryFallback(&dbent.PaymentOrder{
		PaymentType: payment.TypeAlipay,
	}))

	instanceID := "12"
	require.False(t, paymentOrderAllowsRegistryFallback(&dbent.PaymentOrder{
		PaymentType:        payment.TypeAlipay,
		ProviderInstanceID: &instanceID,
	}))

	require.False(t, paymentOrderAllowsRegistryFallback(&dbent.PaymentOrder{
		PaymentType: payment.TypeAlipay,
		ProviderSnapshot: map[string]any{
			"schema_version":       2,
			"provider_instance_id": "12",
		},
	}))
}

func TestPaymentOrderQueryReferenceUsesOutTradeNoForOfficialProviders(t *testing.T) {
	t.Parallel()

	order := &dbent.PaymentOrder{
		PaymentType:    payment.TypeWxpay,
		OutTradeNo:     "sub2_out_trade_no",
		PaymentTradeNo: "wx-transaction-id",
	}

	require.Equal(t, "sub2_out_trade_no", paymentOrderQueryReference(order, &paymentOrderLifecycleQueryProvider{}))
	require.Equal(t, "sub2_out_trade_no", paymentOrderQueryReference(order, paymentFulfillmentTestProvider{
		key: payment.TypeWxpay,
	}))
}

func newPaymentOrderLifecycleTestClient(t *testing.T) *dbent.Client {
	t.Helper()

	db, err := sql.Open("sqlite", "file:payment_order_lifecycle?mode=memory&cache=shared&_fk=1")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)

	drv := entsql.OpenDB(dialect.SQLite, db)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(drv)))
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// Reproduces a production incident: the upstream status query failed with
// "connection reset by peer" right at expiry, and the order was expired
// without knowing whether it had been paid.
func TestExpireTimedOutOrdersKeepsOrderPendingWhenUpstreamQueryFails(t *testing.T) {
	ctx := context.Background()
	client := newPaymentOrderLifecycleTestClient(t)

	user, err := client.User.Create().
		SetEmail("expire-query-failed@example.com").
		SetPasswordHash("hash").
		SetUsername("expire-query-failed-user").
		Save(ctx)
	require.NoError(t, err)

	createOrder := func(outTradeNo string, expiresAt time.Time) *dbent.PaymentOrder {
		order, err := client.PaymentOrder.Create().
			SetUserID(user.ID).
			SetUserEmail(user.Email).
			SetUserName(user.Username).
			SetAmount(100).
			SetPayAmount(100).
			SetFeeRate(0).
			SetRechargeCode("RC-" + outTradeNo).
			SetOutTradeNo(outTradeNo).
			SetPaymentType(payment.TypeAlipay).
			SetPaymentTradeNo("").
			SetOrderType(payment.OrderTypeBalance).
			SetStatus(OrderStatusPending).
			SetExpiresAt(expiresAt).
			SetClientIP("127.0.0.1").
			SetSrcHost("api.example.com").
			Save(ctx)
		require.NoError(t, err)
		return order
	}
	justTimedOut := createOrder("sub2_expire_query_failed_recent", time.Now().Add(-time.Minute))
	longTimedOut := createOrder("sub2_expire_query_failed_old", time.Now().Add(-paymentExpiryQueryRetryWindow-time.Minute))

	registry := payment.NewRegistry()
	provider := &paymentOrderLifecycleQueryProvider{queryErr: errors.New("read: connection reset by peer")}
	registry.Register(provider)
	svc := &PaymentService{entClient: client, registry: registry, providersLoaded: true}

	expired, err := svc.ExpireTimedOutOrders(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, expired)
	require.Zero(t, provider.cancelCalls, "an order whose upstream status is unknown must not be closed upstream")

	reloaded, err := client.PaymentOrder.Get(ctx, justTimedOut.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPending, reloaded.Status, "a failed upstream query must not expire the order")

	reloaded, err = client.PaymentOrder.Get(ctx, longTimedOut.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusExpired, reloaded.Status, "after the retry window the order expires anyway")
}

// The payment gateway can return a stale response after the webhook has
// already changed the same row. Run the callback inside the provider double
// so the interleaving is deterministic, without sleeps or external requests.
func pendingLifecycleOrder(t *testing.T) (*PaymentService, *dbent.PaymentOrder, *paymentOrderLifecycleQueryProvider) {
	t.Helper()
	ctx := t.Context()
	client := newPaymentOrderLifecycleTestClient(t)
	user, err := client.User.Create().SetEmail("payment-race@example.invalid").
		SetPasswordHash("test").SetUsername("payment-race").Save(ctx)
	require.NoError(t, err)
	order, err := client.PaymentOrder.Create().SetUserID(user.ID).SetUserEmail(user.Email).
		SetUserName(user.Username).SetAmount(20).SetPayAmount(20).SetFeeRate(0).
		SetRechargeCode("RC-TEST").SetOutTradeNo("sub2_race").SetPaymentType(payment.TypeAlipay).SetPaymentTradeNo("").
		SetOrderType(payment.OrderTypeBalance).SetStatus(OrderStatusPending).
		SetExpiresAt(time.Now().Add(time.Hour)).SetClientIP("127.0.0.1").SetSrcHost("example.invalid").Save(ctx)
	require.NoError(t, err)
	provider := &paymentOrderLifecycleQueryProvider{resp: &payment.QueryOrderResponse{Status: payment.ProviderStatusPending}}
	registry := payment.NewRegistry()
	registry.Register(provider)
	return &PaymentService{entClient: client, registry: registry, providersLoaded: true}, order, provider
}

func TestCancelOrderPaymentWinsDuringProviderCall(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		duringCancel bool
	}{
		{"paid during lookup", OrderStatusPaid, false},
		{"settling during lookup", OrderStatusRecharging, false},
		{"completed during close", OrderStatusCompleted, true},
		{"paid fulfillment failed during close", OrderStatusFailed, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			svc, order, provider := pendingLifecycleOrder(t)
			paid := func() {
				_, err := svc.entClient.PaymentOrder.UpdateOneID(order.ID).SetStatus(tc.status).
					SetPaidAt(time.Now()).SetPaymentTradeNo("webhook-trade").Save(ctx)
				require.NoError(t, err)
			}
			if tc.duringCancel {
				provider.onCancel = func() error { paid(); return nil }
			} else {
				provider.onQuery = paid
			}
			outcome, err := svc.CancelOrder(ctx, order.ID, order.UserID)
			require.NoError(t, err)
			require.Equal(t, checkPaidResultAlreadyPaid, outcome)
			if !tc.duringCancel {
				require.Zero(t, provider.cancelCalls)
			}
			got, err := svc.entClient.PaymentOrder.Get(ctx, order.ID)
			require.NoError(t, err)
			require.Equal(t, tc.status, got.Status)
			require.NotNil(t, got.PaidAt)
			require.False(t, svc.hasAuditLog(ctx, order.ID, "ORDER_CANCELLED"))
		})
	}
}

func TestExpiredOrderDoesNotCountConcurrentPaymentOrOtherExpiry(t *testing.T) {
	for _, status := range []string{OrderStatusCompleted, OrderStatusExpired} {
		t.Run(status, func(t *testing.T) {
			ctx := t.Context()
			svc, order, provider := pendingLifecycleOrder(t)
			_, err := svc.entClient.PaymentOrder.UpdateOneID(order.ID).SetExpiresAt(time.Now().Add(-time.Minute)).Save(ctx)
			require.NoError(t, err)
			provider.onCancel = func() error {
				update := svc.entClient.PaymentOrder.UpdateOneID(order.ID).SetStatus(status)
				if status == OrderStatusCompleted {
					update.SetPaidAt(time.Now())
				}
				_, err := update.Save(ctx)
				require.NoError(t, err)
				return nil
			}
			expired, err := svc.ExpireTimedOutOrders(ctx)
			require.NoError(t, err)
			require.Zero(t, expired)
			require.False(t, svc.hasAuditLog(ctx, order.ID, "ORDER_EXPIRED"))
		})
	}
}

func TestPaidWithInvalidAmountIsNeverCancelledOrExpired(t *testing.T) {
	for _, action := range []string{"cancel", "admin", "expiry"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			svc, order, provider := pendingLifecycleOrder(t)
			provider.responses = []*payment.QueryOrderResponse{
				{Status: payment.ProviderStatusPaid, Amount: 0},
				{Status: payment.ProviderStatusPending},
			}
			if action == "expiry" {
				_, err := svc.entClient.PaymentOrder.UpdateOneID(order.ID).
					SetExpiresAt(time.Now().Add(-paymentExpiryQueryRetryWindow - time.Minute)).Save(ctx)
				require.NoError(t, err)
				expired, err := svc.ExpireTimedOutOrders(ctx)
				require.NoError(t, err)
				require.Zero(t, expired)
			} else {
				var outcome string
				var err error
				if action == "admin" {
					outcome, err = svc.AdminCancelOrder(ctx, order.ID)
				} else {
					outcome, err = svc.CancelOrder(ctx, order.ID, order.UserID)
				}
				require.NoError(t, err)
				require.Equal(t, checkPaidResultAlreadyPaid, outcome)
			}
			require.Equal(t, 2, provider.queryCalls)
			require.Zero(t, provider.cancelCalls)
			got, err := svc.entClient.PaymentOrder.Get(ctx, order.ID)
			require.NoError(t, err)
			require.Equal(t, OrderStatusPending, got.Status)
			require.Nil(t, got.PaidAt)
			require.True(t, svc.hasAuditLog(ctx, order.ID, "PAYMENT_INVALID_AMOUNT"))
		})
	}
}

func TestCancelOrderUnknownProviderResultCannotConfirmCancellation(t *testing.T) {
	for _, action := range []string{"query failed", "close failed", "empty response", "unexpected status"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			svc, order, provider := pendingLifecycleOrder(t)
			switch action {
			case "query failed":
				provider.queryErr = errors.New("synthetic interrupted query")
			case "close failed":
				provider.onCancel = func() error { return errors.New("synthetic interrupted close") }
			case "empty response":
				provider.resp = nil
			case "unexpected status":
				provider.resp.Status = "unknown"
			}
			outcome, err := svc.CancelOrder(ctx, order.ID, order.UserID)
			require.Error(t, err)
			require.Equal(t, 409, infraerrors.Code(err))
			require.Equal(t, "PAYMENT_STATUS_UNKNOWN", infraerrors.Reason(err))
			require.Empty(t, outcome)
			got, err := svc.entClient.PaymentOrder.Get(ctx, order.ID)
			require.NoError(t, err)
			require.Equal(t, OrderStatusPending, got.Status)
			require.False(t, svc.hasAuditLog(ctx, order.ID, "ORDER_CANCELLED"))
		})
	}
}

func TestReconcilePendingOrderDoesNotCountAcknowledgedUnsupportedOrder(t *testing.T) {
	ctx := t.Context()
	svc, order, provider := pendingLifecycleOrder(t)
	_, err := svc.entClient.PaymentOrder.UpdateOneID(order.ID).SetOrderType("legacy-unsupported").Save(ctx)
	require.NoError(t, err)
	provider.resp = &payment.QueryOrderResponse{Status: payment.ProviderStatusPaid, Amount: 20, TradeNo: "paid-but-failed"}
	recovered, err := svc.ReconcilePendingPaymentOrders(ctx)
	require.NoError(t, err)
	got, err := svc.entClient.PaymentOrder.Get(ctx, order.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusFailed, got.Status)
	require.NotNil(t, got.PaidAt)
	require.Zero(t, recovered)
}

func TestReconcilePendingOrderCannotOverwriteConcurrentFulfillmentLease(t *testing.T) {
	ctx := t.Context()
	svc, order, provider := pendingLifecycleOrder(t)
	var lease time.Time
	provider.onQuery = func() {
		current, err := svc.entClient.PaymentOrder.UpdateOneID(order.ID).
			SetStatus(OrderStatusRecharging).SetPaidAt(time.Now()).
			SetUpdatedAt(time.Now().Add(-time.Second)).SetPaymentTradeNo("verified-webhook").Save(ctx)
		require.NoError(t, err)
		lease = current.UpdatedAt
	}
	provider.resp = &payment.QueryOrderResponse{Status: payment.ProviderStatusPaid, Amount: 20, TradeNo: "late-query"}
	recovered, err := svc.ReconcilePendingPaymentOrders(ctx)
	require.NoError(t, err)
	require.Zero(t, recovered)
	got, err := svc.entClient.PaymentOrder.Get(ctx, order.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusRecharging, got.Status)
	require.Equal(t, "verified-webhook", got.PaymentTradeNo)
	require.True(t, lease.Equal(got.UpdatedAt), "stale lookup must not invalidate a live fulfillment lease")
}

func TestInvalidPaidQueryCannotReplaceTradeNumberOrCloseOrder(t *testing.T) {
	for _, status := range []string{payment.ProviderStatusPaid, payment.ProviderStatusRefunded} {
		t.Run(status, func(t *testing.T) {
			ctx := t.Context()
			svc, order, provider := pendingLifecycleOrder(t)
			_, err := svc.entClient.PaymentOrder.UpdateOneID(order.ID).SetPaymentTradeNo("original-trade").Save(ctx)
			require.NoError(t, err)
			provider.resp = &payment.QueryOrderResponse{Status: status, Amount: order.PayAmount + 10, TradeNo: "unverified"}
			outcome, err := svc.CancelOrder(ctx, order.ID, order.UserID)
			require.NoError(t, err)
			require.Equal(t, checkPaidResultAlreadyPaid, outcome)
			require.Zero(t, provider.cancelCalls)
			got, err := svc.entClient.PaymentOrder.Get(ctx, order.ID)
			require.NoError(t, err)
			require.Equal(t, OrderStatusPending, got.Status)
			require.Nil(t, got.PaidAt)
			require.Equal(t, "original-trade", got.PaymentTradeNo)
		})
	}
}

func TestLatePaymentCreationCannotReturnStaleCheckout(t *testing.T) {
	// EasyPay popup builds a URL locally. A second tab can cancel the order
	// after its initial INSERT and before the create handler saves that URL.
	for _, status := range []string{OrderStatusPending, OrderStatusCancelled, OrderStatusExpired, OrderStatusPaid, OrderStatusCompleted} {
		t.Run(status, func(t *testing.T) {
			ctx := t.Context()
			svc, order, _ := pendingLifecycleOrder(t)
			if status != OrderStatusPending {
				update := svc.entClient.PaymentOrder.UpdateOneID(order.ID).SetStatus(status)
				if status == OrderStatusPaid || status == OrderStatusCompleted {
					update.SetPaidAt(time.Now()).SetPaymentTradeNo("webhook-trade")
				}
				_, err := update.Save(ctx)
				require.NoError(t, err)
			}
			sel := &payment.InstanceSelection{
				ProviderKey: payment.TypeEasyPay, InstanceID: "42", PaymentMode: "popup",
				Config: map[string]string{
					"pid": "1", "pkey": "test", "paymentMode": "popup", "apiBase": "https://gateway.invalid",
					"notifyUrl": "https://example.invalid/notify", "returnUrl": "https://example.invalid/result",
				},
			}
			req := CreateOrderRequest{UserID: order.UserID, Amount: order.Amount, PaymentType: order.PaymentType}
			response, err := svc.invokeProvider(ctx, order, req, &PaymentConfig{}, order.Amount, "20.00", order.PayAmount, nil, sel)
			if status == OrderStatusPending {
				require.NoError(t, err)
				require.NotNil(t, response)
				require.Contains(t, response.PayURL, "https://gateway.invalid/submit.php?")
				require.True(t, svc.hasAuditLog(ctx, order.ID, "ORDER_CREATED"))
				return
			}
			require.Error(t, err)
			require.Equal(t, 409, infraerrors.Code(err))
			require.Equal(t, "PAYMENT_STATUS_UNKNOWN", infraerrors.Reason(err))
			require.Nil(t, response)
			require.False(t, svc.hasAuditLog(ctx, order.ID, "ORDER_CREATED"))
			got, err := svc.entClient.PaymentOrder.Get(ctx, order.ID)
			require.NoError(t, err)
			require.Equal(t, status, got.Status)
			require.Nil(t, got.PayURL)
			if got.PaidAt != nil {
				require.Equal(t, "webhook-trade", got.PaymentTradeNo)
			}
		})
	}
}

func TestPaymentConfirmedWhenProviderRejectsConcurrentClose(t *testing.T) {
	for _, action := range []string{"cancel", "expiry"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			svc, order, provider := pendingLifecycleOrder(t)
			users := &mockUserRepo{getByIDUser: &User{ID: order.UserID, Email: order.UserEmail, Username: order.UserName}}
			users.updateBalanceFn = func(_ context.Context, id int64, amount float64) error {
				require.Equal(t, order.UserID, id)
				users.getByIDUser.Balance += amount
				return nil
			}
			redeems := &paymentOrderLifecycleRedeemRepo{codesByCode: map[string]*RedeemCode{
				order.RechargeCode: {ID: 1, Code: order.RechargeCode, Type: RedeemTypeBalance, Value: order.Amount, Status: StatusUnused},
			}}
			svc.redeemService = NewRedeemService(redeems, users, nil, nil, nil, svc.entClient, nil, nil)
			svc.userRepo = users
			provider.onCancel = func() error {
				// Payment reached the gateway after QueryOrder and before CancelPayment.
				provider.resp = &payment.QueryOrderResponse{Status: payment.ProviderStatusPaid, Amount: order.PayAmount, TradeNo: "paid-during-close"}
				return errors.New("order already paid")
			}
			if action == "expiry" {
				_, err := svc.entClient.PaymentOrder.UpdateOneID(order.ID).
					SetExpiresAt(time.Now().Add(-paymentExpiryQueryRetryWindow - time.Minute)).Save(ctx)
				require.NoError(t, err)
				expired, err := svc.ExpireTimedOutOrders(ctx)
				require.NoError(t, err)
				require.Zero(t, expired)
			} else {
				outcome, err := svc.CancelOrder(ctx, order.ID, order.UserID)
				require.NoError(t, err)
				require.Equal(t, checkPaidResultAlreadyPaid, outcome)
			}
			require.Equal(t, 1, provider.cancelCalls)
			got, err := svc.entClient.PaymentOrder.Get(ctx, order.ID)
			require.NoError(t, err)
			require.Equal(t, OrderStatusCompleted, got.Status)
			require.NotNil(t, got.PaidAt)
			require.Equal(t, "paid-during-close", got.PaymentTradeNo)
			require.Equal(t, order.Amount, users.getByIDUser.Balance)
			require.Len(t, redeems.useCalls, 1)
		})
	}
}

func TestPriorPaidValidationFailureBlocksLaterClose(t *testing.T) {
	for _, next := range []string{"pending", "closed", "timeout", "during close"} {
		t.Run(next, func(t *testing.T) {
			ctx := t.Context()
			svc, order, provider := pendingLifecycleOrder(t)
			if next == "during close" {
				provider.onCancel = func() error {
					// A verified payment callback lost amount validation while
					// the cancellation was in flight. Its audit must win the CAS.
					err := svc.HandlePaymentNotification(ctx, &payment.PaymentNotification{
						OrderID: order.OutTradeNo, TradeNo: "paid-with-mismatch",
						Status: payment.ProviderStatusSuccess, Amount: order.PayAmount + 10,
					}, provider.ProviderKey())
					require.Error(t, err)
					return nil
				}
			} else {
				paidAmount := order.PayAmount + 10
				if next == "pending" {
					paidAmount = 0
				}
				provider.resp = &payment.QueryOrderResponse{Status: payment.ProviderStatusPaid, Amount: paidAmount}
				require.Equal(t, checkPaidResultPaidUnfulfilled, svc.reconcilePaid(ctx, order))
				provider.resp = &payment.QueryOrderResponse{Status: payment.ProviderStatusPending}
			}
			if next == "timeout" {
				provider.queryErr = errors.New("synthetic gateway unavailable")
				_, err := svc.entClient.PaymentOrder.UpdateOneID(order.ID).
					SetExpiresAt(time.Now().Add(-paymentExpiryQueryRetryWindow - time.Minute)).Save(ctx)
				require.NoError(t, err)
				expired, err := svc.ExpireTimedOutOrders(ctx)
				require.NoError(t, err)
				require.Zero(t, expired)
			} else {
				if next == "closed" {
					provider.resp.Status = payment.ProviderStatusFailed
				}
				outcome, err := svc.CancelOrder(ctx, order.ID, order.UserID)
				require.Equal(t, 409, infraerrors.Code(err))
				require.Equal(t, "PAYMENT_STATUS_UNKNOWN", infraerrors.Reason(err))
				require.Empty(t, outcome)
			}
			if next != "during close" {
				require.Zero(t, provider.cancelCalls)
			}
			got, err := svc.entClient.PaymentOrder.Get(ctx, order.ID)
			require.NoError(t, err)
			require.Equal(t, OrderStatusPending, got.Status)
			require.Nil(t, got.PaidAt)
			require.False(t, svc.hasAuditLog(ctx, order.ID, "ORDER_CANCELLED"))
			require.False(t, svc.hasAuditLog(ctx, order.ID, "ORDER_EXPIRED"))
		})
	}
}
