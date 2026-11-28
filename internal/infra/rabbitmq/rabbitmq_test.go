//nolint:paralleltest // integration tests share the broker's queues and cannot run in parallel
package rabbitmq_test

import (
	"context"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/rabbitmq"
	"github.com/perryprojects/qdrant-prototype/internal/logging"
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
	for _, q := range []string{rabbitmq.WorkQueue, rabbitmq.RetryQueue, rabbitmq.DeadQueue} {
		if _, err = ch.QueueDelete(q, false, false, false); err != nil {
			t.Fatal(err)
		}
		ch, _ = conn.Channel() // a failed delete closes the channel
	}
	t.Cleanup(func() { conn.Close() })
	return url, ch
}

// run starts a consumer and returns a stop function.
func run(t *testing.T, url string, h rabbitmq.BatchHandler) func() {
	return runOpt(
		t,
		url,
		[]rabbitmq.ConsumeOption{
			rabbitmq.WithBatchSize(1),
			rabbitmq.WithBatchWait(time.Millisecond),
			rabbitmq.WithConcurrency(2),
			rabbitmq.WithRetryDelay(retryDelay),
		},
		h,
	)
}

func runOpt(t *testing.T, url string, opt []rabbitmq.ConsumeOption, h rabbitmq.BatchHandler) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- rabbitmq.Consume(ctx, url, rabbitmq.Deps{Log: logging.Nop()}, h, opt...) }()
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
	pub, err := rabbitmq.NewPublisher(url, rabbitmq.Deps{Log: logging.Nop()})
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()

	var attempts []int
	var forced atomic.Bool
	var calls atomic.Int32
	stop := run(t, url, func(_ context.Context, items []domain.QueuedJob) []domain.JobOutcome {
		attempts = append(attempts, items[0].Attempt)
		forced.Store(items[0].Job.Force)
		if calls.Add(1) < 3 {
			return []domain.JobOutcome{domain.JobRetry}
		}
		return []domain.JobOutcome{domain.JobDone}
	})
	defer stop()

	if err = pub.Enqueue(context.Background(), domain.IndexJob{ImageID: "img-1", Force: true}); err != nil {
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
	pub, err := rabbitmq.NewPublisher(url, rabbitmq.Deps{Log: logging.Nop()})
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	var calls atomic.Int32
	stop := run(t, url, func(_ context.Context, _ []domain.QueuedJob) []domain.JobOutcome {
		calls.Add(1)
		return []domain.JobOutcome{domain.JobDead}
	})
	defer stop()
	if err = pub.Enqueue(context.Background(), domain.IndexJob{ImageID: "img-dead"}); err != nil {
		t.Fatal(err)
	}
	// A malformed message must not poison the queue either.
	if err = ch.PublishWithContext(context.Background(), "", rabbitmq.WorkQueue, false, false,
		amqp.Publishing{DeliveryMode: amqp.Persistent, Body: []byte("not json")}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "two dead letters", func() bool {
		q, qerr := queueState(ch, rabbitmq.DeadQueue)
		return qerr == nil && q.Messages == 2
	})
	if calls.Load() != 1 {
		t.Fatalf("handler called %d times, want 1 (malformed message must bypass it)", calls.Load())
	}
	if q, _ := queueState(ch, rabbitmq.WorkQueue); q.Messages != 0 {
		t.Fatalf("work queue still has %d messages", q.Messages)
	}
}

func TestEnqueueBeforeConsumerAndRestart(t *testing.T) {
	url, _ := setup(t)
	pub, err := rabbitmq.NewPublisher(url, rabbitmq.Deps{Log: logging.Nop()})
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	for range 5 {
		if err = pub.Enqueue(context.Background(), domain.IndexJob{ImageID: "pre"}); err != nil {
			t.Fatal(err)
		}
	}
	var n atomic.Int32
	stop := run(t, url, func(_ context.Context, items []domain.QueuedJob) []domain.JobOutcome {
		n.Add(int32(len(items)))
		return make([]domain.JobOutcome, len(items)) // all Done
	})
	waitFor(t, "5 messages", func() bool { return n.Load() == 5 })
	stop()
}

