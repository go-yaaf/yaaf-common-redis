package facilities

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/go-yaaf/yaaf-common/entity"
	"github.com/go-yaaf/yaaf-common/messaging"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type badEntity struct {
	entity.BaseEntity
	Fn func() `json:"fn"`
}

func (b *badEntity) TABLE() string { return "bad" }

type badMessage struct {
	messaging.BaseMessage
	Fn func() `json:"fn"`
}

func (m *badMessage) Payload() any { return nil }

func TestRedactURIAndString(t *testing.T) {
	tests := []struct {
		name     string
		uri      string
		expected string
	}{
		{name: "empty", uri: "", expected: ""},
		{name: "no password", uri: "redis://localhost:6379/0", expected: "redis://localhost:6379/0"},
		{name: "userinfo password", uri: "rediss://alice:s3cr3t@redis.internal:6380/2", expected: "rediss://alice:xxxxx@redis.internal:6380/2"},
		{name: "query password and token", uri: "redis://localhost:6379/0?password=abc&Token=xyz&client_name=app", expected: "redis://localhost:6379/0?Token=xxxxx&client_name=app&password=xxxxx"},
		{name: "malformed uri", uri: "redis://user:supersecret@:badport", expected: "<redacted>"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, redactURI(tc.uri))
			adapter := &RedisAdapter{uri: tc.uri}
			assert.Equal(t, "RedisAdapter{uri: "+tc.expected+"}", adapter.String())
		})
	}
}

func TestGetRedisClient(t *testing.T) {
	t.Run("malformed URI error does not leak password", func(t *testing.T) {
		secret := "TopSecretPassword123"
		_, err := getRedisClient("redis://alice:" + secret + "@:invalid")
		require.Error(t, err)
		assert.NotContains(t, err.Error(), secret)
	})

	t.Run("invalid scheme error does not leak password", func(t *testing.T) {
		secret := "AnotherSecret456"
		_, err := getRedisClient("http://alice:" + secret + "@localhost:6379")
		require.Error(t, err)
		assert.NotContains(t, err.Error(), secret)
		assert.Contains(t, err.Error(), "xxxxx")
	})

	t.Run("sets default client name", func(t *testing.T) {
		rc, err := getRedisClient("redis://localhost:6379/0")
		require.NoError(t, err)
		defer rc.Close()
		assert.NotEmpty(t, rc.Options().ClientName)
	})

	t.Run("preserves explicit client_name from URI", func(t *testing.T) {
		rc, err := getRedisClient("redis://localhost:6379/0?client_name=custom-client")
		require.NoError(t, err)
		defer rc.Close()
		assert.Equal(t, "custom-client", rc.Options().ClientName)
	})
}

func TestNormalizeContext(t *testing.T) {
	//nolint:staticcheck // intentionally testing nil context fallback
	assert.NotNil(t, normalizeContext(nil))

	type ctxKey string
	ctx := context.WithValue(context.Background(), ctxKey("k"), "v")
	assert.Equal(t, ctx, normalizeContext(ctx))
}

func TestItemToBytes(t *testing.T) {
	b, ok := itemToBytes("hello")
	require.True(t, ok)
	assert.Equal(t, []byte("hello"), b)

	b, ok = itemToBytes([]byte("world"))
	require.True(t, ok)
	assert.Equal(t, []byte("world"), b)

	_, ok = itemToBytes(nil)
	assert.False(t, ok)

	_, ok = itemToBytes(12345)
	assert.False(t, ok)
}

func TestPingGuards(t *testing.T) {
	r := &RedisAdapter{}
	err := r.Ping(context.Background(), 1, 0)
	require.Error(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rc, err := getRedisClient("redis://localhost:6379/0")
	require.NoError(t, err)
	defer rc.Close()

	r2 := &RedisAdapter{rc: rc}
	err = r2.Ping(ctx, 1, 0)
	require.ErrorIs(t, err, context.Canceled)
}

func TestDataCacheGuards(t *testing.T) {
	r := &RedisAdapter{subs: make(map[string]subscriber)}
	ctx := context.Background()
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()

	entFactory := func() entity.Entity { return &entity.BaseEntity{} }

	// Empty keys return empty slices without touching Redis.
	ents, err := r.GetKeys(ctx, entFactory)
	require.NoError(t, err)
	assert.Empty(t, ents)

	raws, err := r.GetRawKeys(ctx)
	require.NoError(t, err)
	assert.Empty(t, raws)

	// Cancelled contexts fail fast.
	_, err = r.GetKeys(canceledCtx, entFactory, "k")
	require.ErrorIs(t, err, context.Canceled)
	_, err = r.GetRawKeys(canceledCtx, "k")
	require.ErrorIs(t, err, context.Canceled)
	_, err = r.HGetAll(canceledCtx, entFactory, "h")
	require.ErrorIs(t, err, context.Canceled)
	_, err = r.LRange(canceledCtx, entFactory, "l", 0, -1)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, r.RPush(canceledCtx, "l", &entity.BaseEntity{}), context.Canceled)
	require.ErrorIs(t, r.LPush(canceledCtx, "l", &entity.BaseEntity{}), context.Canceled)

	// Nil factories are rejected before touching Redis.
	_, err = r.GetKeys(ctx, nil, "k")
	require.Error(t, err)
	_, err = r.HGetAll(ctx, nil, "h")
	require.Error(t, err)
	_, err = r.LRange(ctx, nil, "l", 0, -1)
	require.Error(t, err)
	_, err = r.RPop(ctx, nil, "l")
	require.Error(t, err)
	_, err = r.LPop(ctx, nil, "l")
	require.Error(t, err)
	_, _, err = r.BRPop(ctx, nil, time.Second, "l")
	require.Error(t, err)
	_, _, err = r.BLPop(ctx, nil, time.Second, "l")
	require.Error(t, err)

	// Unmarshalable entities return wrapped errors instead of being silently dropped.
	bad := &badEntity{Fn: func() {}}
	require.Error(t, r.RPush(ctx, "l", bad))
	require.Error(t, r.LPush(ctx, "l", bad))
}

