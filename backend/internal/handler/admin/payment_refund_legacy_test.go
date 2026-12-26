//go:build unit

package admin

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func TestAdminLegacyRefundReview(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	_, err = db.Exec("PRAGMA foreign_keys=ON")
	require.NoError(t, err)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(entsql.OpenDB(dialect.SQLite, db))))
	t.Cleanup(func() { _ = client.Close() })
	user, err := client.User.Create().SetEmail("sample@example.invalid").SetUsername("sample").SetPasswordHash("disabled").Save(ctx)
	require.NoError(t, err)
	inst, err := client.PaymentProviderInstance.Create().SetProviderKey("stripe").SetName("local").
		SetConfig("{}").SetSupportedTypes("stripe").SetEnabled(true).SetRefundEnabled(true).Save(ctx)
	require.NoError(t, err)
	// No trade number or external payment provider. The explicit approval
	// takes the existing local-only path without balance deduction.
	order, err := client.PaymentOrder.Create().SetUserID(user.ID).SetUserEmail(user.Email).SetUserName(user.Username).
		SetAmount(100).SetPayAmount(100).SetFeeRate(0).SetRechargeCode("sample").SetOutTradeNo("sample").
		SetPaymentType("stripe").SetPaymentTradeNo("").SetOrderType("balance").SetStatus("COMPLETED").
		SetExpiresAt(time.Now().Add(time.Hour)).SetPaidAt(time.Now()).SetClientIP("127.0.0.1").SetSrcHost("example.invalid").
		SetProviderInstanceID(strconv.FormatInt(inst.ID, 10)).Save(ctx)
	require.NoError(t, err)
	id := strconv.FormatInt(order.ID, 10)
	// Outside JavaScript's exact number range. Both directions are strings.
	const receipt = "9007199254740993"
	_, err = client.ExecContext(ctx, "INSERT INTO payment_audit_logs(id,order_id,action,operator,detail,created_at) VALUES (?,?,?,?,?,?)",
		receipt, id, "REFUND_GATEWAY_FAILED", "admin", "{}", time.Now())
	require.NoError(t, err)
	handler := NewPaymentHandler(service.NewPaymentService(client, nil, nil, nil, nil, nil, nil, nil, nil), nil)
	api := gin.New()
	api.POST("/orders/:id/refund", handler.ProcessRefund)
	post := func(body string, expected int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/orders/"+id+"/refund", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		require.Equal(t, expected, w.Code, w.Body.String())
		var res struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
		return res.Data
	}
	for _, body := range []string{`{}`, `{"force":true}`, `{"reviewed_failure_id":"9007199254740992"}`} {
		res := post(body, http.StatusOK)
		require.Equal(t, false, res["success"])
		require.Equal(t, "REFUND_LEGACY_REVIEW_REQUIRED", res["warning_code"])
		require.Equal(t, receipt, res["legacy_review_id"])
		require.NotContains(t, res, "require_force")
		require.NotRegexp(t, "(?i)pending|处理中|待", res["warning"])
	}
	post(`{"reviewed_failure_id":9007199254740993}`, http.StatusBadRequest)
	res := post(`{"reviewed_failure_id":"9007199254740993"}`, http.StatusOK)
	require.Equal(t, true, res["success"])
	require.NotContains(t, res, "legacy_review_id")
	require.NotContains(t, res, "warning_code")
}
