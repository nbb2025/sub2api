// Package oauthflow shares short-lived authorization state between replicas.
package oauthflow

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/redis/go-redis/v9"
	"time"
)

type Memory[T any] interface {
	Set(string, *T)
	Get(string) (*T, bool)
	Delete(string)
	Stop()
}

type Store[T any] struct {
	Memory[T]
	Client *redis.Client
	Prefix string
	TTL    time.Duration
}

func (s *Store[T]) Save(ctx context.Context, id string, v *T) error {
	if s.Client == nil {
		s.Set(id, v)
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.Client.Set(ctx, "oauthflow:"+s.Prefix+":"+id, b, s.TTL).Err()
}

func (s *Store[T]) Load(ctx context.Context, id string) (*T, bool, error) {
	if s.Client == nil {
		v, ok := s.Get(id)
		return v, ok, nil
	}
	b, err := s.Client.Get(ctx, "oauthflow:"+s.Prefix+":"+id).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var v T
	if err = json.Unmarshal(b, &v); err != nil {
		return nil, false, err
	}
	return &v, true, nil
}

func (s *Store[T]) Remove(ctx context.Context, id string) {
	if s.Client == nil {
		s.Delete(id)
		return
	}
	// The authorization code has already been redeemed. TTL bounds residual state.
	s.Client.Del(ctx, "oauthflow:"+s.Prefix+":"+id)
}
