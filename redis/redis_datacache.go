// Redis based implementation of IDataCache interface.

package facilities

import (
	"context"
	"fmt"
	"time"

	. "github.com/go-yaaf/yaaf-common/database"
	. "github.com/go-yaaf/yaaf-common/entity"
)

// itemToBytes converts a Redis MGet reply element (string or []byte) to []byte.
func itemToBytes(item any) ([]byte, bool) {
	switch v := item.(type) {
	case string:
		return []byte(v), true
	case []byte:
		return v, true
	default:
		return nil, false
	}
}

// region Key actions ----------------------------------------------------------------------------------------------

// GetRaw gets the value of a key as a raw byte slice.
func (r *RedisAdapter) GetRaw(ctx context.Context, key string) ([]byte, error) {
	ctx = normalizeContext(ctx)
	return r.rc.Get(ctx, key).Bytes()
}

// Get gets the value of a key and decodes it into an entity.
func (r *RedisAdapter) Get(ctx context.Context, factory EntityFactory, key string) (Entity, error) {
	bytes, err := r.GetRaw(ctx, key)
	if err != nil {
		return nil, err
	}
	return rawToEntity(factory, bytes)
}

// SetRaw sets the value of a key from a byte slice, with an optional expiration.
func (r *RedisAdapter) SetRaw(ctx context.Context, key string, bytes []byte, expiration ...time.Duration) error {
	ctx = normalizeContext(ctx)
	var exp time.Duration
	if len(expiration) > 0 {
		exp = expiration[0]
	}
	return r.rc.Set(ctx, key, bytes, exp).Err()
}

// Set sets the value of a key from an entity, with an optional expiration.
func (r *RedisAdapter) Set(ctx context.Context, key string, entity Entity, expiration ...time.Duration) error {
	bytes, err := entityToRaw(entity)
	if err != nil {
		return err
	}
	return r.SetRaw(ctx, key, bytes, expiration...)
}

// SetNX sets the value of a key from an entity only if the key does not already exist.
// It returns false if the key exists. An optional expiration can be provided.
func (r *RedisAdapter) SetNX(ctx context.Context, key string, entity Entity, expiration ...time.Duration) (bool, error) {
	bytes, err := entityToRaw(entity)
	if err != nil {
		return false, err
	}
	return r.SetRawNX(ctx, key, bytes, expiration...)
}

// SetRawNX sets the value of a key from a byte slice only if the key does not already exist.
// It returns false if the key exists. An optional expiration can be provided.
func (r *RedisAdapter) SetRawNX(ctx context.Context, key string, bytes []byte, expiration ...time.Duration) (bool, error) {
	ctx = normalizeContext(ctx)
	var exp time.Duration
	if len(expiration) > 0 {
		exp = expiration[0]
	}
	return r.rc.SetNX(ctx, key, bytes, exp).Result()
}

// Del deletes one or more keys.
func (r *RedisAdapter) Del(ctx context.Context, keys ...string) error {
	ctx = normalizeContext(ctx)
	return r.rc.Del(ctx, keys...).Err()
}

// GetKeys gets the values of all the given keys as entities.
func (r *RedisAdapter) GetKeys(ctx context.Context, factory EntityFactory, keys ...string) ([]Entity, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if factory == nil {
		return nil, fmt.Errorf("entity factory cannot be nil")
	}
	if len(keys) == 0 {
		return make([]Entity, 0), nil
	}

	list, err := r.rc.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, err
	}

	entities := make([]Entity, 0, len(list))
	for i, item := range list {
		if item == nil {
			continue
		}
		raw, ok := itemToBytes(item)
		if !ok {
			return nil, fmt.Errorf("unexpected value type %T for key %s", item, keys[i])
		}
		ent, unmarshalErr := rawToEntity(factory, raw)
		if unmarshalErr != nil {
			return nil, fmt.Errorf("failed to unmarshal entity for key %s: %w", keys[i], unmarshalErr)
		}
		entities = append(entities, ent)
	}
	return entities, nil
}

