package mailer

import (
	"context"
	"errors"
	"runtime/debug"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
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

// What the mail engine may panic during (skynotify_panics_total).
const (
	duringSend        = "send"
	duringBulkTake    = "bulk_take"
	duringConsents    = "consents"
	duringPreferences = "preferences"
	duringNextRows    = "next_rows"
)

var panicsDuring = []string{duringSend, duringBulkTake, duringConsents, duringPreferences, duringNextRows}

// takePanicDelay is how long the rows of a bulk take that panicked wait: long
// enough for the lane to go on, and takePanicStep apart, so that the row at
// fault is not taken with the same others again.
const (
	takePanicDelay = 15 * time.Minute
	takePanicStep  = time.Minute
)

// withoutPanic is work's error, or errPanicked when it panicked: the stack is
// logged and the panic counted, never its value, which may name a person.
func (m *mailerImpl) withoutPanic(logger *zerolog.Logger, during string, work func() error) (err error) {
	defer func() {
		if recover() != nil {
			m.metrics.panicked(during)
			logger.Error().Str("event", "mailer_panic").Str("during", during).Bytes("stack", debug.Stack()).
				Msg("The mail engine panicked: this work failed, the rest goes on")
			err = errPanicked
		}
	}()
	return work()
}

// mostRowsLeftOut is how many of the next rows may panic in a round before it
// reads no more of them: past a few it is not the rows, and each writes its
// stack to the log.
const mostRowsLeftOut = 10

// readNextRows has read decide about each of the next rows core is asked about
// (ask_together.go). A row that panics is left out, and the question goes
// without it.
func readNextRows[R any](m *mailerImpl, logger *zerolog.Logger, rows []R, id func(R) uuid.UUID, read func(R)) {
	leftOut := 0
	for _, row := range rows {
		if leftOut == mostRowsLeftOut {
			return
		}
		rowLogger := logger.With().Str("job_id", id(row).String()).Logger()
		if m.withoutPanic(&rowLogger, duringNextRows, func() error {
			read(row)
			return nil
		}) != nil {
			leftOut++
		}
	}
}

// postponeRows puts off the rows of a bulk take that panicked, once its
// transaction is rolled back: one of them is at fault, and at the head of the
// lane it would hold up every row behind it.
func (m *mailerImpl) postponeRows(ctx context.Context, logger *zerolog.Logger, ids []uuid.UUID) {
	if len(ids) == 0 {
		return
	}
	delays := make([]int, len(ids))
	names := make([]string, len(ids))
	for i, id := range ids {
		delays[i], names[i] = int((takePanicDelay+time.Duration(i)*takePanicStep)/time.Second), id.String()
	}
	if _, err := m.db.PostponePendingRows(ctx, database.PostponePendingRowsParams{Ids: ids, DelaySeconds: delays}); err != nil {
		logger.Err(err).Strs("job_ids", names).Msg("Failed to put off the rows of a bulk take that panicked: the next turn takes them again")
		return
	}
	logger.Error().Str("event", "mailer_rows_postponed").Strs("job_ids", names).Dur("delay", takePanicDelay).
		Msg("The bulk take panicked over one of these rows: put off, the lane goes on")
}
