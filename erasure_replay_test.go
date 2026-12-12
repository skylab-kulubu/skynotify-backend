package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/skylab-kulubu/skynotify-backend/internal/database"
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
		"same identities":   {strings.Replace(valid, "0193a1b2-0000-7000-8000-000000000008", sub, 1), nil, false, 0, "invalid_command"},
		"uppercase request": {strings.Replace(valid, "0193a1b2", "0193A1B2", 1), nil, false, 0, "invalid_command"},
		"extra field":       {strings.Replace(valid, `"emails":`, `"x":0,"emails":`, 1), nil, false, 0, "invalid_command"},
		"bad line":          {valid + "\n" + address + "\n" + valid, nil, false, 2, "invalid_command"},
		"too long":          {strings.Repeat(address, 500), nil, false, 0, "read_error"},
	} {
		t.Run(name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			n := 0
			rc := replayLines(strings.NewReader(tc.input), &out, &errOut, func(ctx context.Context, c database.AccountErasure) (*database.AccountErasureReceipt, error) {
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

func TestErasureReplayCommand(t *testing.T) {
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
	var out, errOut bytes.Buffer
	if replayFromEnv(get, strings.NewReader(line), &out, &errOut) == 0 || out.Len() != 0 {
		t.Fatal("accepted before pausing")
	}
	env["MAIL_SENDER"] = "paused"
	errOut.Reset()
	if replayFromEnv(get, strings.NewReader(line+"\n"+line), &out, &errOut) != 0 || errOut.Len() != 0 || strings.Count(out.String(), `"recipients_deleted":1`) != 2 {
		t.Fatal("did not repeat receipt")
	}
	var recipients, blocks, receipts, replies, events int
	err := db.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM recipients),(SELECT count(*) FROM account_blocks),(SELECT count(*) FROM account_erasure_receipts),(SELECT count(*) FROM skynotify_event_outbox),(SELECT count(*) FROM consumed_events)`).Scan(&recipients, &blocks, &receipts, &replies, &events)
	if err != nil || recipients != 0 || blocks != 1 || receipts != 1 || replies != 0 || events != 0 {
		t.Fatal("unexpected replay effects")
	}
}
