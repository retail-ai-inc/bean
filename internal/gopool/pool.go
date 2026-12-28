// MIT License

// Copyright (c) The RAI Authors

// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:

// The above copyright notice and this permission notice shall be included in all
// copies or substantial portions of the Software.

// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
// SOFTWARE.

package gopool

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/panjf2000/ants/v2"
	"github.com/sourcegraph/conc/panics"
	"github.com/sourcegraph/conc/pool"
)

var (
	poolsMu         sync.RWMutex
	pools           = make(map[string]*ants.Pool)
	defaultPool     = initDefaultPool()
	defaultPoolMu   sync.Mutex
	defaultPoolRefs int
)

// NewPool creates a goroutine pool with the specified size and blocking tasks limit.
func NewPool(size *int, blockAfter *int) (*ants.Pool, error) {

	poolSize := -1 // capacity of the pool is unlimited by default
	if size != nil {
		poolSize = *size
	}

	maxBlockingTasks := 0 // unlimited blocking tasks by default
	if blockAfter != nil {
		maxBlockingTasks = *blockAfter
	}

	pool, err := ants.NewPool(poolSize, ants.WithMaxBlockingTasks(maxBlockingTasks))
	if err != nil {
		return nil, fmt.Errorf("gopool: initialization failed: %w", err)
	}

	return pool, nil
}

// Register makes a goroutine pool available by the provided name.
// If Register is called twice with the same name or if pool is nil,
// it returns error.
func Register(name string, pool *ants.Pool) error {

	if name == "" {
		return errors.New("gopool: register pool name is empty")
	}

	if pool == nil {
		return errors.New("gopool: register pool is nil")
	}

	poolsMu.Lock()
	defer poolsMu.Unlock()

	if _, dup := pools[name]; dup {
		return fmt.Errorf("gopool: register pool already exists with name %q", name)
	}

	pools[name] = pool
	return nil
}

// UnregisterAllPools removes all pools in non-blocking way.
// It releases the default pool as well.
func UnregisterAllPools() {
	poolsMu.Lock()
	defer poolsMu.Unlock()

	// Basically Release() is in non-blocking way,
	// which means it will release the pool immediately without waiting for the tasks to be finished.
	for _, pool := range pools {
		pool.Release()
	}
	pools = make(map[string]*ants.Pool) // Reset the pools

	if defaultPool != nil {
		defaultPool.Release()
		// Do not reset the default pool
	}
}

var ErrReleaseTimeout = errors.New("gopool: release timeout")

// ReleaseAllPools provides a func to removes all pools in blocking way with a timeout.
// It releases the default pool as well (see `RebootDefaultPool`).
//
// The pools are unregistered first, then released without holding the registry lock: a running task can still
// call `GetPool` (e.g. to submit a sub task, which then fails because the pool is closing) instead of blocking
// until the timeout. The pools are unregistered even if the release fails.
func ReleaseAllPools(timeout time.Duration) func() error {
	return func() error {
		if timeout <= 0 {
			UnregisterAllPools()
			return nil
		}

		ctx, cancel := context.WithTimeoutCause(context.Background(), timeout, ErrReleaseTimeout)
		defer cancel()

		poolsMu.Lock()
		toRelease := pools
		pools = make(map[string]*ants.Pool) // reset pools
		poolsMu.Unlock()

		// Basically ReleaseTimeout() is in blocking way,
		// which means it will wait for the tasks to be finished within the timeout.
		p := pool.New().WithContext(ctx).WithMaxGoroutines(len(toRelease) + 1)
		for name, pool := range toRelease {
			p.Go(releaser(name, pool, timeout))
		}
		if defaultPool != nil {
			p.Go(releaser("default", defaultPool, timeout))
		}
		// Do not reset the default pool

		return p.Wait()
	}
}