// GetRawKeys gets the raw values of all the given keys.
func (r *RedisAdapter) GetRawKeys(ctx context.Context, keys ...string) ([]Tuple[string, []byte], error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return make([]Tuple[string, []byte], 0), nil
	}

	list, err := r.rc.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, err
	}

	tuples := make([]Tuple[string, []byte], 0, len(list))
	for i, item := range list {
		if item == nil || i >= len(keys) {
			continue
		}
		raw, ok := itemToBytes(item)
		if !ok {
			return nil, fmt.Errorf("unexpected value type %T for key %s", item, keys[i])
		}
		tuples = append(tuples, Tuple[string, []byte]{Key: keys[i], Value: raw})
	}
	return tuples, nil
}

// AddRaw sets the byte slice value of a key only if the key does not exist.
func (r *RedisAdapter) AddRaw(ctx context.Context, key string, bytes []byte, expiration time.Duration) (bool, error) {
	ctx = normalizeContext(ctx)
	return r.rc.SetNX(ctx, key, bytes, expiration).Result()
}

// Add sets the value of a key from an entity only if the key does not exist.
func (r *RedisAdapter) Add(ctx context.Context, key string, entity Entity, expiration time.Duration) (bool, error) {
	bytes, err := entityToRaw(entity)
	if err != nil {
		return false, err
	}
	return r.AddRaw(ctx, key, bytes, expiration)
}

// Rename renames a key.
func (r *RedisAdapter) Rename(ctx context.Context, key string, newKey string) error {
	ctx = normalizeContext(ctx)
	return r.rc.Rename(ctx, key, newKey).Err()
}

// Scan iterates through keys from the provided cursor that match a pattern.
func (r *RedisAdapter) Scan(ctx context.Context, from uint64, match string, count int64) (keys []string, cursor uint64, err error) {
	ctx = normalizeContext(ctx)
	return r.rc.Scan(ctx, from, match, count).Result()
}

// Exists checks if a key exists.
func (r *RedisAdapter) Exists(ctx context.Context, key string) (result bool, err error) {
	ctx = normalizeContext(ctx)
	val, err := r.rc.Exists(ctx, key).Result()
	if err != nil {
		return false, err
	}
	return val > 0, nil
}

// endregion

// region Hash actions ---------------------------------------------------------------------------------------------

// HGet gets the value of a hash field and decodes it into an entity.
func (r *RedisAdapter) HGet(ctx context.Context, factory EntityFactory, key, field string) (Entity, error) {
	bytes, err := r.HGetRaw(ctx, key, field)
	if err != nil {
		return nil, err
	}
	return rawToEntity(factory, bytes)
}

// HGetRaw gets the raw value of a hash field as a byte slice.
func (r *RedisAdapter) HGetRaw(ctx context.Context, key, field string) ([]byte, error) {
	ctx = normalizeContext(ctx)
	return r.rc.HGet(ctx, key, field).Bytes()
}

// HKeys gets all the fields in a hash.
func (r *RedisAdapter) HKeys(ctx context.Context, key string) ([]string, error) {
	ctx = normalizeContext(ctx)
	return r.rc.HKeys(ctx, key).Result()
}

// HGetAll gets all the fields and values in a hash and decodes them into entities.
func (r *RedisAdapter) HGetAll(ctx context.Context, factory EntityFactory, key string) (map[string]Entity, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if factory == nil {
		return nil, fmt.Errorf("entity factory cannot be nil")
	}

	vals, err := r.rc.HGetAll(ctx, key).Result()
	if err != nil {
		return nil, err
	}
	result := make(map[string]Entity, len(vals))
	for k, str := range vals {
		ent, er := rawToEntity(factory, []byte(str))
		if er != nil {
			return nil, fmt.Errorf("failed to unmarshal field %s in hash %s: %w", k, key, er)
		}
		result[k] = ent
	}
	return result, nil
}

// HGetRawAll gets all the fields and their raw values in a hash.
func (r *RedisAdapter) HGetRawAll(ctx context.Context, key string) (map[string][]byte, error) {
	ctx = normalizeContext(ctx)
	vals, err := r.rc.HGetAll(ctx, key).Result()
	if err != nil {
		return nil, err
	}
	result := make(map[string][]byte, len(vals))
	for k, str := range vals {
		result[k] = []byte(str)
	}
	return result, nil
}

