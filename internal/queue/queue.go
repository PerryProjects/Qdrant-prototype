// Package queue is the RabbitMQ layer: a durable work queue with a delayed-retry queue
// (per-message TTL + dead-lettering back into the work queue) and a dead-letter queue for jobs
// that gave up.
//
// The retry delay is a per-message expiration set by the worker, not a queue argument, so changing
// RETRY_DELAY never conflicts with already-declared queues.
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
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

// Handler processes a job; attempt starts at 1.
type Handler func(ctx context.Context, job Job, attempt int) Outcome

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

	mu   sync.Mutex
	conn *amqp.Connection
	ch   *amqp.Channel
}

func NewPublisher(url string) (*Publisher, error) {
	p := &Publisher{url: url}
	if err := p.connect(); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *Publisher) connect() error {
	conn, err := amqp.Dial(p.url)
	if err != nil {
		return fmt.Errorf("queue: dial: %w", err)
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
		return fmt.Errorf("queue: setup: %w", err)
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
		return fmt.Errorf("queue: publish: %w", err)
	}
	ok, err := conf.WaitContext(ctx)
	if err != nil {
		return fmt.Errorf("queue: waiting for confirm: %w", err)
	}
	if !ok {
		return errors.New("queue: broker nacked the message")
	}
	return nil
}

// Consume processes jobs until ctx is cancelled or the connection is lost (then it returns an error;
// the caller is expected to exit and be restarted by its supervisor).
func Consume(ctx context.Context, url string, concurrency int, retryDelay time.Duration, handle Handler) error {
	conn, err := amqp.Dial(url)
	if err != nil {
		return fmt.Errorf("queue: dial: %w", err)
	}
	defer conn.Close()
	ch, err := conn.Channel()
	if err != nil {
		return err
	}
	if err := declare(ch); err != nil {
		return fmt.Errorf("queue: declare: %w", err)
	}
	if err := ch.Qos(concurrency, 0, false); err != nil {
		return err
	}
	// Retry/dead publishing uses its own confirmed publisher so a handler never blocks the consumer channel.
	pub, err := NewPublisher(url)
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
	defer wg.Wait()
	sem := make(chan struct{}, concurrency)
	for {
		select {
		case <-ctx.Done():
			_ = ch.Cancel("", false) // stop new deliveries; in-flight handlers finish via wg
			return nil
		case e := <-closed:
			return fmt.Errorf("queue: connection closed: %v", e)
		case d, ok := <-deliveries:
			if !ok {
				return errors.New("queue: delivery channel closed")
			}
			sem <- struct{}{}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				process(ctx, pub, d, handle, retryDelay)
			}()
		}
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

func process(ctx context.Context, pub *Publisher, d amqp.Delivery, handle Handler, retryDelay time.Duration) {
	var job Job
	if err := json.Unmarshal(d.Body, &job); err != nil || job.ImageID == "" {
		slog.Error("dropping malformed job", "body", string(d.Body), "err", err)
		_ = pub.publish(context.WithoutCancel(ctx), DeadQueue, d.Body, 0, 0)
		_ = d.Ack(false)
		return
	}
	attempt := attemptOf(d)
	outcome := handle(ctx, job, attempt)

	// Use a context that survives shutdown so a finished job is never half-acknowledged.
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	switch outcome {
	case Done:
		_ = d.Ack(false)
	case Retry:
		if err := pub.publish(pctx, RetryQueue, d.Body, attempt, retryDelay); err != nil {
			slog.Error("could not schedule retry, requeueing", "image_id", job.ImageID, "err", err)
			_ = d.Nack(false, true)
			return
		}
		_ = d.Ack(false)
	default:
		if err := pub.publish(pctx, DeadQueue, d.Body, attempt, 0); err != nil {
			slog.Error("could not move job to dead-letter queue, requeueing", "image_id", job.ImageID, "err", err)
			_ = d.Nack(false, true)
			return
		}
		_ = d.Ack(false)
	}
}
