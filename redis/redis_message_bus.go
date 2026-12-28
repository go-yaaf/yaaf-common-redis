// Redis based implementation of IMessageBus, IMessageProducer, and IMessageConsumer interfaces.

package facilities

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	. "github.com/go-yaaf/yaaf-common/entity"
	"github.com/go-yaaf/yaaf-common/logger"
	. "github.com/go-yaaf/yaaf-common/messaging"
)

// maxConcurrentHandlers bounds the number of message-callback goroutines a single
// subscription may run concurrently. Without a bound, a high-volume or malicious
// publisher could spawn unbounded goroutines and exhaust memory (resource-exhaustion DoS).
const maxConcurrentHandlers = 256

type encodedMessage struct {
	topic string
	data  []byte
}

func encodeMessages(messages []IMessage) ([]encodedMessage, error) {
	encoded := make([]encodedMessage, 0, len(messages))
	for _, message := range messages {
		if message == nil {
			continue
		}
		bytes, err := messageToRaw(message)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal message: %w", err)
		}
		encoded = append(encoded, encodedMessage{topic: message.Topic(), data: bytes})
	}
	return encoded, nil
}

// region Message Bus actions ------------------------------------------------------------------------------------------

// Publish publishes messages to a channel (topic).
func (r *RedisAdapter) Publish(ctx context.Context, messages ...IMessage) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	encoded, err := encodeMessages(messages)
	if err != nil {
		return err
	}
	for _, msg := range encoded {
		if err := r.rc.Publish(ctx, msg.topic, msg.data).Err(); err != nil {
			return err
		}
	}
	return nil
}

// Subscribe subscribes to topics and invokes the callback function for each received message.
// It supports pattern-based subscriptions (e.g., "my-topic-*").
// Cancelling ctx stops the subscription.
// It returns a subscription ID or an error.
func (r *RedisAdapter) Subscribe(ctx context.Context, subscriberName string, factory MessageFactory, callback SubscriptionCallback, topics ...string) (string, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if factory == nil {
		return "", fmt.Errorf("message factory cannot be nil")
	}
	if callback == nil {
		return "", fmt.Errorf("subscription callback cannot be nil")
	}
	if len(topics) == 0 {
		return "", fmt.Errorf("at least one topic is required")
	}

	topicArray := make([]string, 0, len(topics))

	// Check if topics include * - in this case it should be patterned subscribe.
	isPattern := false
	for _, t := range topics {
		if strings.Contains(t, "*") {
			isPattern = true
		}
		topicArray = append(topicArray, t)
	}

	var ps *redis.PubSub
	if isPattern {
		ps = r.rc.PSubscribe(ctx, topics...)
	} else {
		ps = r.rc.Subscribe(ctx, topics...)
	}

	if _, err := ps.Receive(ctx); err != nil {
		_ = ps.Close()
		return "", fmt.Errorf("failed to confirm subscription: %w", err)
	}

	subscriptionId := NanoID()

	r.mu.Lock()
	r.subs[subscriptionId] = subscriber{ps: ps, topics: topicArray, isPattern: isPattern}
	r.mu.Unlock()

	go r.subscriber(ctx, subscriptionId, ps, callback, factory)
	return subscriptionId, nil
}

// subscriber runs a loop to read messages from a PubSub channel until ctx is cancelled
// or the channel closes. Callbacks are dispatched on bounded goroutines (see
// maxConcurrentHandlers) so a burst of incoming messages cannot exhaust memory.
func (r *RedisAdapter) subscriber(ctx context.Context, subscriptionId string, ps *redis.PubSub, callback SubscriptionCallback, factory MessageFactory) {
	defer r.Unsubscribe(context.Background(), subscriptionId)

	// Semaphore capping the number of in-flight callback goroutines.
	sem := make(chan struct{}, maxConcurrentHandlers)
	ch := ps.Channel()

	for {
		select {
		case <-ctx.Done():
			return
		case m, ok := <-ch:
			if !ok || m == nil {
				return
			}
			message := factory()
			if err := Unmarshal([]byte(m.Payload), &message); err != nil {
				logger.Warn("Subscribe: failed to unmarshal message on topic %s: %s", m.Channel, err.Error())
				continue
			}
			select {
			case sem <- struct{}{}: // blocks (applying back-pressure) once the bound is reached
				go func(msg IMessage) {
					defer func() { <-sem }()
					callback(msg)
				}(message)
			case <-ctx.Done():
				return
			}
		}
	}
}

// Unsubscribe removes a subscription by its ID.
// It returns true if the subscription was found and removed, and false otherwise.
func (r *RedisAdapter) Unsubscribe(ctx context.Context, subscriptionId string) bool {
	ctx = normalizeContext(ctx)
	if ctx.Err() != nil {
		return false
	}

	r.mu.Lock()
	v, ok := r.subs[subscriptionId]
	if !ok {
		r.mu.Unlock()
		return false
	}
	delete(r.subs, subscriptionId)
	r.mu.Unlock()

	if v.ps == nil {
		return true
	}

	if v.isPattern {
		if err := v.ps.PUnsubscribe(ctx, v.topics...); err != nil {
			logger.Warn("Unsubscribe error punsubscribe: %s", err.Error())
		}
	} else {
		if err := v.ps.Unsubscribe(ctx, v.topics...); err != nil {
			logger.Warn("Unsubscribe error unsubscribe: %s", err.Error())
		}
	}
	if err := v.ps.Close(); err != nil {
		logger.Warn("Unsubscribe error closing PubSub: %s", err.Error())
	}
	return true
}

