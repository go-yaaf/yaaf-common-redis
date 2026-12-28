package test

import (
	"context"
	"fmt"
	"testing"

	"github.com/go-yaaf/yaaf-common-redis/redis"
	"github.com/stretchr/testify/require"
)

func TestRedisCacheBinaryMarshal(t *testing.T) {
	skipCI(t)

	ctx := context.Background()
	uri := fmt.Sprintf("redis://localhost:%s", dbPort)
	cache, err := facilities.NewRedisDataCache(uri)
	require.NoError(t, err)
	defer cache.Close()

	err = cache.Ping(ctx, 5, 5)
	require.NoError(t, err)

	// Place item in the cache
	hero := list_of_heroes[1]
	err = cache.Set(ctx, hero.ID(), hero)
	require.NoError(t, err)

	// Get item from the cache
	expected, er := cache.Get(ctx, NewHero, hero.ID())
	require.NoError(t, er)

	require.Equal(t, hero, expected)

	fmt.Println("Done")
}
