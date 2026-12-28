package dbdrivers

import (
	"context"
	"os"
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
	t.Cleanup(func() { _ = conn.Primary.Close() })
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
	t.Cleanup(func() { _ = conn.Primary.Close() })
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
	mr := miniredis.RunT(t)
	const password = "local-test-password"
	mr.RequireAuth(password)
	ctx := context.Background()

	for _, tc := range []struct {
		name     string
		password string
		wantErr  string
	}{
		{name: "authenticated", password: password},
		{name: "missing-password", wantErr: "NOAUTH"},
		{name: "wrong-password", password: "incorrect", wantErr: "WRONGPASS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, db, closeClient, err := connectRedisDB(
				tc.password, mr.Host(), mr.Port(), 3, -1, 0, 0,
				time.Second, time.Second, time.Second, time.Second, false, SSLConfig{},
			)
			t.Cleanup(func() { assert.NoError(t, closeClient()) })
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.Nil(t, client)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, 3, db)
			require.NoError(t, client.Set(ctx, "isolated", "db3", 0).Err())
			assert.False(t, mr.DB(0).Exists("isolated"))
			got, err := mr.DB(3).Get("isolated")
			require.NoError(t, err)
			assert.Equal(t, "db3", got)

			zero := redis.NewClient(&redis.Options{Addr: mr.Addr(), Password: password})
			t.Cleanup(func() { _ = zero.Close() })
			require.ErrorIs(t, zero.Get(ctx, "isolated").Err(), redis.Nil)
			require.NoError(t, zero.Set(ctx, "isolated", "db0", 0).Err())
			got, err = client.Get(ctx, "isolated").Result()
			require.NoError(t, err)
			assert.Equal(t, "db3", got)
		})
	}
}

// Test_connectRedisDBCluster connects to a real Redis cluster when configured.
func Test_connectRedisDBCluster(t *testing.T) {
	hosts := os.Getenv("BEAN_TEST_REDIS_CLUSTER_HOSTS")
	if hosts == "" {
		t.Skip("BEAN_TEST_REDIS_CLUSTER_HOSTS is not set")
	}
	_, _, closeDB, err := connectRedisDB(os.Getenv("BEAN_TEST_REDIS_CLUSTER_PASSWORD"), hosts, "6379", 0,
		-2, 0, 0, 0, 0, 0, 0, false, SSLConfig{})
	require.NoError(t, err)
	assert.NoError(t, closeDB())
}
