package service

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/google/uuid"
)

// ReserveVideoTaskBalance holds available wallet funds before a native video
// POST. The caller releases an unbound hold even if the reserve or bind commit
// timed out; PostgreSQL only refunds a hold that was not bound to a task.
func (s *OpenAIGatewayService) ReserveVideoTaskBalance(ctx context.Context, key *APIKey, amount float64, keys *APIKeyService) (string, error) {
	if amount <= 0 || (s.cfg != nil && s.cfg.RunMode == config.RunModeSimple) {
		return "", nil
	}
	store, ok := s.bailianTaskRepository().(videoTaskBalanceStore)
	if !ok {
		return "", fmt.Errorf("video task balance storage is unavailable")
	}
	id := uuid.NewString()
	err := store.ReserveVideoTaskBalance(ctx, id, key.UserID, key.ID, amount)
	if err == nil {
		invalidateVideoTaskBalance(ctx, key.UserID, s.billingCacheService, keys)
	}
	return id, err
}

func (s *OpenAIGatewayService) ReleaseUnboundVideoTaskBalance(ctx context.Context, id string, keys *APIKeyService) {
	store, ok := s.bailianTaskRepository().(videoTaskBalanceStore)
	if !ok || id == "" {
		return
	}
	userID, err := store.ReleaseUnboundVideoTaskBalance(ctx, id)
	if err != nil {
		slog.Warn("unbound video task balance hold will retry")
		return
	}
	invalidateVideoTaskBalance(ctx, userID, s.billingCacheService, keys)
}

func (s *OpenAIGatewayService) FinishUnsuccessfulVideoTask(ctx context.Context, task *BailianVideoTask, state string, keys *APIKeyService) error {
	store, ok := s.bailianTaskRepository().(videoTaskBalanceStore)
	if !ok {
		if task.LeaseToken != "" {
			return s.bailianTaskStore().UpdateBailianVideoTask(ctx, task, state, time.Now())
		}
		return nil
	}
	userID, err := store.FinishUnsuccessfulBailianVideoTask(ctx, task.StorageKey(), task.LeaseToken, state)
	if err == nil {
		invalidateVideoTaskBalance(ctx, userID, s.billingCacheService, keys)
	}
	return err
}

func (s *OpenAIGatewayService) expireUnboundVideoTaskBalances(parent context.Context, keys *APIKeyService) {
	store, ok := s.bailianTaskRepository().(videoTaskBalanceStore)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	ids, err := store.ExpiredUnboundVideoTaskBalanceIDs(ctx)
	if err != nil {
		slog.Warn("unbound video task balance cleanup will retry")
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		s.ReleaseUnboundVideoTaskBalance(ctx, id, keys)
	}
}

func invalidateVideoTaskBalance(parent context.Context, userID int64, billingCache *BillingCacheService, keys *APIKeyService) {
	if userID <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 2*time.Second)
	defer cancel()
	if billingCache != nil {
		if err := billingCache.InvalidateUserBalance(ctx, userID); err != nil {
			slog.Warn("video task balance cache invalidation failed", "user_id", userID)
		}
	}
	if keys != nil {
		// API key admission can reject a stale balance before billing cache checks.
		keys.InvalidateAuthCacheByUserID(ctx, userID)
	}
}
