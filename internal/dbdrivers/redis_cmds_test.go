package dbdrivers

import (
	"context"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTestRedisConns returns a standalone and a cluster connection to the same miniredis server (miniredis answers
// CLUSTER SLOTS as a single node owning every slot).
func newTestRedisConns(t *testing.T) (*miniredis.Miniredis, map[string]*RedisDBConn) {
	t.Helper()
	mr := miniredis.RunT(t)
	conns := make(map[string]*RedisDBConn)
	for _, protocol := range []struct {
		name  string
		value int
	}{
		{name: "default", value: 0},
		{name: "resp2", value: 2},
	} {
		// Leave identity and maintenance notifications at their library defaults.
		standalone := redis.NewClient(&redis.Options{Addr: mr.Addr(), Protocol: protocol.value})
		cluster := redis.NewClusterClient(&redis.ClusterOptions{Addrs: []string{mr.Addr()}, Protocol: protocol.value})
		t.Cleanup(func() {
			_ = standalone.Close()
			_ = cluster.Close()
		})
		conns["standalone/"+protocol.name] = &RedisDBConn{Primary: standalone}
		conns["cluster/"+protocol.name] = &RedisDBConn{Primary: cluster, isCluster: true}
	}
	return mr, conns
}

func TestRedisDBConn_RPush(t *testing.T) {
	ctx := context.Background()
	mr, conns := newTestRedisConns(t)
	for name, conn := range conns {
		t.Run(name, func(t *testing.T) {
			key := "list:" + name
			require.NoError(t, conn.RPush(ctx, key, []string{"a", "b"}))
			require.NoError(t, conn.RPush(ctx, key, []string{"c"}))
			require.NoError(t, conn.RPush(ctx, key, nil))

			got, err := mr.List(key)
			require.NoError(t, err)
			assert.Equal(t, []string{"a", "b", "c"}, got)
		})
	}
}

// MGet returns one entry per key, nil for a missing key, in both modes.
func TestRedisDBConn_MGetMissingKey(t *testing.T) {
	ctx := context.Background()
	mr, conns := newTestRedisConns(t)
	require.NoError(t, mr.Set("a", "1"))
	require.NoError(t, mr.Set("c", "3"))

	for name, conn := range conns {
		t.Run(name, func(t *testing.T) {
			got, err := conn.MGet(ctx, "a", "b", "c")
			require.NoError(t, err)
			assert.Equal(t, []interface{}{"1", nil, "3"}, got)
		})
	}
}

func TestRedisDBConn_KeysAndDelKey(t *testing.T) {
	ctx := context.Background()
	mr, conns := newTestRedisConns(t)

	for name, conn := range conns {
		t.Run(name, func(t *testing.T) {
			mr.FlushAll()
			for _, k := range []string{"user:1", "user:2", "{other}:3", "cart:1"} {
				require.NoError(t, mr.Set(k, "v"))
			}

			keys, err := conn.Keys(ctx, "user:*")
			require.NoError(t, err)
			assert.ElementsMatch(t, []string{"user:1", "user:2"}, keys)

			require.NoError(t, conn.DelKey(ctx, "user:1", "{other}:3", "missing"))
			assert.False(t, mr.Exists("user:1"))
			assert.False(t, mr.Exists("{other}:3"))
			assert.True(t, mr.Exists("user:2"))
		})
	}
}

func TestRedisDBConn_PipelineMixedErrors(t *testing.T) {
	ctx := context.Background()
	mr, conns := newTestRedisConns(t)
	require.NoError(t, mr.Set("{value}:string", "value"))
	mr.HSet("{hash}:hash", "field", "present")
	for name, conn := range conns {
		t.Run(name, func(t *testing.T) {
			for _, missingFirst := range []bool{true, false} {
				pipe := conn.Pipeline()
				var missing, wrong *redis.StringCmd
				if missingFirst {
					missing = pipe.Get(ctx, "{missing}:key")
					wrong = pipe.Get(ctx, "{hash}:hash")
				} else {
					wrong = pipe.Get(ctx, "{hash}:hash")
					missing = pipe.Get(ctx, "{missing}:key")
				}
				good := pipe.Get(ctx, "{value}:string")
				_, err := pipe.Exec(ctx)
				require.Error(t, err)
				assert.ErrorIs(t, missing.Err(), redis.Nil)
				assert.ErrorContains(t, wrong.Err(), "WRONGTYPE")
				assert.NoError(t, good.Err())
				assert.Equal(t, "value", good.Val())

				keys := []string{"{missing}:key", "{hash}:hash", "{value}:string"}
				if !missingFirst {
					keys[0], keys[1] = keys[1], keys[0]
				}
				// The cluster MGET wrapper must inspect every command, even after redis.Nil.
				if conn.isCluster {
					_, err = conn.MGet(ctx, keys...)
					assert.ErrorContains(t, err, "WRONGTYPE")
				}
			}

			got, err := conn.HGets(ctx, map[string]string{"{missing}:key": "field", "{hash}:hash": "field"})
			require.NoError(t, err)
			assert.Equal(t, map[string]string{"{missing}:key": "", "{hash}:hash": "present"}, got)
			_, err = conn.HGets(ctx, map[string]string{
				"{missing}:key": "field", "{hash}:hash": "field", "{value}:string": "field",
			})
			assert.ErrorContains(t, err, "WRONGTYPE")
		})
	}
}

type scriptCommandHook struct {
	commands []string
}

func (h *scriptCommandHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h *scriptCommandHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func (h *scriptCommandHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "eval" || cmd.Name() == "evalsha" {
			h.commands = append(h.commands, cmd.Name())
		}
		return next(ctx, cmd)
	}
}

func TestRedisDBConn_RunScriptCache(t *testing.T) {
	ctx := context.Background()
	_, conns := newTestRedisConns(t)
	script := redis.NewScript(`return redis.call("INCRBY", KEYS[1], ARGV[1])`)
	for name, conn := range conns {
		t.Run(name, func(t *testing.T) {
			hook := &scriptCommandHook{}
			conn.Primary.AddHook(hook)
			require.NoError(t, conn.Primary.ScriptFlush(ctx).Err())
			key := "script:" + name
			for _, stage := range []struct {
				name     string
				want     int64
				commands []string
			}{
				{name: "cold", want: 2, commands: []string{"evalsha", "eval"}},
				{name: "hot", want: 4, commands: []string{"evalsha"}},
				{name: "flushed", want: 6, commands: []string{"evalsha", "eval"}},
			} {
				t.Run(stage.name, func(t *testing.T) {
					if stage.name == "flushed" {
						require.NoError(t, conn.Primary.ScriptFlush(ctx).Err())
						_, err := conn.EvalSha(ctx, script.Hash(), []string{key}, 2)
						require.ErrorContains(t, err, "NOSCRIPT")
					}
					hook.commands = nil
					got, err := conn.Run(ctx, script, []string{key}, 2)
					require.NoError(t, err)
					assert.Equal(t, stage.want, got)
					assert.Equal(t, stage.commands, hook.commands)
				})
			}
		})
	}
}

func TestRedisDBConn_MSetWithTTL_InvalidKey(t *testing.T) {
	_, conns := newTestRedisConns(t)
	for name, conn := range conns {
		t.Run(name, func(t *testing.T) {
			assert.NotPanics(t, func() {
				err := conn.MSetWithTTL(context.Background(), 0, []interface{}{1, "v"})
				assert.ErrorIs(t, err, ErrRedisInvalidParameter)
			})
		})
	}
}
