package main

import (
	"context"

	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/push"
)

// The signal stops push immediately, in parallel with the mailer's drain.
// A restore pause leaves the notification handler's queue mode unchanged.
func startPush(stop context.Context, mode push.Mode, sender mailer.Sender, run func(context.Context)) stopping {
	done := make(chan struct{})
	if mode.Writes() && sender == mailer.SenderOn && stop.Err() == nil {
		go func() {
			defer close(done)
			run(stop)
		}()
	} else {
		close(done)
	}
	return stopping{name: "the push sender", done: done}
}
