package mailer

import (
	"errors"
	"runtime/debug"

	"github.com/rs/zerolog"
)

// A panic in a worker, in the bulk take or while core is asked would end the
// process, and the row that caused it, taken again after its lease, the next
// one: no login code would go either. So each is a failure of its own work
// alone (withoutPanic).

// errPanicked is work that panicked. The log has its stack; the error, which a
// row keeps and the send's page shows, does not say what the panic said.
var errPanicked = errors.New("internal error")

// errSendPanicked is a row whose send panicked, before or after the relay took
// the mail: it is not known which.
var errSendPanicked = errors.New(SendFailedPrefix + " internal error")

// withoutPanic is work's error, or errPanicked when it panicked: the stack is
// logged, never the panic's value, which may name a person.
func withoutPanic(logger *zerolog.Logger, during string, work func() error) (err error) {
	defer func() {
		if recover() != nil {
			logger.Error().Str("event", "mailer_panic").Str("during", during).Bytes("stack", debug.Stack()).
				Msg("The mail engine panicked: this work failed, the rest goes on")
			err = errPanicked
		}
	}()
	return work()
}
