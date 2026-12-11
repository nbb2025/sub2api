package oauthflow

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestReplicasShareOnlyLiveSessionsOfTheSameProvider(t *testing.T) {
	server := miniredis.RunT(t)
	makeStore := func(prefix string) *Store[string] {
		client := redis.NewClient(&redis.Options{Addr: server.Addr()})
		t.Cleanup(func() { _ = client.Close() })
		return &Store[string]{Client: client, Prefix: prefix, TTL: time.Minute}
	}
	a, b, other := makeStore("openai"), makeStore("openai"), makeStore("gemini")
	ctx := context.Background()
	value := "synthetic-state"
	require.NoError(t, a.Save(ctx, "flow", &value))
	got, found, err := b.Load(ctx, "flow")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, value, *got)
	_, found, err = other.Load(ctx, "flow")
	require.NoError(t, err)
	require.False(t, found)
	b.Remove(ctx, "flow")
	_, found, err = a.Load(ctx, "flow")
	require.NoError(t, err)
	require.False(t, found)
	require.NoError(t, a.Save(ctx, "flow", &value))
	server.FastForward(time.Minute)
	_, found, err = b.Load(ctx, "flow")
	require.NoError(t, err)
	require.False(t, found)
}
