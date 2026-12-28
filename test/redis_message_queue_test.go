//
// Integration tests of Redis data cache implementations
//

package test

import (
	"context"
	"fmt"
	"github.com/go-yaaf/yaaf-common-redis/redis"
	"github.com/go-yaaf/yaaf-common/entity"
	"github.com/go-yaaf/yaaf-common/messaging"
	"github.com/go-yaaf/yaaf-common/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
	"testing"
	"time"
)

// RedisQueueTestSuite creates a Redis container with data for a suite of message queue tests and release it when done
type RedisQueueTestSuite struct {
	suite.Suite
	containerID string
	mq          messaging.IMessageBus
}

func TestRedisQueueSuite(t *testing.T) {
	skipCI(t)
	suite.Run(t, new(RedisQueueTestSuite))
}

// SetupSuite will run once when the test suite begins
func (s *RedisQueueTestSuite) SetupSuite() {

	// Create command to run Redis container
	err := utils.DockerUtils().CreateContainer("redis:7").
		Name(containerName).
		Port(dbPort, dbPort).
		Label("env", "test").
		Run()

	assert.Nil(s.T(), err)

	// Give it 5 seconds to warm up
	time.Sleep(5 * time.Second)

	// Create and initialize
	s.mq = s.createSUT()
}

// TearDownSuite will be run once at the end of the testing suite, after all tests have been run
func (s *RedisQueueTestSuite) TearDownSuite() {
	if s.mq != nil {
		_ = s.mq.Close()
	}
	err := utils.DockerUtils().StopContainer(containerName)
	assert.Nil(s.T(), err)
}

// createSUT creates the system-under-test which is postgresql implementation of IDatabase
func (s *RedisQueueTestSuite) createSUT() messaging.IMessageBus {

	uri := fmt.Sprintf("redis://localhost:%s", dbPort)
	sut, err := facilities.NewRedisMessageBus(uri)
	if err != nil {
		panic(any(err))
	}

	ctx := context.Background()
	if err := sut.Ping(ctx, 5, 5); err != nil {
		fmt.Println("error pinging database")
		panic(any(err))
	}

	// Push messages to 4 queues (queue_0, queue_1, queue_2, queue_3)
	for idx, hero := range list_of_heroes {
		queue := fmt.Sprintf("queue_%d", idx%4)
		_ = sut.Push(ctx, newHeroMessage(queue, hero.(*Hero)))
	}
	return sut
}

func (s *RedisQueueTestSuite) TestRedisMessageBus_Pop() {
	ctx := context.Background()

	for {
		if msg, err := s.mq.Pop(ctx, NewHeroMessage, 0, "queue_0"); err == nil {
			hero := msg.Payload().(*Hero)
			fmt.Println(msg.Topic(), hero.Id, hero.Name)
		} else {
			break
		}
	}
	fmt.Println("done")
}

func (s *RedisQueueTestSuite) TestRedisMessageBus_PopWithTimeout() {
	ctx := context.Background()

	// Push message to queue_y after 10 seconds
	go func() {
		time.Sleep(time.Second * 5)
		_ = s.mq.Push(ctx, newHeroMessage("queue_x", &Hero{
			BaseEntity: entity.BaseEntity{},
			Key:        100,
			Name:       "Delayed hero",
		}))
	}()

	if msg, err := s.mq.Pop(ctx, NewHeroMessage, time.Second*12, "queue_x", "queue_y", "queue_z"); err != nil {
		fmt.Println(err.Error())
	} else {
		hero := msg.Payload().(*Hero)
		fmt.Println(msg.Topic(), hero.Id, hero.Name)
	}

	fmt.Println("done")
}
