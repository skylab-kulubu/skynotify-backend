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
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/erasure"
)

// erasure-replay reads core's completed erasures from matching backups.
// It starts no server, publisher or sender and never asks for live addresses.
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
	return replayFromEnv(config.Value, in, out, stderr)
}

func replayFromEnv(getenv func(string) string, in io.Reader, out, stderr io.Writer) int {
	url := strings.TrimSpace(getenv("DATABASE_URL"))
	if paused, _ := senderState(getenv); !paused || url == "" {
		fmt.Fprintln(stderr, "erasure-replay requires MAIL_SENDER=paused and DATABASE_URL")
		return 2
	}
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		fmt.Fprintln(stderr, "erasure-replay: database configuration unavailable")
		return 1
	}
	defer pool.Close()
	store := database.NewStore(pool)
	return replayLines(in, out, stderr, func(ctx context.Context, c database.AccountErasure) (*database.AccountErasureReceipt, error) {
		if err := accessgate.BlockErasure(ctx, pool, c.Subject, accessgate.SourceErasureCommand, time.Now()); err != nil {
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

func replayLines(in io.Reader, out, stderr io.Writer, erase func(context.Context, database.AccountErasure) (*database.AccountErasureReceipt, error)) int {
	results, failures := json.NewEncoder(out), json.NewEncoder(stderr)
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, erasure.MaxBody+2), erasure.MaxBody+2)
	line, rc := 0, 0
	for scanner.Scan() {
		line++
		result := replayResult{Line: line, Status: "invalid_command"}
		if cmd, ok := erasure.ParseReplay(scanner.Bytes()); ok {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			receipt, err := erase(ctx, cmd)
			cancel()
			result.Status = "store_unavailable"
			if errors.Is(err, database.ErrAccountErasureInProgress) {
				result.Status = "in_progress"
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