func TestMessageBusGuards(t *testing.T) {
	r := &RedisAdapter{subs: make(map[string]subscriber)}
	ctx := context.Background()
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()

	msgFactory := func() messaging.IMessage { return &badMessage{} }
	cb := func(messaging.IMessage) bool { return true }

	// Subscribe validation.
	_, err := r.Subscribe(canceledCtx, "s", msgFactory, cb, "t")
	require.ErrorIs(t, err, context.Canceled)
	_, err = r.Subscribe(ctx, "s", nil, cb, "t")
	require.Error(t, err)
	_, err = r.Subscribe(ctx, "s", msgFactory, nil, "t")
	require.Error(t, err)
	_, err = r.Subscribe(ctx, "s", msgFactory, cb)
	require.Error(t, err)

	// Consumer / producer validation.
	_, err = r.CreateConsumer(canceledCtx, "s", msgFactory, "t")
	require.ErrorIs(t, err, context.Canceled)
	_, err = r.CreateConsumer(ctx, "s", nil, "t")
	require.Error(t, err)
	_, err = r.CreateConsumer(ctx, "s", msgFactory)
	require.Error(t, err)
	_, err = r.CreateProducer(canceledCtx, "t")
	require.ErrorIs(t, err, context.Canceled)

	// Publish / Push handle cancelled ctx, nil messages, and marshal errors.
	require.ErrorIs(t, r.Publish(canceledCtx, nil), context.Canceled)
	require.NoError(t, r.Publish(ctx, nil))
	require.Error(t, r.Publish(ctx, &badMessage{Fn: func() {}}))

	require.ErrorIs(t, r.Push(canceledCtx, nil), context.Canceled)
	require.NoError(t, r.Push(ctx, nil))
	require.Error(t, r.Push(ctx, &badMessage{Fn: func() {}}))

	prod := &producer{topic: "t"}
	require.ErrorIs(t, prod.Publish(canceledCtx, nil), context.Canceled)
	require.NoError(t, prod.Publish(ctx, nil))
	require.Error(t, prod.Publish(ctx, &badMessage{Fn: func() {}}))

	// Pop validation.
	_, err = r.Pop(canceledCtx, msgFactory, time.Second, "q")
	require.ErrorIs(t, err, context.Canceled)
	_, err = r.Pop(ctx, nil, time.Second, "q")
	require.Error(t, err)
	_, err = r.Pop(ctx, msgFactory, time.Second)
	require.Error(t, err)

	// Unsubscribe validation.
	assert.False(t, r.Unsubscribe(canceledCtx, "id"))
	assert.False(t, r.Unsubscribe(ctx, "missing"))
}

func TestLockerGuards(t *testing.T) {
	l := &Locker{key: "lock:1", token: "tok"}
	assert.Equal(t, "lock:1", l.Key())
	assert.Equal(t, "tok", l.Token())

	ctx := context.Background()
	_, err := l.TTL(ctx)
	require.Error(t, err)
	require.Error(t, l.Refresh(ctx, time.Second))
	require.Error(t, l.Release(ctx))
}

func TestConcurrentCloseAndRead(t *testing.T) {
	// Concurrent consumer.Close() calls must be race-free.
	c := &consumer{}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			assert.NoError(t, c.Close())
		}()
	}
	wg.Wait()

	// consumer.Read returns error on closed channel or cancelled context.
	closedCh := make(chan *redis.Message)
	close(closedCh)
	c2 := &consumer{ch: closedCh, factory: func() messaging.IMessage { return &badMessage{} }}
	_, err := c2.Read(context.Background(), time.Second)
	require.Error(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = c2.Read(ctx, time.Second)
	require.ErrorIs(t, err, context.Canceled)

	// Concurrent RedisAdapter.Close() and Unsubscribe() must be race-free.
	r := &RedisAdapter{subs: map[string]subscriber{
		"s1": {topics: []string{"t1"}},
		"s2": {topics: []string{"t2"}},
	}}
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = r.Close()
		}()
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				r.Unsubscribe(context.Background(), "s1")
			} else {
				r.Unsubscribe(context.Background(), "s2")
			}
		}(i)
	}
	wg.Wait()
}
