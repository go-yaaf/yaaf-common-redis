// Integration tests of Redis data cache implementations
//

package test

import (
	"context"
	"fmt"
	"testing"

	"github.com/go-yaaf/yaaf-common-redis/redis"
)

func TestRedisAdapterKey(t *testing.T) {
	skipCI(t)

	ctx := context.Background()
	uri := fmt.Sprintf("redis://localhost:%s", "6379")
	sut, err := facilities.NewRedisDataCache(uri)
	if err != nil {
		panic(any(err))
	}
	defer sut.Close()

	if err = sut.Ping(ctx, 5, 5); err != nil {
		fmt.Println("error pinging database")
		panic(any(err))
	}

	// Initialize database
	for _, hero := range list_of_heroes {
		if er := sut.Set(ctx, fmt.Sprintf("%s:%s", hero.TABLE(), hero.ID()), hero); er != nil {
			t.Errorf("error: %s", er.Error())
		}
	}

	// wait here
	fmt.Println("done")
}