// ReleasePools unregisters and releases only the pools owned by this initialization.
// registered is populated during initialization; the returned cleanup runs only once.
func ReleasePools(registered map[string]*ants.Pool, timeout time.Duration) func() error {
	return sync.OnceValue(func() error {
		poolsMu.Lock()
		for name, p := range registered {
			if pools[name] == p {
				delete(pools, name)
			}
		}
		poolsMu.Unlock()

		if timeout <= 0 {
			for _, p := range registered {
				p.Release()
			}
			return nil
		}
		if len(registered) == 0 {
			return nil
		}
		ctx, cancel := context.WithTimeoutCause(context.Background(), timeout, ErrReleaseTimeout)
		defer cancel()
		group := pool.New().WithContext(ctx).WithMaxGoroutines(len(registered))
		for name, p := range registered {
			group.Go(releaser(name, p, timeout))
		}
		return group.Wait()
	})
}

// AcquireDefaultPool retains the shared default pool until its last instance closes.
func AcquireDefaultPool(timeout time.Duration) func() error {
	defaultPoolMu.Lock()
	if defaultPool.IsClosed() {
		defaultPool.Reboot()
	}
	defaultPoolRefs++
	defaultPoolMu.Unlock()

	return sync.OnceValue(func() error {
		defaultPoolMu.Lock()
		defer defaultPoolMu.Unlock()
		defaultPoolRefs--
		if defaultPoolRefs != 0 {
			return nil
		}
		// Block new acquisitions until release finishes, so they cannot reboot a pool still closing.
		if timeout <= 0 {
			defaultPool.Release()
			return nil
		}
		ctx, cancel := context.WithTimeoutCause(context.Background(), timeout, ErrReleaseTimeout)
		defer cancel()
		return releaser("default", defaultPool, timeout)(ctx)
	})
}

func releaser(name string, pool *ants.Pool, timeout time.Duration) func(context.Context) error {
	return func(ctx context.Context) (err error) {

		// For a short timeout value, check if the context is done before releasing.
		select {
		case <-ctx.Done():
			err := context.Cause(ctx)
			if errors.Is(err, ErrReleaseTimeout) {
				return fmt.Errorf("pool[%s] release cancelled due to timeout", name)
			} else {
				return fmt.Errorf("pool[%s] release cancelled: %w", name, err)
			}
		default:
		}

		var catcher panics.Catcher
		defer func() {
			if r := catcher.Recovered(); r != nil {
				err = fmt.Errorf("pool[%s] release: %w", name, r.AsError())
			}
		}()

		catcher.Try(func() {
			err = pool.ReleaseTimeout(timeout)
		})

		if err != nil {
			return fmt.Errorf("pool[%s] release: %w", name, err)
		}

		return nil
	}
}

// Pools returns a sorted list of the names of the registered pools.
func Pools() []string {
	poolsMu.RLock()
	defer poolsMu.RUnlock()

	list := make([]string, 0, len(pools))

	for name := range pools {
		list = append(list, name)
	}

	sort.Strings(list)
	return list
}

func GetPool(poolName string) (*ants.Pool, error) {
	poolsMu.RLock()
	pool, ok := pools[poolName]
	poolsMu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("gopool: unknown pool name %q", poolName)
	}

	return pool, nil
}

// RebootDefaultPool reopens the default pool if it was released (by `ReleaseAllPools` or `UnregisterAllPools`),
// e.g. when a new bean instance is created in the same process. A released default pool rejects new tasks until
// then, so that no task starts during a shutdown.
func RebootDefaultPool() {
	defaultPoolMu.Lock()
	defer defaultPoolMu.Unlock()
	if defaultPool != nil && defaultPool.IsClosed() {
		defaultPool.Reboot()
	}
}

// GetDefaultPool returns the default pool.
func GetDefaultPool() *ants.Pool {
	return defaultPool
}

func initDefaultPool() *ants.Pool {
	pool, err := ants.NewPool(-1)
	if err != nil {
		panic(fmt.Sprintf("gopool: default pool initialization failed: %v", err))
	}

	if pool == nil {
		panic("gopool: default pool is nil")
	}

	return pool
}
