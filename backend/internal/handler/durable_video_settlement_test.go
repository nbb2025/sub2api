//go:build unit

package handler

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

type expiredVideoMarkerCache struct{ asyncVideoBindings }

func (c *expiredVideoMarkerCache) SetGrokVideoPendingBilling(ctx context.Context, _ string, _ []byte, _ time.Duration) error {
	// The monetary write succeeded, but saving its marker exhausted the deadline.
	<-ctx.Done()
	return ctx.Err()
}

func TestDurableVideoSettlementReleasesClaimAfterMarkerTimeout(t *testing.T) {
	for _, provider := range []string{service.PlatformBailian, service.PlatformHFsyAPI} {
		t.Run(provider, func(t *testing.T) {
			cfg := &config.Config{}
			cache := &expiredVideoMarkerCache{asyncVideoBindings{released: make(chan error, 1)}}
			billing := &bailianHandlerBillingRepo{}
			gateway := service.NewOpenAIGatewayService(nil, &bailianHandlerUsageRepo{}, billing, nil, nil, nil, cache, cfg, nil, nil,
				service.NewBillingService(cfg, nil), nil, nil, nil, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
			h := &OpenAIGatewayHandler{gatewayService: gateway}
			c, _ := grokMediaSlotContext(t.Context(), false)
			key, _ := middleware.GetAPIKeyFromContext(c)
			key.Group.Platform = provider
			subject, _ := middleware.GetAuthSubjectFromContext(c)
			account := &service.Account{ID: 1, Platform: provider, Type: service.AccountTypeAPIKey}
			id := provider + ":task"
			claim := func() {
				claimed, settled, err := gateway.ClaimBailianVideoBilling(t.Context(), id, subject.UserID, key.ID)
				require.NoError(t, err)
				require.False(t, settled)
				require.True(t, claimed)
			}
			claim()
			result := &service.OpenAIForwardResult{
				ResponseID: id, Model: "wan3.0-video", VideoCount: 1,
				VideoUsage: &domain.VideoUsage{Provider: provider, Resolution: "1080p", Duration: "5", InputVideoDuration: "0", OutputVideoDuration: "5"},
			}
			price := &service.VideoTaskPricingSnapshot{Prices: map[string]float64{"1080p": 0}}
			if provider == service.PlatformHFsyAPI {
				result.Model, result.HFsyVideoPricing = "minimax-h3", price
			} else {
				result.BailianVideoPricing = price
			}
			synctest.Test(t, func(t *testing.T) {
				require.NoError(t, recordGrokMediaUsage(c, h, zap.NewNop(), key, subject, nil, account, result, result.Model, nil, id))
			})
			require.Equal(t, 1, billing.calls)
			require.Len(t, cache.released, 1)
			require.NoError(t, <-cache.released)
			claim()
		})
	}
}