// HSet sets the value of a hash field from an entity.
func (r *RedisAdapter) HSet(ctx context.Context, key, field string, entity Entity) error {
	ctx = normalizeContext(ctx)
	bytes, err := entityToRaw(entity)
	if err != nil {
		return err
	}
	return r.rc.HSet(ctx, key, field, bytes).Err()
}

// HSetRaw sets the raw value of a hash field from a byte slice.
func (r *RedisAdapter) HSetRaw(ctx context.Context, key, field string, bytes []byte) error {
	ctx = normalizeContext(ctx)
	return r.rc.HSet(ctx, key, field, bytes).Err()
}

// HSetNX sets the value of a hash field from an entity only if the field does not already exist.
// Returns false if the field already exists.
func (r *RedisAdapter) HSetNX(ctx context.Context, key string, field string, entity Entity) (bool, error) {
	ctx = normalizeContext(ctx)
	bytes, err := entityToRaw(entity)
	if err != nil {
		return false, err
	}
	return r.rc.HSetNX(ctx, key, field, bytes).Result()
}

// HSetRawNX sets the raw value of a hash field from a byte slice only if the field does not already exist.
// Returns false if the field already exists.
func (r *RedisAdapter) HSetRawNX(ctx context.Context, key string, field string, bytes []byte) (bool, error) {
	ctx = normalizeContext(ctx)
	return r.rc.HSetNX(ctx, key, field, bytes).Result()
}

// HDel deletes one or more hash fields.
func (r *RedisAdapter) HDel(ctx context.Context, key string, fields ...string) error {
	ctx = normalizeContext(ctx)
	return r.rc.HDel(ctx, key, fields...).Err()
}

// HAdd sets the value of a hash field from an entity only if the field does not exist.
// This is an alias for HSetNX.
func (r *RedisAdapter) HAdd(ctx context.Context, key, field string, entity Entity) (bool, error) {
	return r.HSetNX(ctx, key, field, entity)
}

// HAddRaw sets the raw value of a hash field from a byte slice only if the field does not exist.
// This is an alias for HSetRawNX.
func (r *RedisAdapter) HAddRaw(ctx context.Context, key, field string, bytes []byte) (bool, error) {
	return r.HSetRawNX(ctx, key, field, bytes)
}

// HExists checks if a field exists in a hash.
func (r *RedisAdapter) HExists(ctx context.Context, key, field string) (bool, error) {
	ctx = normalizeContext(ctx)
	return r.rc.HExists(ctx, key, field).Result()
}

// endregion

// region List actions ---------------------------------------------------------------------------------------------

// RPush appends one or multiple values to a list.
func (r *RedisAdapter) RPush(ctx context.Context, key string, value ...Entity) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(value) == 0 {
		return nil
	}
	values := make([]any, 0, len(value))
	for _, v := range value {
		bytes, err := entityToRaw(v)
		if err != nil {
			return fmt.Errorf("failed to marshal entity: %w", err)
		}
		values = append(values, bytes)
	}
	return r.rc.RPush(ctx, key, values...).Err()
}

// LPush prepends one or multiple values to a list.
func (r *RedisAdapter) LPush(ctx context.Context, key string, value ...Entity) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(value) == 0 {
		return nil
	}
	values := make([]any, 0, len(value))
	for _, v := range value {
		bytes, err := entityToRaw(v)
		if err != nil {
			return fmt.Errorf("failed to marshal entity: %w", err)
		}
		values = append(values, bytes)
	}
	return r.rc.LPush(ctx, key, values...).Err()
}

// RPop removes and gets the last element in a list.
func (r *RedisAdapter) RPop(ctx context.Context, factory EntityFactory, key string) (Entity, error) {
	ctx = normalizeContext(ctx)
	if factory == nil {
		return nil, fmt.Errorf("entity factory cannot be nil")
	}
	bytes, err := r.rc.RPop(ctx, key).Bytes()
	if err != nil {
		return nil, err
	}
	return rawToEntity(factory, bytes)
}

