// Redis based implementation of ILocker interface.

package facilities

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

var (
	luaRefresh = redis.NewScript(`if redis.call("get", KEYS[1]) == ARGV[1] then return redis.call("pexpire", KEYS[1], ARGV[2]) else return 0 end`)
	luaRelease = redis.NewScript(`if redis.call("get", KEYS[1]) == ARGV[1] then return redis.call("del", KEYS[1]) else return 0 end`)
	luaPTTL    = redis.NewScript(`if redis.call("get", KEYS[1]) == ARGV[1] then return redis.call("pttl", KEYS[1]) else return -3 end`)
)

var (
	// ErrNotObtained is returned when a lock cannot be obtained.
	ErrNotObtained = errors.New("redislock: not obtained")

	// ErrLockNotHeld is returned when trying to release an inactive lock.
	ErrLockNotHeld = errors.New("redislock: lock not held")
)

// Locker represents an obtained, distributed lock.
type Locker struct {
	rc    *redis.Client
	key   string
	token string
}

// Key returns the redis key used by the lock.
func (l *Locker) Key() string {
	return l.key
}

// Token returns the token value set by the lock.
func (l *Locker) Token() string {
	return l.token
}

// TTL returns the remaining time-to-live of the lock. It returns 0 if the lock has expired.
func (l *Locker) TTL(ctx context.Context) (time.Duration, error) {
	if l.rc == nil {
		return 0, fmt.Errorf("redis client not initialized")
	}
	ctx = normalizeContext(ctx)
	res, err := luaPTTL.Run(ctx, l.rc, []string{l.key}, l.token).Result()
	if errors.Is(err, redis.Nil) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}

	if num, ok := res.(int64); ok && num > 0 {
		return time.Duration(num) * time.Millisecond, nil
	}
	return 0, nil
}

// Refresh extends the lock with a new TTL.
func (l *Locker) Refresh(ctx context.Context, ttl time.Duration) error {
	if l.rc == nil {
		return fmt.Errorf("redis client not initialized")
	}
	ctx = normalizeContext(ctx)
	ttlVal := strconv.FormatInt(ttl.Milliseconds(), 10)
	status, err := luaRefresh.Run(ctx, l.rc, []string{l.key}, l.token, ttlVal).Result()
	if err != nil {
		return err
	}
	if status == int64(1) {
		return nil
	}
	return ErrNotObtained
}

// Release manually releases the lock.
func (l *Locker) Release(ctx context.Context) error {
	if l.rc == nil {
		return fmt.Errorf("redis client not initialized")
	}
	ctx = normalizeContext(ctx)
	res, err := luaRelease.Run(ctx, l.rc, []string{l.key}, l.token).Result()
	if errors.Is(err, redis.Nil) {
		return ErrLockNotHeld
	}
	if err != nil {
		return err
	}

	if i, ok := res.(int64); !ok || i != 1 {
		return ErrLockNotHeld
	}
	return nil
}
