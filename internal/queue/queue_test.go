package queue_test

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/perryprojects/qdrant-prototype/internal/queue"
)

// Integration tests: need TEST_AMQP_URL pointing at a *development* RabbitMQ (e.g.
// amqp://guest:guest@127.0.0.1:5672/). They delete and recreate the service's real queues.
const retryDelay = 300 * time.Millisecond

func setup(t *testing.T) (string, *amqp.Channel) {
	t.Helper()
	url := os.Getenv("TEST_AMQP_URL")
	if url == "" {
		t.Skip("TEST_AMQP_URL not set")
	}
	conn, err := amqp.Dial(url)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := conn.Channel()
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{queue.WorkQueue, queue.RetryQueue, queue.DeadQueue} {
		if _, err := ch.QueueDelete(q, false, false, false); err != nil {
			t.Fatal(err)
		}
		ch, _ = conn.Channel() // a failed delete closes the channel
	}
	t.Cleanup(func() { conn.Close() })
	return url, ch
}

// run starts a consumer and returns a stop function.
func run(t *testing.T, url string, h queue.Handler) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- queue.Consume(ctx, url, 2, retryDelay, h) }()
	var once sync.Once
	return func() { // idempotent: tests call it explicitly and via defer
		once.Do(func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("consume: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Error("consumer did not stop")
			}
		})
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestDoneRetryAndAttemptCounting(t *testing.T) {
	url, _ := setup(t)
	pub, err := queue.NewPublisher(url)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()

	var attempts []int
	var forced atomic.Bool
	var calls atomic.Int32
	stop := run(t, url, func(_ context.Context, j queue.Job, attempt int) queue.Outcome {
		attempts = append(attempts, attempt)
		forced.Store(j.Force)
		if calls.Add(1) < 3 {
			return queue.Retry
		}
		return queue.Done
	})
	defer stop()

	if err := pub.Enqueue(context.Background(), queue.Job{ImageID: "img-1", Force: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "3 deliveries", func() bool { return calls.Load() == 3 })
	stop()
	if len(attempts) != 3 || attempts[0] != 1 || attempts[1] != 2 || attempts[2] != 3 || !forced.Load() {
		t.Fatalf("attempts = %v forced=%v, want [1 2 3] forced", attempts, forced.Load())
	}
}

func TestDeadLetter(t *testing.T) {
	url, ch := setup(t)
	pub, err := queue.NewPublisher(url)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	var calls atomic.Int32
	stop := run(t, url, func(_ context.Context, j queue.Job, _ int) queue.Outcome {
		calls.Add(1)
		return queue.Dead
	})
	defer stop()
	if err := pub.Enqueue(context.Background(), queue.Job{ImageID: "img-dead"}); err != nil {
		t.Fatal(err)
	}
	// A malformed message must not poison the queue either.
	if err := ch.PublishWithContext(context.Background(), "", queue.WorkQueue, false, false,
		amqp.Publishing{DeliveryMode: amqp.Persistent, Body: []byte("not json")}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "two dead letters", func() bool {
		q, err := ch.QueueInspect(queue.DeadQueue)
		return err == nil && q.Messages == 2
	})
	if calls.Load() != 1 {
		t.Fatalf("handler called %d times, want 1 (malformed message must bypass it)", calls.Load())
	}
	if q, _ := ch.QueueInspect(queue.WorkQueue); q.Messages != 0 {
		t.Fatalf("work queue still has %d messages", q.Messages)
	}
}

func TestEnqueueBeforeConsumerAndRestart(t *testing.T) {
	url, _ := setup(t)
	pub, err := queue.NewPublisher(url)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	for i := 0; i < 5; i++ {
		if err := pub.Enqueue(context.Background(), queue.Job{ImageID: "pre"}); err != nil {
			t.Fatal(err)
		}
	}
	var n atomic.Int32
	stop := run(t, url, func(context.Context, queue.Job, int) queue.Outcome { n.Add(1); return queue.Done })
	waitFor(t, "5 messages", func() bool { return n.Load() == 5 })
	stop()
}