// LPop removes and gets the first element in a list.
func (r *RedisAdapter) LPop(ctx context.Context, factory EntityFactory, key string) (entity Entity, err error) {
	ctx = normalizeContext(ctx)
	if factory == nil {
		return nil, fmt.Errorf("entity factory cannot be nil")
	}
	bytes, err := r.rc.LPop(ctx, key).Bytes()
	if err != nil {
		return nil, err
	}
	return rawToEntity(factory, bytes)
}

// BRPop is a blocking version of RPop. It removes and gets the last element in a list,
// or blocks until one is available, ctx is cancelled, or the timeout is reached.
func (r *RedisAdapter) BRPop(ctx context.Context, factory EntityFactory, timeout time.Duration, keys ...string) (key string, entity Entity, err error) {
	ctx = normalizeContext(ctx)
	if factory == nil {
		return "", nil, fmt.Errorf("entity factory cannot be nil")
	}
	result, er := r.rc.BRPop(ctx, timeout, keys...).Result()
	if er != nil {
		return "", nil, er
	}
	if len(result) < 2 {
		return "", nil, fmt.Errorf("unexpected redis pop reply length: %d", len(result))
	}
	key = result[0]
	entity, err = rawToEntity(factory, []byte(result[1]))
	return key, entity, err
}

// BLPop is a blocking version of LPop. It removes and gets the first element in a list,
// or blocks until one is available, ctx is cancelled, or the timeout is reached.
func (r *RedisAdapter) BLPop(ctx context.Context, factory EntityFactory, timeout time.Duration, keys ...string) (key string, entity Entity, err error) {
	ctx = normalizeContext(ctx)
	if factory == nil {
		return "", nil, fmt.Errorf("entity factory cannot be nil")
	}
	result, er := r.rc.BLPop(ctx, timeout, keys...).Result()
	if er != nil {
		return "", nil, er
	}
	if len(result) < 2 {
		return "", nil, fmt.Errorf("unexpected redis pop reply length: %d", len(result))
	}
	key = result[0]
	entity, err = rawToEntity(factory, []byte(result[1]))
	return key, entity, err
}

// LRange gets a range of elements from a list.
func (r *RedisAdapter) LRange(ctx context.Context, factory EntityFactory, key string, start, stop int64) ([]Entity, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if factory == nil {
		return nil, fmt.Errorf("entity factory cannot be nil")
	}

	list, err := r.rc.LRange(ctx, key, start, stop).Result()
	if err != nil {
		return nil, err
	}
	result := make([]Entity, 0, len(list))
	for _, str := range list {
		ent, er := rawToEntity(factory, []byte(str))
		if er != nil {
			return nil, fmt.Errorf("failed to unmarshal element in list %s: %w", key, er)
		}
		result = append(result, ent)
	}
	return result, nil
}

// LLen gets the length of a list.
func (r *RedisAdapter) LLen(ctx context.Context, key string) (result int64) {
	ctx = normalizeContext(ctx)
	return r.rc.LLen(ctx, key).Val()
}

// endregion

// region Distribute Locker actions ------------------------------------------------------------------------------------

// ObtainLocker tries to obtain a new lock using a key with a given TTL.
// It returns an ILocker instance if the lock is obtained, or an error otherwise.
func (r *RedisAdapter) ObtainLocker(ctx context.Context, key string, ttl time.Duration) (ILocker, error) {
	// Create a cryptographically strong, unguessable token.
	// The token authenticates lock ownership in the Release/Refresh/TTL Lua scripts,
	// so it must be unpredictable (a timestamp-based ID would be forgeable).
	token := GUID()

	ok, err := r.SetRawNX(ctx, key, []byte(token), ttl)
	if err != nil {
		return nil, err
	}
	if ok {
		return &Locker{rc: r.rc, key: key, token: token}, nil
	}
	return nil, fmt.Errorf("locker key already exists: %w", ErrNotObtained)
}

// endregion
