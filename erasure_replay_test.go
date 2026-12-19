package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/erasure"
	"github.com/skylab-kulubu/skynotify-backend/internal/migrations"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

func TestErasureReplay(t *testing.T) {
	const sub = "5f7c2a8e-0000-4000-8000-000000000001"
	const address = "replay@example.invalid"
	const valid = `{"request_id":"0193a1b2-0000-7000-8000-000000000008","subject_id":"` + sub + `","emails":["` + address + `"]}`
	for name, tc := range map[string]struct {
		input   string
		failure error
		ok      bool
		calls   int
		status  string
	}{
		"completed":         {valid, nil, true, 1, "completed"},
		"no addresses":      {strings.Replace(valid, `"`+address+`"`, "", 1), nil, true, 1, "completed"},
		"waiting":           {valid, database.ErrAccountErasureInProgress, false, 1, "in_progress"},
		"error":             {valid, errors.New(valid), false, 1, "store_unavailable"},
		"another core's":    {valid, erasure.ErrUnknown, false, 1, "request_unknown"},
		"request not asked": {valid, errReplayRequest, false, 1, "request_unverified"},
		"live account":      {valid, errReplayNotBlocked, false, 1, "subject_not_blocked"},
		"core not asked":    {valid, errReplayUnverifiable, false, 1, "subject_unverified"},
		"same identities":   {strings.Replace(valid, "0193a1b2-0000-7000-8000-000000000008", sub, 1), nil, false, 0, "invalid_command"},
		"uppercase request": {strings.Replace(valid, "0193a1b2", "0193A1B2", 1), nil, false, 0, "invalid_command"},
		"extra field":       {strings.Replace(valid, `"emails":`, `"x":0,"emails":`, 1), nil, false, 0, "invalid_command"},
		"bad line":          {valid + "\n" + address + "\n" + valid, nil, false, 2, "invalid_command"},
		"too long":          {strings.Repeat(address, 500), nil, false, 0, "read_error"},
	} {
		t.Run(name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			n := 0
			rc := replayLines(strings.NewReader(tc.input), &out, &errOut, time.Minute, func(ctx context.Context, c database.AccountErasure) (*database.AccountErasureReceipt, error) {
				n++
				return &database.AccountErasureReceipt{RequestID: c.RequestID, CompletedAt: time.Now(), Counts: []byte(`{"recipients_deleted":2}`)}, tc.failure
			})
			if n != tc.calls || (rc == 0) != tc.ok {
				t.Fatal("wrong number of erasures or exit code")
			}
			combined := out.String() + errOut.String()
			if strings.Contains(combined, address) || strings.Contains(combined, sub) || !strings.Contains(combined, `"status":"`+tc.status+`"`) {
				t.Fatal("unsafe replay output or missing status")
			}
			if tc.ok && (!strings.Contains(out.String(), `"recipients_deleted":2`) || errOut.Len() != 0) {
				t.Fatal("receipt counts missing")
			}
			if name == "bad line" && !strings.Contains(errOut.String(), `"line":2`) {
				t.Fatal("wrong line number")
			}
		})
	}
}

// replayCore is core's two reads: what it says of each person and request, and
// what was asked about.
type replayCore struct {
	member     accessgate.Member
	err        error
	asked      []string
	requestErr error
	requests   []string
}

func (c *replayCore) Known(_ context.Context, command database.AccountErasure) error {
	c.requests = append(c.requests, command.RequestID.String())
	return c.requestErr
}

func (c *replayCore) Member(_ context.Context, sub string) (accessgate.Member, error) {
	c.asked = append(c.asked, sub)
	return c.member, c.err
}

