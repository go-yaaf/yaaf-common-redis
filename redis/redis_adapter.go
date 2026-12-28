// Redis based implementation of IDataCache and IMessageBus interfaces.

package facilities

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/go-yaaf/yaaf-common/database"
	. "github.com/go-yaaf/yaaf-common/entity"
	. "github.com/go-yaaf/yaaf-common/messaging"
)

// region Data structure and methods  ----------------------------------------------------------------------------------

// subscriber is a private struct to hold subscription details.
type subscriber struct {
	ps        *redis.PubSub
	topics    []string
	isPattern bool
}

// RedisAdapter is a Redis-based implementation of the IDataCache and IMessageBus interfaces.
type RedisAdapter struct {
	rc   *redis.Client
	subs map[string]subscriber
	mu   sync.RWMutex

	uri string
}

var (
	_ database.IDataCache = (*RedisAdapter)(nil)
	_ IMessageBus         = (*RedisAdapter)(nil)
	_ database.ILocker    = (*Locker)(nil)
	_ IMessageProducer    = (*producer)(nil)
	_ IMessageConsumer    = (*consumer)(nil)
)

// NewRedisDataCache creates a Redis-backed database.IDataCache implementation.
// The URI parameter is a Redis connection string in the format:
// redis://user:password@host:port/db or rediss://user:password@host:port/db (TLS).
func NewRedisDataCache(URI string) (dbs database.IDataCache, err error) {
	redisClient, err := getRedisClient(URI)
	if err != nil {
		return nil, err
	}
	return &RedisAdapter{
		rc:   redisClient,
		subs: make(map[string]subscriber),
		uri:  URI,
	}, nil
}

// NewRedisMessageBus creates a Redis-backed messaging.IMessageBus implementation.
// The URI parameter is a Redis connection string in the format:
// redis://user:password@host:port/db or rediss://user:password@host:port/db (TLS).
func NewRedisMessageBus(URI string) (mq IMessageBus, err error) {
	redisClient, err := getRedisClient(URI)
	if err != nil {
		return nil, err
	}
	return &RedisAdapter{
		rc:   redisClient,
		subs: make(map[string]subscriber),
		uri:  URI,
	}, nil
}

// Ping tests connectivity for a given number of retries with a delay (in seconds) between retries.
func (r *RedisAdapter) Ping(ctx context.Context, retries uint, intervalInSeconds uint) error {
	if r.rc == nil {
		return fmt.Errorf("redis client not initialized")
	}

	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}

	var lastErr error
	for i := 0; i < int(retries); i++ {
		if err := r.rc.Ping(ctx).Err(); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if i+1 < int(retries) && intervalInSeconds > 0 {
			timer := time.NewTimer(time.Second * time.Duration(intervalInSeconds))
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	if lastErr != nil {
		return fmt.Errorf("no connection: %w", lastErr)
	}
	return fmt.Errorf("no connection")
}

// Close closes all active subscriptions, disconnects the client from Redis, and frees resources.
func (r *RedisAdapter) Close() error {
	r.mu.Lock()
	subs := make([]subscriber, 0, len(r.subs))
	for id, sub := range r.subs {
		subs = append(subs, sub)
		delete(r.subs, id)
	}
	r.mu.Unlock()

	for _, sub := range subs {
		if sub.ps != nil {
			_ = sub.ps.Close()
		}
	}

	if r.rc != nil {
		return r.rc.Close()
	}
	return nil
}

// CloneDataCache creates a new database.IDataCache instance connected to the same Redis URI.
func (r *RedisAdapter) CloneDataCache() (dbs database.IDataCache, err error) {
	return NewRedisDataCache(r.uri)
}

// CloneMessageBus creates a new messaging.IMessageBus instance connected to the same Redis URI.
func (r *RedisAdapter) CloneMessageBus() (dbs IMessageBus, err error) {
	return NewRedisMessageBus(r.uri)
}

// endregion

// region PRIVATE SECTION ----------------------------------------------------------------------------------------------

// String returns a safe, printable representation of the adapter with the redis
// password redacted. Implementing fmt.Stringer prevents the embedded connection
// credentials (held in the uri field for cloning) from leaking through %v/%+v logging.
func (r *RedisAdapter) String() string {
	return fmt.Sprintf("RedisAdapter{uri: %s}", redactURI(r.uri))
}

// redactURI masks credentials in a redis connection string (both userinfo passwords
// and sensitive query parameters) so it is safe to log or include in error messages.
func redactURI(uri string) string {
	if uri == "" {
		return ""
	}
	parsed, err := url.Parse(uri)
	if err != nil {
		// Can't parse - never echo back a value that may contain a password.
		return "<redacted>"
	}
	if parsed.User != nil {
		if _, hasPassword := parsed.User.Password(); hasPassword {
			parsed.User = url.UserPassword(parsed.User.Username(), "xxxxx")
		}
	}
	if parsed.RawQuery != "" {
		q := parsed.Query()
		modified := false
		for key := range q {
			switch strings.ToLower(key) {
			case "password", "pass", "secret", "token":
				q.Set(key, "xxxxx")
				modified = true
			}
		}
		if modified {
			parsed.RawQuery = q.Encode()
		}
	}
	return parsed.String()
}

// getRedisClient parses the Redis URI, configures the client name across pooled connections,
// and returns a new Redis client.
func getRedisClient(URI string) (*redis.Client, error) {
	options, err := redis.ParseURL(URI)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			return nil, fmt.Errorf("invalid redis URI (%s): %w", redactURI(URI), urlErr.Err)
		}
		return nil, fmt.Errorf("invalid redis URI (%s): %w", redactURI(URI), err)
	}

	if options.ClientName == "" {
		clientName := fmt.Sprintf("_:%d", os.Getegid())
		if path, er := os.Executable(); er == nil {
			clientName = fmt.Sprintf("%s:%d", filepath.Base(path), os.Getegid())
		}
		options.ClientName = clientName
	}

	redisClient := redis.NewClient(options)
	if redisClient == nil {
		return nil, fmt.Errorf("cannot create redis client")
	}
	return redisClient, nil
}

// normalizeContext returns ctx if non-nil, otherwise context.Background().
func normalizeContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// rawToEntity converts raw serialized bytes into an Entity constructed by factory.
func rawToEntity(factory EntityFactory, bytes []byte) (Entity, error) {
	if factory == nil {
		return nil, fmt.Errorf("entity factory cannot be nil")
	}
	ent := factory()
	if err := Unmarshal(bytes, &ent); err != nil {
		return nil, err
	}
	return ent, nil
}

// entityToRaw serializes an Entity into raw bytes.
func entityToRaw(entity Entity) ([]byte, error) {
	return Marshal(entity)
}

// rawToMessage converts raw serialized bytes into an IMessage constructed by factory.
func rawToMessage(factory MessageFactory, bytes []byte) (IMessage, error) {
	if factory == nil {
		return nil, fmt.Errorf("message factory cannot be nil")
	}
	msg := factory()
	if err := Unmarshal(bytes, &msg); err != nil {
		return nil, err
	}
	return msg, nil
}

// messageToRaw serializes an IMessage into raw bytes.
func messageToRaw(message IMessage) ([]byte, error) {
	return Marshal(message)
}

// endregion