// Push appends one or multiple messages to a queue (using LPush).
func (r *RedisAdapter) Push(ctx context.Context, messages ...IMessage) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	encoded, err := encodeMessages(messages)
	if err != nil {
		return err
	}
	for _, msg := range encoded {
		if err := r.rc.LPush(ctx, msg.topic, msg.data).Err(); err != nil {
			return err
		}
	}
	return nil
}

// Pop removes and gets the last message from a queue (using RPop).
// If a timeout is provided, it will block until a message is available, ctx is cancelled, or the timeout is reached (using BRPop).
func (r *RedisAdapter) Pop(ctx context.Context, factory MessageFactory, timeout time.Duration, queue ...string) (IMessage, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if factory == nil {
		return nil, fmt.Errorf("message factory cannot be nil")
	}

	if len(queue) == 0 {
		message := factory()
		queue = append(queue, message.Topic())
	}
	if len(queue) == 0 || queue[0] == "" {
		return nil, fmt.Errorf("queue name cannot be empty")
	}

	if timeout == 0 {
		bytes, err := r.rc.RPop(ctx, queue[0]).Bytes()
		if err != nil {
			return nil, err
		}
		return rawToMessage(factory, bytes)
	}

	result, err := r.rc.BRPop(ctx, timeout, queue...).Result()
	if err != nil {
		return nil, err
	}
	if len(result) < 2 {
		return nil, fmt.Errorf("unexpected redis pop reply length: %d", len(result))
	}
	return rawToMessage(factory, []byte(result[1]))
}

// CreateProducer creates a message producer for a specific topic.
func (r *RedisAdapter) CreateProducer(ctx context.Context, topic string) (IMessageProducer, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &producer{
		rc:    r.rc,
		topic: topic,
	}, nil
}

// CreateConsumer creates a message consumer for a specific topic or a pattern.
func (r *RedisAdapter) CreateConsumer(ctx context.Context, subscription string, mf MessageFactory, topics ...string) (IMessageConsumer, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if mf == nil {
		return nil, fmt.Errorf("message factory cannot be nil")
	}
	if len(topics) == 0 {
		return nil, fmt.Errorf("at least one topic is required")
	}

	topicArray := make([]string, 0, len(topics))

	// Check if topics include * - in this case it should be patterned subscribe.
	isPattern := false
	for _, t := range topics {
		if strings.Contains(t, "*") {
			isPattern = true
		}
		topicArray = append(topicArray, t)
	}

	var ps *redis.PubSub
	if isPattern {
		ps = r.rc.PSubscribe(ctx, topics...)
	} else {
		ps = r.rc.Subscribe(ctx, topics...)
	}

	if _, err := ps.Receive(ctx); err != nil {
		_ = ps.Close()
		return nil, fmt.Errorf("failed to confirm subscription: %w", err)
	}

	return &consumer{
		ps:        ps,
		ch:        ps.Channel(),
		factory:   mf,
		isPattern: isPattern,
		topics:    topicArray,
	}, nil
}

// endregion

// region Producer actions ---------------------------------------------------------------------------------------------

// producer is a redis based implementation of the IMessageProducer interface.
type producer struct {
	rc    *redis.Client
	topic string
}

// Close is a no-op for the redis producer.
func (p *producer) Close() error {
	return nil
}

// Publish publishes messages to the producer's topic.
func (p *producer) Publish(ctx context.Context, messages ...IMessage) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	encoded, err := encodeMessages(messages)
	if err != nil {
		return err
	}
	for _, msg := range encoded {
		topic := msg.topic
		if topic == "" {
			topic = p.topic
		}
		if err := p.rc.Publish(ctx, topic, msg.data).Err(); err != nil {
			return err
		}
	}
	return nil
}

// endregion

// region Consumer methods  --------------------------------------------------------------------------------------------

// consumer is a redis based implementation of the IMessageConsumer interface.
type consumer struct {
	ps        *redis.PubSub
	ch        <-chan *redis.Message
	factory   MessageFactory
	isPattern bool
	topics    []string
	closeOnce sync.Once
	closeErr  error
}

// Close unsubscribes the consumer from its topics and closes the underlying PubSub.
// It is safe to call concurrently or multiple times.
func (p *consumer) Close() error {
	p.closeOnce.Do(func() {
		if p.ps == nil {
			return
		}
		var unsubErr error
		if p.isPattern {
			unsubErr = p.ps.PUnsubscribe(context.Background(), p.topics...)
		} else {
			unsubErr = p.ps.Unsubscribe(context.Background(), p.topics...)
		}
		closeErr := p.ps.Close()
		if unsubErr != nil {
			p.closeErr = unsubErr
		} else {
			p.closeErr = closeErr
		}
	})
	return p.closeErr
}

// Read reads a message from the topic, blocking until a new message arrives, ctx is cancelled,
// or until the timeout expires. Use 0 for an unlimited timeout.
// The standard way to use Read is within an infinite loop:
//
//	for {
//		if msg, err := consumer.Read(ctx, time.Second * 5); err != nil {
//			// Handle error
//		} else {
//			// Process message in a dedicated go routine
//			go processThisMessage(msg)
//		}
//	}
func (p *consumer) Read(ctx context.Context, timeout time.Duration) (IMessage, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	ch := p.ch
	if ch == nil {
		if p.ps == nil {
			return nil, fmt.Errorf("consumer closed")
		}
		ch = p.ps.Channel()
	}

	var timeoutCh <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		timeoutCh = timer.C
	}

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case m, ok := <-ch:
		if !ok || m == nil {
			return nil, fmt.Errorf("consumer closed")
		}
		return rawToMessage(p.factory, []byte(m.Payload))
	case <-timeoutCh:
		return nil, fmt.Errorf("read timeout")
	}
}

// endregion
