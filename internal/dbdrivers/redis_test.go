package dbdrivers

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRedisDBConn_SetNX(t *testing.T) {
	t.Parallel()

	mr := miniredis.RunT(t)
	conn := &RedisDBConn{
		Primary: redis.NewClient(&redis.Options{Addr: mr.Addr()}),
	}
	ctx := context.Background()
	const key = "idempotency:test-key"
	const value = "first-value"
	ttl := time.Hour

	ok, err := conn.SetNX(ctx, key, value, ttl)
	require.NoError(t, err)
	assert.True(t, ok, "first SetNX should acquire the key")

	got, err := conn.GetString(ctx, key)
	require.NoError(t, err)
	assert.Equal(t, value, got)

	mrTTL := mr.TTL(key)
	assert.Greater(t, mrTTL, time.Duration(0))
	assert.LessOrEqual(t, mrTTL, ttl)

	ok, err = conn.SetNX(ctx, key, "second-value", ttl)
	require.NoError(t, err)
	assert.False(t, ok, "second SetNX should fail when key exists")

	got, err = conn.GetString(ctx, key)
	require.NoError(t, err)
	assert.Equal(t, value, got, "existing value must not be overwritten")
}

func TestRedisDBConn_SetNX_afterExpiry(t *testing.T) {
	t.Parallel()

	mr := miniredis.RunT(t)
	conn := &RedisDBConn{
		Primary: redis.NewClient(&redis.Options{Addr: mr.Addr()}),
	}
	ctx := context.Background()
	const key = "idempotency:expire-key"

	ok, err := conn.SetNX(ctx, key, "v1", time.Second)
	require.NoError(t, err)
	require.True(t, ok)

	mr.FastForward(2 * time.Second)

	ok, err = conn.SetNX(ctx, key, "v2", time.Second)
	require.NoError(t, err)
	assert.True(t, ok, "SetNX should succeed after key expires")

	got, err := conn.GetString(ctx, key)
	require.NoError(t, err)
	assert.Equal(t, "v2", got)
}

func Test_connectRedisDB(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		password string
		dbName   int
	}{
		{name: "without authentication"},
		{name: "with authentication and database", password: "test-password", dbName: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			mr := miniredis.RunT(t)
			if tt.password != "" {
				mr.RequireAuth(tt.password)
			}

			client, dbName, closeConn, err := connectRedisDB(
				tt.password, mr.Host(), mr.Port(), tt.dbName, -1, 0, 0,
				time.Second, time.Second, time.Second, time.Second, false, SSLConfig{},
			)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, closeConn()) })
			assert.Equal(t, tt.dbName, dbName)

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			require.NoError(t, client.Set(ctx, "connection:test", "value", 0).Err())
			value, err := client.Get(ctx, "connection:test").Result()
			require.NoError(t, err)
			assert.Equal(t, "value", value)
			mr.Select(tt.dbName)
			stored, err := mr.Get("connection:test")
			require.NoError(t, err)
			assert.Equal(t, "value", stored)
		})
	}
}
