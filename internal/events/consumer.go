// Package events consumes what other services report about staff (hr.events on LavinMQ/RabbitMQ).
package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"indyzai/payroll/internal/workspace"
)

// The broker topology. The publisher (pos.api-svc, internal/platform/hrevents) declares it too.
const (
	Exchange = "hr.events"
	Queue    = "payroll-events"
	// Failed keeps messages that cannot be accepted, for someone to look at.
	Failed = Queue + ".failed"

	retryDelay = 5 * time.Second
)

// Run consumes until ctx ends, reconnecting with backoff. Unacknowledged messages are redelivered.
func Run(ctx context.Context, store workspace.Queue, url string) error {
	if _, err := amqp.ParseURI(url); err != nil {
		return errors.New("invalid AMQP_URL")
	}
	delay := time.Second
	for {
		started := time.Now()
		err := session(ctx, store, url)
		if ctx.Err() != nil {
			return nil
		}
		if time.Since(started) > time.Minute {
			delay = time.Second
		}
		slog.Warn("AMQP session ended", "error", err, "reconnect_in", delay)
		if !wait(ctx, delay) {
			return nil
		}
		delay = min(delay*2, 30*time.Second)
	}
}

func session(ctx context.Context, store workspace.Queue, url string) error {
	conn, err := amqp.DialConfig(url, amqp.Config{Properties: amqp.Table{"connection_name": Queue}})
	if err != nil {
		return fmt.Errorf("connect AMQP: %w", err)
	}
	defer conn.Close()
	ch, err := conn.Channel()
	if err != nil {
		return err
	}
	if err := ch.ExchangeDeclare(Exchange, amqp.ExchangeDirect, true, false, false, false, nil); err != nil {
		return err
	}
	for _, queue := range []string{Queue, Failed} {
		if _, err := ch.QueueDeclare(queue, true, false, false, false, nil); err != nil {
			return err
		}
	}
	if err := ch.QueueBind(Queue, Exchange, Exchange, false, nil); err != nil {
		return err
	}
	// Confirms, so a refused message is safely kept before it is acknowledged.
	if err := ch.Confirm(false); err != nil {
		return err
	}
	// One at a time keeps events in order.
	if err := ch.Qos(1, 0, false); err != nil {
		return err
	}
	deliveries, err := ch.ConsumeWithContext(ctx, Queue, Queue, false, false, false, false, nil)
	if err != nil {
		return err
	}
	slog.Info("AMQP consumer started", "exchange", Exchange, "queue", Queue)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case d, ok := <-deliveries:
			if !ok {
				return errors.New("AMQP delivery channel closed")
			}
			if err := process(ctx, store, ch, d); err != nil {
				return err
			}
		}
	}
}

func process(ctx context.Context, store workspace.Queue, ch *amqp.Channel, d amqp.Delivery) error {
	for {
		var ev workspace.Event
		err := json.Unmarshal(d.Body, &ev)
		if err != nil {
			err = workspace.Refused("not a JSON event")
		} else {
			err = workspace.Deliver(ctx, store, ev)
		}
		var refused workspace.Refused
		if errors.As(err, &refused) {
			confirm, publishErr := ch.PublishWithDeferredConfirmWithContext(ctx, "", Failed, false, false, amqp.Publishing{
				ContentType: d.ContentType, DeliveryMode: amqp.Persistent, MessageId: d.MessageId,
				Headers: amqp.Table{"reason": refused.Error()}, Body: d.Body,
			})
			if publishErr != nil {
				return publishErr
			}
			if acked, waitErr := confirm.WaitContext(ctx); waitErr != nil || !acked {
				return errors.New("broker did not keep the refused message")
			}
			slog.Error("event refused", "message", d.MessageId, "reason", refused.Error())
		} else if err != nil {
			slog.Error("event not stored", "message", d.MessageId, "error", err)
			if !wait(ctx, retryDelay) {
				return ctx.Err()
			}
			continue
		}
		// The message is not logged: it holds names and pay.
		return d.Ack(false)
	}
}

func wait(ctx context.Context, delay time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(delay):
		return true
	}
}