func TestErasureReplayCommand(t *testing.T) {
	const sub = "5f7c2a8e-0000-4000-8000-000000000001"
	const requestID = "0193a1b2-0000-7000-8000-000000000008"
	const line = `{"request_id":"0193a1b2-0000-7000-8000-000000000008","subject_id":"5f7c2a8e-0000-4000-8000-000000000001","emails":["replay@example.invalid"]}`
	db := testpostgres.StartDatabase(t)
	ctx := t.Context()
	if _, err := migrations.Run(ctx, db.URL, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO recipients (full_name,email) VALUES('Fixture User','replay@example.invalid')`); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"DATABASE_URL": db.URL}
	get := func(k string) string { return env[k] }
	effects := func(name string, want [5]int) {
		t.Helper()
		var got [5]int
		err := db.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM recipients),(SELECT count(*) FROM account_blocks),(SELECT count(*) FROM account_erasure_receipts),(SELECT count(*) FROM skynotify_event_outbox),(SELECT count(*) FROM consumed_events)`).Scan(&got[0], &got[1], &got[2], &got[3], &got[4])
		if err != nil || got != want {
			t.Fatalf("%s: recipients, blocks, receipts, replies, consumed events = %v (%v), want %v", name, got, err, want)
		}
	}
	var out, errOut bytes.Buffer
	gone := &replayCore{}
	if replayFromEnv(get, gone, gone, strings.NewReader(line), &out, &errOut) == 0 || out.Len() != 0 || len(gone.asked)+len(gone.requests) != 0 {
		t.Fatal("accepted before pausing")
	}
	env["MAIL_SENDER"] = "paused"

	// Another environment's stream: this core knows neither the request nor
	// the person, whose address may be someone's here. Nor is a line erased
	// while core does not answer for its request.
	for status, requestErr := range map[string]error{"request_unknown": erasure.ErrUnknown, "request_unverified": erasure.ErrUnavailable} {
		core := &replayCore{requestErr: requestErr}
		out.Reset()
		errOut.Reset()
		if replayFromEnv(get, core, core, strings.NewReader(line), &out, &errOut) != 1 || out.Len() != 0 || !strings.Contains(errOut.String(), `"status":"`+status+`"`) {
			t.Fatalf("%s: out %q, err %q", status, out.String(), errOut.String())
		}
		if len(core.requests) != 1 || core.requests[0] != requestID {
			t.Fatalf("%s: core was asked about %v", status, core.requests)
		}
		effects(status, [5]int{1, 0, 0, 0, 0})
	}

	// A wrong stream of this core: a person core says is live, or cannot say
	// anything of, keeps their data and their access.
	for status, core := range map[string]*replayCore{
		"subject_not_blocked": {member: accessgate.Member{Found: true}},
		"subject_unverified":  {err: errors.New("core is down")},
	} {
		out.Reset()
		errOut.Reset()
		if replayFromEnv(get, core, core, strings.NewReader(line), &out, &errOut) != 1 || out.Len() != 0 || !strings.Contains(errOut.String(), `"status":"`+status+`"`) {
			t.Fatalf("%s: out %q, err %q", status, out.String(), errOut.String())
		}
		if len(core.asked) != 1 || core.asked[0] != sub {
			t.Fatalf("%s: core was asked %d times", status, len(core.asked))
		}
		effects(status, [5]int{1, 0, 0, 0, 0})
	}

	// Erased in core (it no longer knows them): erased here too, once.
	out.Reset()
	errOut.Reset()
	if replayFromEnv(get, gone, gone, strings.NewReader(line+"\n"+line), &out, &errOut) != 0 || errOut.Len() != 0 || strings.Count(out.String(), `"recipients_deleted":1`) != 2 {
		t.Fatal("did not repeat receipt")
	}
	effects("completed", [5]int{0, 1, 1, 0, 0})
	if len(gone.requests) != 1 {
		t.Fatalf("core was asked %d times; a receipt answers without it", len(gone.requests))
	}

	// Without core to ask there is no replay.
	if members, requests := replayClients(func(string) string { return "" }); members != nil || requests != nil {
		t.Fatal("a replay without CORE_URL")
	}
}
