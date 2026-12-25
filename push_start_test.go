package main

import (
	"context"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/push"
)

func TestPushStartupGates(t *testing.T) {
	for _, tc := range []struct {
		mode   push.Mode
		sender mailer.Sender
		stop   bool
	}{
		{push.Off, mailer.SenderOn, false},
		{push.Validate, mailer.SenderPaused, false},
		{push.On, mailer.SenderPaused, false},
		{push.On, mailer.SenderOn, true},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		if tc.stop {
			cancel()
		}
		stopped := startPush(ctx, tc.mode, tc.sender, func(context.Context) {
			t.Error("disabled worker started")
		})
		cancel()
		select {
		case <-stopped.done:
		default:
			t.Fatal("disabled worker delayed shutdown")
		}
	}
}

// serve only calls Close when the signal has already arrived.
type unusedPushListener struct{ net.Listener }

func (unusedPushListener) Close() error { return nil }

func TestPushStopsAtSignalBeforeMailerDrain(t *testing.T) {
	for _, mode := range []push.Mode{push.Validate, push.On} {
		t.Run(string(mode), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				stop, signal := context.WithCancel(t.Context())
				defer signal()
				started, draining := make(chan struct{}), make(chan struct{})
				stopped := startPush(stop, mode, mailer.SenderOn, func(ctx context.Context) {
					close(started)
					<-ctx.Done()
					<-draining
				})
				<-started
				// Push and mail must be able to stop in parallel. Neither
				// waits for the other's deadline or for StopWorkers.
				before := time.Now()
				signal()
				err := serve(stop, fiber.New(), unusedPushListener{}, shutdownPlan{
					HTTPDrain: httpDrainTimeout, Total: shutdownTimeout, SendCutGrace: sendCutGrace,
					StopMailer: func(ctx context.Context) error {
						close(draining)
						deadline, ok := ctx.Deadline()
						if !ok || !deadline.Equal(before.Add(shutdownTimeout-sendCutGrace)) {
							t.Error("mailer lost part of its drain budget")
						}
						select {
						case <-stopped.done:
							return nil
						case <-ctx.Done():
							return ctx.Err()
						}
					},
					Wait: []stopping{stopped},
				})
				if err != nil || time.Since(before) != 0 {
					t.Fatal("shutdown waited for a separate push budget")
				}
			})
		})
	}
}
