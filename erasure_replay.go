package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
	"github.com/skylab-kulubu/skynotify-backend/internal/config"
	"github.com/skylab-kulubu/skynotify-backend/internal/coremembers"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/erasure"
	"github.com/skylab-kulubu/skynotify-backend/internal/keycloak"
)

// erasure-replay reads core's completed erasures from matching backups.
// It starts no server, publisher or sender and never asks for live addresses.
// It erases nobody on the stream's word. Core is asked first whether the
// request is its own, so another environment's stream erases nothing, and then,
// like the HTTP command and the event, whether it is erasing the person or no
// longer knows them.
func runErasureReplay(args []string, in *os.File, out, stderr io.Writer) int {
	stat, err := in.Stat()
	if len(args) != 0 || err != nil || stat.Mode()&os.ModeCharDevice != 0 {
		fmt.Fprintln(stderr, "usage: pipe core's NDJSON into skynotify-backend erasure-replay")
		return 2
	}
	if err := config.LoadEnv(); err != nil {
		fmt.Fprintln(stderr, "erasure-replay: invalid configuration")
		return 2
	}
	members, requests := replayClients(config.Value)
	if members == nil || requests == nil {
		fmt.Fprintln(stderr, "erasure-replay requires CORE_URL, KEYCLOAK_REALM_URL, KEYCLOAK_SERVICE_CLIENT_ID and KEYCLOAK_SERVICE_CLIENT_SECRET: core is asked about every request and person first")
		return 2
	}
	return replayFromEnv(config.Value, members, requests, in, out, stderr)
}

// replayRequests says whether core holds a request (erasure.Client).
type replayRequests interface {
	Known(context.Context, database.AccountErasure) error
}

// replayClients ask core about a person and a request with SkyNotify's service
// account, as the server does; nil when a setting is missing.
func replayClients(getenv func(string) string) (accessgate.Members, replayRequests) {
	value := func(name string) string { return strings.TrimSpace(getenv(name)) }
	admin, err := keycloak.ParseAdminURL(value("KEYCLOAK_ADMIN_URL"))
	realm, id, secret := value("KEYCLOAK_REALM_URL"), value("KEYCLOAK_SERVICE_CLIENT_ID"), value("KEYCLOAK_SERVICE_CLIENT_SECRET")
	if err != nil || realm == "" || id == "" || secret == "" {
		return nil, nil
	}
	tokens := keycloak.NewClient(realm, admin, id, secret)
	members, requests := coremembers.NewClient(value("CORE_URL"), tokens, nil), erasure.NewClient(value("CORE_URL"), tokens, nil)
	if members == nil || requests == nil {
		return nil, nil
	}
	return members, requests
}

var (
	errReplayNotBlocked   = errors.New("core says the account is live")
	errReplayUnverifiable = errors.New("core could not be asked")
	errReplayRequest      = errors.New("core did not confirm the request")
)

func replayFromEnv(getenv func(string) string, members accessgate.Members, requests replayRequests, in io.Reader, out, stderr io.Writer) int {
	url := strings.TrimSpace(getenv("DATABASE_URL"))
	if paused, _ := senderState(getenv); !paused || url == "" {
		fmt.Fprintln(stderr, "erasure-replay requires MAIL_SENDER=paused and DATABASE_URL")
		return 2
	}
	timeout, err := erasureTimeout(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "erasure-replay: %v\n", err)
		return 2
	}
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		fmt.Fprintln(stderr, "erasure-replay: database configuration unavailable")
		return 1
	}
	defer pool.Close()
	store := database.NewStore(pool)
	check := accessgate.NewErasureCheck(nil, pool, members)
	return replayLines(in, out, stderr, timeout, func(ctx context.Context, c database.AccountErasure) (*database.AccountErasureReceipt, error) {
		// The HTTP command's order: a receipt answers at once; otherwise the
		// checks, then the block, then the erasure.
		if receipt, err := store.FindAccountErasureReceipt(ctx, c.RequestID); err != nil || receipt != nil {
			return receipt, err
		}
		if err := requests.Known(ctx, c); errors.Is(err, erasure.ErrUnknown) {
			return nil, err
		} else if err != nil {
			return nil, errReplayRequest
		}
		switch check.Erasing(ctx, c.Subject) {
		case accessgate.ErasingYes:
		case accessgate.ErasingNo:
			return nil, errReplayNotBlocked
		default:
			return nil, errReplayUnverifiable
		}
		if err := check.Block(ctx, c.Subject); err != nil {
			return nil, err
		}
		return store.EraseAccount(ctx, c)
	})
}

type replayResult struct {
	Line   int              `json:"line"`
	Status string           `json:"status"`
	Counts map[string]int64 `json:"counts,omitempty"`
}

func replayLines(in io.Reader, out, stderr io.Writer, timeout time.Duration, erase func(context.Context, database.AccountErasure) (*database.AccountErasureReceipt, error)) int {
	results, failures := json.NewEncoder(out), json.NewEncoder(stderr)
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, erasure.MaxBody+2), erasure.MaxBody+2)
	line, rc := 0, 0
	for scanner.Scan() {
		line++
		result := replayResult{Line: line, Status: "invalid_command"}
		if cmd, ok := erasure.ParseReplay(scanner.Bytes()); ok {
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			receipt, err := erase(ctx, cmd)
			cancel()
			result.Status = "store_unavailable"
			if errors.Is(err, database.ErrAccountErasureInProgress) {
				result.Status = "in_progress"
			} else if errors.Is(err, erasure.ErrUnknown) {
				result.Status = "request_unknown"
			} else if errors.Is(err, errReplayRequest) {
				result.Status = "request_unverified"
			} else if errors.Is(err, errReplayNotBlocked) {
				result.Status = "subject_not_blocked"
			} else if errors.Is(err, errReplayUnverifiable) {
				result.Status = "subject_unverified"
			} else if err == nil && receipt != nil && receipt.RequestID == cmd.RequestID {
				if counts, err := receipt.PublicCounts(); err == nil {
					result.Status, result.Counts = "completed", counts
					if results.Encode(result) != nil {
						return 1
					}
					continue
				}
			}
		}
		rc = 1
		if failures.Encode(result) != nil {
			return 1
		}
	}
	if scanner.Err() != nil {
		_ = failures.Encode(replayResult{Line: line + 1, Status: "read_error"})
		return 1
	}
	return rc
}
