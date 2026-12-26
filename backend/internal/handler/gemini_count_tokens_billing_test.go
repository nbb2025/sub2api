//go:build unit

package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type geminiCountBillingUsers struct {
	*cachedBillingUserRepo
	debits []float64
}

func (u *geminiCountBillingUsers) DeductBalance(_ context.Context, _ int64, amount float64) error {
	u.debits = append(u.debits, amount)
	return nil
}

type geminiCountBillingUpstream struct {
	service.HTTPUpstream
	response string
	paths    []string
	fail     bool
}

func (u *geminiCountBillingUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.paths = append(u.paths, req.Method+" "+req.URL.Path)
	if u.fail {
		return nil, errors.New("local test transport unavailable")
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(u.response))}, nil
}

func TestGeminiNativeCountTokensBilling(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const image = "gemini-3-pro-image-preview"
	const alias = "custom-renderer"
	const text = "gemini-2.5-pro"
	const usageCost = 4*3e-6 + 2*15e-6
	for _, tc := range []struct {
		name, model, mapped       string
		pricing                   service.BillingMode
		force, usage, fail, slash bool
		want                      float64
	}{
		{name: "image model default", model: image},
		{name: "group image price", model: image, force: true},
		{name: "explicit per image", model: image, pricing: service.BillingModeImage},
		{name: "alias maps to image", model: alias, mapped: image, force: true},
		{name: "image maps to alias", model: image, mapped: alias, force: true},
		{name: "opaque alias per image", model: alias, pricing: service.BillingModeImage},
		{name: "image token pricing", model: image, pricing: service.BillingModeToken},
		{name: "image explicit usage", model: image, pricing: service.BillingModeToken, usage: true, want: usageCost},
		{name: "group forces image over tokens", model: image, pricing: service.BillingModeToken, usage: true, force: true},
		{name: "text token pricing", model: text, pricing: service.BillingModeToken},
		{name: "text explicit usage", model: text, pricing: service.BillingModeToken, usage: true, want: usageCost},
		{name: "slash action", model: image, force: true, slash: true},
		{name: "local estimate explicit image", model: image, pricing: service.BillingModeImage, fail: true},
		{name: "local estimate default image", model: image, fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newCachedBillingEnv(t, 500, 901)
			account := env.accounts[901]
			target := tc.model
			if tc.mapped != "" {
				target = tc.mapped
				account.Credentials["model_mapping"] = map[string]any{tc.model: tc.mapped}
			}
			g := env.group
			// countTokens is not generation and is allowed even with the image permission off.
			g.AllowImageGeneration = false
			g.ImageCountBilling = tc.force
			price, in, out := 0.25, 3e-6, 15e-6
			if tc.force {
				g.ImagePrice1K = &price
				g.ImagePrice2K = &price
			}
			if tc.pricing != "" {
				g.ModelPricing = []service.ChannelModelPricing{{Models: []string{tc.model}, BillingMode: tc.pricing, InputPrice: &in, OutputPrice: &out, PerRequestPrice: &price}}
			}
			cfg := &config.Config{}
			cfg.Default.RateMultiplier = 1
			users := &geminiCountBillingUsers{cachedBillingUserRepo: &cachedBillingUserRepo{balance: 500}}
			billing := service.NewBillingService(cfg, nil)
			resolver := service.NewModelPricingResolver(nil, billing)
			snapshot := service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: []*service.Account{account}}, nil, nil, nil, nil)
			env.h.gatewayService = service.NewGatewayService(nil, &fakeGroupRepo{group: g}, env.usage, nil, users, nil, nil, nil, cfg, snapshot, nil,
				billing, nil, &service.BillingCacheService{}, nil, nil, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, resolver, nil, nil, nil)
			up := &geminiCountBillingUpstream{response: `{"totalTokens":17}`, fail: tc.fail}
			if tc.usage {
				up.response = `{"totalTokens":17,"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2}}`
			}
			env.h.geminiCompatService = service.NewGeminiMessagesCompatService(&cachedBillingAccountRepo{accounts: env.accounts}, nil, nil, nil, nil, nil, up, nil, cfg)
			r := gin.New()
			r.POST("/v1beta/models/*modelAction", func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyAPIKey), env.apiKey)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: env.apiKey.UserID, Concurrency: 10})
				env.h.GeminiV1BetaModels(c)
			})
			sep := ":"
			if tc.slash {
				sep = "/"
			}
			path := "/v1beta/models/" + tc.model + sep + "countTokens"
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"count this text"}]}]}`))
			req.Header.Set("Content-Type", "application/json")
			req = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, g))
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, []string{"POST /v1beta/models/" + target + ":countTokens"}, up.paths)
			if tc.fail {
				require.Contains(t, rec.Body.String(), "totalTokens")
			} else {
				require.JSONEq(t, up.response, rec.Body.String())
			}
			require.Len(t, env.waitForUsage(t, 1), 1)
			log := env.usage.first()
			require.NotNil(t, log.BillingMode)
			t.Logf("path=%s upstream=%s HTTP=%d mode=%s count=%d input=%d output=%d total=%.8f actual=%.8f debits=%v", path, up.paths[0], rec.Code, *log.BillingMode, log.ImageCount, log.InputTokens, log.OutputTokens, log.TotalCost, log.ActualCost, users.debits)
			require.Zero(t, log.ImageCount)
			require.InDelta(t, tc.want, log.TotalCost, 1e-12)
			require.InDelta(t, tc.want, log.ActualCost, 1e-12)
			if tc.want == 0 {
				require.Empty(t, users.debits)
			} else {
				require.Len(t, users.debits, 1)
				require.InDelta(t, tc.want, users.debits[0], 1e-12)
			}
		})
	}
}
