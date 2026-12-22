package bouncereader_test

import (
	"bytes"
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/skylab-kulubu/skynotify-backend/internal/bounce"
	"github.com/skylab-kulubu/skynotify-backend/internal/bouncereader"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

const (
	bilgi  = "bilgi@bildirim.example.org"
	duyuru = "skylab@duyuru.example.org"
	day    = 24 * time.Hour
)

// knownWorld is a reader whose polls and what they leave known are asked.
type knownWorld struct {
	t  *testing.T
	db *database.Store
	g  *fakeGraph
}

func newKnownWorld(t *testing.T) *knownWorld {
	return &knownWorld{t: t, db: store(t), g: newFakeGraph(t, inbox(t)...)}
}

// poll polls hesap and more once; failed says whether one of them must fail.
func (w *knownWorld) poll(failed bool, more ...string) {
	w.t.Helper()
	err := newReader(w.db, w.g, bouncereader.ModeOn, &bytes.Buffer{}, more...).Poll(context.Background())
	if (err != nil) != failed {
		w.t.Fatalf("Poll: %v, want a failure %v", err, failed)
	}
}

func (w *knownWorld) fail(box string, status int) {
	w.g.mu.Lock()
	defer w.g.mu.Unlock()
	w.g.fail[box] = status
}

func (w *knownWorld) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.db.Conn.Exec(context.Background(), sql, args...); err != nil {
		w.t.Fatalf("%v\n%s", err, sql)
	}
}

// age makes a mailbox read for the first time first ago, and last last ago.
func (w *knownWorld) age(box string, first, last time.Duration) {
	w.t.Helper()
	w.exec(`UPDATE mail_bounce_reader_state
	        SET records_since = now() - make_interval(secs => $2) - interval '30 days', last_read_at = now() - make_interval(secs => $3)
	        WHERE mailbox = $1 AND mode = 'on'`, box, first.Seconds(), last.Seconds())
}

// expect asks whether the bounces of mail sent so long ago are known with
// mailboxes configured.
func (w *knownWorld) expect(stage string, mailboxes []string, want map[time.Duration]bool) {
	w.t.Helper()
	reader, err := bounce.ReadReader(context.Background(), w.db, mailboxes)
	if err != nil {
		w.t.Fatal(err)
	}
	now := time.Now()
	for ago, known := range want {
		if got := reader.Known(now.Add(-ago), now.Add(-ago), now); got != known {
			w.t.Errorf("%s: mail sent %s ago: known = %v, want %v (%+v)", stage, ago, got, known, reader)
		}
	}
}

// A mailbox whose polls answer 401 for weeks (the application's secret ran
// out) is not read: what came back since is not known, however often it is
// polled. One failed poll after a read is no stop.
func TestAPollThatFailsIsNotARead(t *testing.T) {
	w := newKnownWorld(t)
	box := []string{mailbox}
	w.poll(false)
	w.fail(mailbox, http.StatusUnauthorized)
	w.poll(true)
	w.expect("one failed poll", box, map[time.Duration]bool{0: true, 29 * day: true, 31 * day: false})

	w.age(mailbox, 90*day, 21*day)
	w.poll(true)
	w.expect("three weeks of 401", box, map[time.Duration]bool{0: false, 20 * day: false, 23 * day: true, 119 * day: true, 121 * day: false})

	// The secret renewed within the 30 days the mailbox keeps a report:
	// everything that came meanwhile is read.
	w.fail(mailbox, 0)
	w.poll(false)
	w.expect("read again", box, map[time.Duration]bool{0: true, 20 * day: true, 119 * day: true, 121 * day: false})
}

// The record begins with the first poll that read the mailbox to the end, not
// with the first that tried.
func TestTheRecordBeginsWithTheFirstRead(t *testing.T) {
	w := newKnownWorld(t)
	box := []string{mailbox}
	w.fail(mailbox, http.StatusForbidden)
	w.poll(true)
	w.expect("never read", box, map[time.Duration]bool{0: false, 29 * day: false})
	w.exec(`UPDATE mail_bounce_reader_state SET created_at = now() - interval '25 days'`)
	w.fail(mailbox, 0)
	w.poll(false)
	w.expect("first read", box, map[time.Duration]bool{0: true, 29 * day: true, 31 * day: false})
}

// A reader off for longer than the mailbox keeps a report never read what was
// deleted meanwhile: its record begins again.
func TestAMailboxNotReadForAMonthBeginsAgain(t *testing.T) {
	w := newKnownWorld(t)
	box := []string{mailbox}
	w.poll(false)
	w.age(mailbox, 200*day, 40*day)
	w.expect("off", box, map[time.Duration]bool{0: false, 39 * day: false, 42 * day: true})
	w.poll(false)
	w.expect("on again", box, map[time.Duration]bool{0: true, 29 * day: true, 31 * day: false, 42 * day: false})
}

// Of three mailboxes one cannot be read: a send does not say which one its
// reports come back to, so nothing is known until it is read. A mailbox added
// later begins its own record, and one no longer configured is not asked.
func TestEveryConfiguredMailboxMustBeRead(t *testing.T) {
	w := newKnownWorld(t)
	boxes := []string{mailbox, bilgi, duyuru}
	w.fail(duyuru, http.StatusForbidden)
	w.poll(true, bilgi, duyuru)
	w.expect("one of three never read", boxes, map[time.Duration]bool{0: false, 10 * day: false})
	w.expect("the two that are read", boxes[:2], map[time.Duration]bool{0: true, 10 * day: true})
	w.expect("the reader off", nil, map[time.Duration]bool{0: false, 10 * day: false})

	w.age(mailbox, 90*day, 0)
	w.age(bilgi, 90*day, 0)
	w.fail(duyuru, 0)
	w.poll(false, bilgi, duyuru)
	w.expect("the third added later", boxes, map[time.Duration]bool{0: true, 29 * day: true, 31 * day: false})
	w.expect("without the third", boxes[:2], map[time.Duration]bool{0: true, 31 * day: true})

	w.fail(bilgi, http.StatusUnauthorized)
	w.age(bilgi, 90*day, 5*day)
	w.poll(true, bilgi, duyuru)
	w.expect("one of three stopped", boxes, map[time.Duration]bool{0: false, 4 * day: false, 7 * day: true})
}