func TestBatchesAreFormedAndOutcomesAppliedPerItem(t *testing.T) {
	url, ch := setup(t)
	pub, err := rabbitmq.NewPublisher(url, rabbitmq.Deps{Log: logging.Nop()})
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	// Queue 10 jobs BEFORE the consumer starts, so batches fill up without waiting.
	for i := range 10 {
		if err = pub.Enqueue(context.Background(), domain.IndexJob{ImageID: fmt.Sprintf("img-%d", i)}); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	var sizes []int
	seenDone := map[string]bool{}
	stop := runOpt(
		t,
		url,
		[]rabbitmq.ConsumeOption{
			rabbitmq.WithBatchSize(4),
			rabbitmq.WithBatchWait(time.Second),
			rabbitmq.WithConcurrency(1),
			rabbitmq.WithRetryDelay(retryDelay),
		},
		func(_ context.Context, items []domain.QueuedJob) []domain.JobOutcome {
			mu.Lock()
			defer mu.Unlock()
			sizes = append(sizes, len(items))
			out := make([]domain.JobOutcome, len(items))
			for i, it := range items {
				switch {
				case it.Job.ImageID == "img-3":
					out[i] = domain.JobDead // one item of a batch goes dead ...
				case it.Job.ImageID == "img-5" && it.Attempt == 1:
					out[i] = domain.JobRetry // ... another is retried once ...
				default:
					out[i] = domain.JobDone // ... the rest succeed
					seenDone[it.Job.ImageID] = true
				}
			}
			return out
		},
	)
	defer stop()

	waitFor(t, "all jobs finished", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(seenDone) == 9
	})
	stop()
	mu.Lock()
	defer mu.Unlock()
	if sizes[0] != 4 || sizes[1] != 4 {
		t.Fatalf("batch sizes %v: the first batches must be full (4)", sizes)
	}
	if q, verr := queueState(ch, rabbitmq.DeadQueue); verr != nil || q.Messages != 1 {
		t.Fatalf("dead queue: %+v %v, want exactly the img-3 job", q, verr)
	}
	if q, _ := queueState(ch, rabbitmq.WorkQueue); q.Messages != 0 {
		t.Fatalf("work queue still has %d messages", q.Messages)
	}
}

func TestPartialBatchIsDispatchedAfterBatchWait(t *testing.T) {
	url, _ := setup(t)
	pub, err := rabbitmq.NewPublisher(url, rabbitmq.Deps{Log: logging.Nop()})
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	got := make(chan int, 4)
	stop := runOpt(
		t,
		url,
		[]rabbitmq.ConsumeOption{
			rabbitmq.WithBatchSize(8),
			rabbitmq.WithBatchWait(150 * time.Millisecond),
			rabbitmq.WithConcurrency(1),
			rabbitmq.WithRetryDelay(retryDelay),
		},
		func(_ context.Context, items []domain.QueuedJob) []domain.JobOutcome {
			got <- len(items)
			return make([]domain.JobOutcome, len(items))
		},
	)
	defer stop()
	start := time.Now()
	for range 2 {
		if err = pub.Enqueue(context.Background(), domain.IndexJob{ImageID: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case n := <-got:
		if n != 2 || time.Since(start) < 100*time.Millisecond {
			t.Fatalf("batch of %d after %v: a partial batch must wait for BatchWait", n, time.Since(start))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("partial batch was never dispatched")
	}
}

// queueState reports the number of ready messages with a passive declare (QueueInspect is deprecated).
func queueState(ch *amqp.Channel, name string) (amqp.Queue, error) {
	return ch.QueueDeclarePassive(name, true, false, false, false, nil)
}

func TestInFlightBatchIsNotCancelledByShutdown(t *testing.T) {
	url, ch := setup(t)
	pub, err := rabbitmq.NewPublisher(url, rabbitmq.Deps{Log: logging.Nop()})
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()

	started, release := make(chan struct{}), make(chan struct{})
	seen := make(chan error, 1)
	stop := run(t, url, func(ctx context.Context, items []domain.QueuedJob) []domain.JobOutcome {
		close(started)
		<-release
		seen <- ctx.Err() // the consumer was told to stop meanwhile
		return make([]domain.JobOutcome, len(items))
	})
	defer stop()
	if err = pub.Enqueue(context.Background(), domain.IndexJob{ImageID: "in-flight"}); err != nil {
		t.Fatal(err)
	}
	<-started
	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }() // SIGTERM while the batch is being processed
	time.Sleep(200 * time.Millisecond)
	close(release)

	if got := <-seen; got != nil {
		t.Fatalf("the running batch must finish undisturbed, but its context ended with %v", got)
	}
	<-stopped
	for _, q := range []string{rabbitmq.WorkQueue, rabbitmq.RetryQueue, rabbitmq.DeadQueue} {
		if st, qerr := queueState(ch, q); qerr != nil || st.Messages != 0 {
			t.Fatalf("queue %s should be empty (the job was acknowledged), got %+v, %v", q, st, qerr)
		}
	}
}

func TestDeferDoesNotCountAnAttempt(t *testing.T) {
	url, _ := setup(t)
	pub, err := rabbitmq.NewPublisher(url, rabbitmq.Deps{Log: logging.Nop()})
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	var mu sync.Mutex
	var attempts []int
	stop := run(t, url, func(_ context.Context, items []domain.QueuedJob) []domain.JobOutcome {
		mu.Lock()
		defer mu.Unlock()
		attempts = append(attempts, items[0].Attempt)
		if len(attempts) < 3 {
			return []domain.JobOutcome{domain.JobDefer}
		}
		return []domain.JobOutcome{domain.JobDone}
	})
	defer stop()
	if err = pub.Enqueue(context.Background(), domain.IndexJob{ImageID: "waits-for-the-sidecar"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "three deliveries", func() bool { mu.Lock(); defer mu.Unlock(); return len(attempts) >= 3 })
	mu.Lock()
	defer mu.Unlock()
	if attempts[0] != 1 || attempts[1] != 1 || attempts[2] != 1 {
		t.Fatalf("attempt numbers %v, want 1 every time (deferring must not count)", attempts)
	}
}
