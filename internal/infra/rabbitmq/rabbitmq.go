// Package queue is the RabbitMQ layer: a durable work queue with a delayed-retry queue
// (per-message TTL + dead-lettering back into the work queue) and a dead-letter queue for jobs
// that gave up.
//
// The retry delay is a per-message expiration set by the worker, not a queue argument, so changing
// RETRY_DELAY never conflicts with already-declared queues.
package rabbitmq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	amqp "github.com/rabbitmq/amqp091-go"
	"go.uber.org/zap"
)

const (
	WorkQueue  = "image.index"
	RetryQueue = "image.index.retry"
	DeadQueue  = "image.index.dead"

	attemptHeader = "x-attempt"
)

// Job asks the worker to (re-)index one image.
type Job struct {
	ImageID string `json:"image_id"`
	// Force re-embeds even if the image is already indexed with the current model.
	Force bool `json:"force,omitempty"`
}

// Outcome tells the consumer what to do with a processed message.
type Outcome int

const (
	Done  Outcome = iota // ack
	Retry                // republish to the delayed retry queue
	Dead                 // move to the dead-letter queue
)

// Item is one job of a batch; Attempt starts at 1.
type Item struct {
	Job     Job
	Attempt int
}

// BatchHandler processes several jobs together and returns one Outcome per item, in order.
type BatchHandler func(ctx context.Context, items []Item) []Outcome

// Deps are the collaborators of the RabbitMQ layer.
type Deps struct {
	Log *zap.SugaredLogger
}

func (d Deps) logger() *zap.SugaredLogger {
	if d.Log == nil {
		return zap.NewNop().Sugar()
	}
	return d.Log
}

type consumeConfig struct {
	batchSize   int
	batchWait   time.Duration
	concurrency int
	retryDelay  time.Duration
}

// ConsumeOption configures Consume.
type ConsumeOption func(*consumeConfig)

// WithBatchSize sets the maximum number of jobs handed to the handler at once (default 8).
func WithBatchSize(n int) ConsumeOption { return func(c *consumeConfig) { c.batchSize = n } }

// WithBatchWait sets how long to wait for more jobs after the first one arrived (default 100ms).
// Under load, batches fill up immediately and never wait.
func WithBatchWait(d time.Duration) ConsumeOption { return func(c *consumeConfig) { c.batchWait = d } }

// WithConcurrency sets the number of batches processed in parallel (default 2).
func WithConcurrency(n int) ConsumeOption { return func(c *consumeConfig) { c.concurrency = n } }

// WithRetryDelay sets the delay before a job with outcome Retry is redelivered (default 30s).
func WithRetryDelay(d time.Duration) ConsumeOption {
	return func(c *consumeConfig) { c.retryDelay = d }
}

// declare creates the topology. Declarations are idempotent as long as arguments are identical,
// so API, worker and importer can all call it.
func declare(ch *amqp.Channel) error {
	if _, err := ch.QueueDeclare(WorkQueue, true, false, false, false, nil); err != nil {
		return err
	}
	if _, err := ch.QueueDeclare(RetryQueue, true, false, false, false, amqp.Table{
		"x-dead-letter-exchange":    "",
		"x-dead-letter-routing-key": WorkQueue,
	}); err != nil {
		return err
	}
	_, err := ch.QueueDeclare(DeadQueue, true, false, false, false, nil)
	return err
}

// Publisher publishes jobs with publisher confirms. Safe for concurrent use; reconnects lazily.
type Publisher struct {
	url string
	log *zap.SugaredLogger

	mu   sync.Mutex
	conn *amqp.Connection
	ch   *amqp.Channel
}

func NewPublisher(url string, deps Deps) (*Publisher, error) {
	p := &Publisher{url: url, log: deps.logger()}
	if err := p.connect(); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *Publisher) connect() error {
	conn, err := amqp.Dial(p.url)
	if err != nil {
		return fmt.Errorf("rabbitmq: dial: %w", err)
	}
	ch, err := conn.Channel()
	if err == nil {
		err = declare(ch)
	}
	if err == nil {
		err = ch.Confirm(false)
	}
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("rabbitmq: setup: %w", err)
	}
	p.conn, p.ch = conn, ch
	return nil
}

func (p *Publisher) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conn != nil {
		return p.conn.Close()
	}
	return nil
}

// Enqueue publishes a job to the work queue and waits for the broker's confirmation.
func (p *Publisher) Enqueue(ctx context.Context, job Job) error {
	body, err := json.Marshal(job)
	if err != nil {
		return err
	}
	return p.publish(ctx, WorkQueue, body, 0, 0)
}

func (p *Publisher) publish(ctx context.Context, queue string, body []byte, attempt int, expiry time.Duration) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	var lastErr error
	for try := 0; try < 2; try++ { // second try after reconnecting
		if p.conn == nil || p.conn.IsClosed() || p.ch == nil || p.ch.IsClosed() {
			if err := p.connect(); err != nil {
				return err
			}
		}
		lastErr = p.publishOnce(ctx, queue, body, attempt, expiry)
		if lastErr == nil {
			return nil
		}
		if ctx.Err() != nil {
			return lastErr
		}
		_ = p.conn.Close()
	}
	return lastErr
}

func (p *Publisher) publishOnce(ctx context.Context, queue string, body []byte, attempt int, expiry time.Duration) error {
	headers := amqp.Table{}
	if attempt > 0 {
		headers[attemptHeader] = int32(attempt)
	}
	msg := amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent,
		Headers:      headers,
		Body:         body,
	}
	if expiry > 0 {
		msg.Expiration = strconv.FormatInt(expiry.Milliseconds(), 10)
	}
	conf, err := p.ch.PublishWithDeferredConfirmWithContext(ctx, "", queue, true, false, msg)
	if err != nil {
		return fmt.Errorf("rabbitmq: publish: %w", err)
	}
	ok, err := conf.WaitContext(ctx)
	if err != nil {
		return fmt.Errorf("rabbitmq: waiting for confirm: %w", err)
	}
	if !ok {
		return errors.New("rabbitmq: broker nacked the message")
	}
	return nil
}

