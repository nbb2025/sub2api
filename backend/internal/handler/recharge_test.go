//go:build unit

package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRechargeOrderRouteIsolation(t *testing.T) {
	h := &PaymentHandler{}
	for _, tc := range []struct {
		name    string
		handler gin.HandlerFunc
		body    string
		status  int
	}{
		{"missing team", h.CreateTeamOrder, `{"payment_type":"alipay","amount":100}`, http.StatusBadRequest},
		{"team on ordinary order", h.CreateOrder, `{"payment_type":"alipay","amount":100,"team":{}}`, http.StatusBadRequest},
		{"anonymous order", h.CreateTeamOrder, "", http.StatusUnauthorized},
		{"anonymous card", h.OpenRechargeCard, "", http.StatusUnauthorized},
		{"anonymous sharing", h.ShareRechargeTeam, "", http.StatusUnauthorized},
		{"anonymous history", h.RechargeOverview, "", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
			if tc.body != "" {
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
			}
			tc.handler(c)
			require.Equal(t, tc.status, w.Code)
		})
	}
}