// Consume hands jobs to the handler in batches until ctx is cancelled or the connection is lost (then
// it returns an error; the caller is expected to exit and be restarted by its supervisor). Messages
// are acknowledged individually according to the outcome the handler reports for them. Unacknowledged
// messages (e.g. on shutdown or a crash) are redelivered by the broker.
func Consume(ctx context.Context, url string, deps Deps, handle BatchHandler, opts ...ConsumeOption) error {
	cfg := consumeConfig{batchSize: 8, batchWait: 100 * time.Millisecond, concurrency: 2, retryDelay: 30 * time.Second}
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.batchSize < 1 || cfg.concurrency < 1 {
		return errors.New("rabbitmq: batch size and concurrency must be >= 1")
	}
	log := deps.logger()
	conn, err := amqp.Dial(url)
	if err != nil {
		return fmt.Errorf("rabbitmq: dial: %w", err)
	}
	defer conn.Close()
	ch, err := conn.Channel()
	if err != nil {
		return err
	}
	if err := declare(ch); err != nil {
		return fmt.Errorf("rabbitmq: declare: %w", err)
	}
	if err := ch.Qos(cfg.batchSize*cfg.concurrency, 0, false); err != nil {
		return err
	}
	// Retry/dead publishing uses its own confirmed publisher so a handler never blocks the consumer channel.
	pub, err := NewPublisher(url, deps)
	if err != nil {
		return err
	}
	defer pub.Close()

	deliveries, err := ch.Consume(WorkQueue, "", false, false, false, false, nil)
	if err != nil {
		return err
	}
	closed := conn.NotifyClose(make(chan *amqp.Error, 1))

	var wg sync.WaitGroup
	defer wg.Wait() // in-flight batches finish before the connection is closed
	sem := make(chan struct{}, cfg.concurrency)
	for {
		var batch []amqp.Delivery
		select {
		case <-ctx.Done():
			return nil
		case e := <-closed:
			return fmt.Errorf("rabbitmq: connection closed: %v", e)
		case d, ok := <-deliveries:
			if !ok {
				return errors.New("rabbitmq: delivery channel closed")
			}
			batch = append(batch, d)
		}
		timer := time.NewTimer(cfg.batchWait)
	fill:
		for len(batch) < cfg.batchSize {
			select {
			case d, ok := <-deliveries:
				if !ok {
					break fill // handled by the next outer iteration
				}
				batch = append(batch, d)
			case <-timer.C:
				break fill
			case <-ctx.Done():
				timer.Stop()
				return nil // the collected, unacknowledged messages are redelivered by the broker
			}
		}
		timer.Stop()

		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return nil
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			processBatch(ctx, pub, log, batch, handle, cfg.retryDelay)
		}()
	}
}

func attemptOf(d amqp.Delivery) int {
	switch v := d.Headers[attemptHeader].(type) {
	case int32:
		return int(v) + 1
	case int64:
		return int(v) + 1
	}
	return 1
}

func processBatch(ctx context.Context, pub *Publisher, log *zap.SugaredLogger, deliveries []amqp.Delivery, handle BatchHandler, retryDelay time.Duration) {
	// Use a context that survives shutdown so a finished job is never half-acknowledged.
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()

	var items []Item
	var valid []amqp.Delivery
	for _, d := range deliveries {
		var job Job
		if err := json.Unmarshal(d.Body, &job); err != nil || job.ImageID == "" {
			log.Errorw("dropping malformed job", "body", string(d.Body), "err", err)
			_ = pub.publish(pctx, DeadQueue, d.Body, 0, 0)
			_ = d.Ack(false)
			continue
		}
		items = append(items, Item{Job: job, Attempt: attemptOf(d)})
		valid = append(valid, d)
	}
	if len(items) == 0 {
		return
	}

	outcomes := handle(ctx, items)
	if len(outcomes) != len(items) {
		log.Errorw("handler returned the wrong number of outcomes; retrying the batch", "items", len(items), "outcomes", len(outcomes))
		outcomes = make([]Outcome, len(items))
		for i := range outcomes {
			outcomes[i] = Retry
		}
	}
	for i, d := range valid {
		finish(pctx, pub, log, d, items[i], outcomes[i], retryDelay)
	}
}

func finish(ctx context.Context, pub *Publisher, log *zap.SugaredLogger, d amqp.Delivery, it Item, outcome Outcome, retryDelay time.Duration) {
	switch outcome {
	case Done:
		_ = d.Ack(false)
	case Retry:
		if err := pub.publish(ctx, RetryQueue, d.Body, it.Attempt, retryDelay); err != nil {
			log.Errorw("could not schedule retry, requeueing", "image_id", it.Job.ImageID, "err", err)
			_ = d.Nack(false, true)
			return
		}
		_ = d.Ack(false)
	default:
		if err := pub.publish(ctx, DeadQueue, d.Body, it.Attempt, 0); err != nil {
			log.Errorw("could not move job to dead-letter queue, requeueing", "image_id", it.Job.ImageID, "err", err)
			_ = d.Nack(false, true)
			return
		}
		_ = d.Ack(false)
	}
}

// EnqueueImage asks the worker to (re-)index one image.
func (p *Publisher) EnqueueImage(ctx context.Context, id uuid.UUID, force bool) error {
	return p.Enqueue(ctx, Job{ImageID: id.String(), Force: force})
}
