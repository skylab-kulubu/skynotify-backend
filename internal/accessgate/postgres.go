package accessgate

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// SkyNotify's own record of the accounts it refuses (account_blocks;
// docs/account-access-gate.md), SkyMail's shape: written by core's events on
// skynotify.core and by core's Erasure command, read by the gate once
// ACCOUNT_ACCESS_GATE_SOURCE is compare or postgres. The record is written
// whatever the gate's mode and source.
//
// A row holds the SHA-256 of the person's Keycloak subject (Digest), never
// the subject; why the account is blocked (ReasonErasure; ReasonDisabled
// once SkyNotify reads core.account.disabled); what wrote it first and when.
// An erasure is not undone and a Keycloak subject is never given again: an
// erasure row has no end.

// Why an account is blocked (account_blocks.reason).
const (
	// ReasonErasure: core is erasing the account (core.account.erasure_started
	// or the Erasure command). Permanent; it overrides ReasonDisabled.
	ReasonErasure = "erasure"
	// ReasonDisabled: the account is disabled in Keycloak (core's
	// core.account.disabled, to come; core.account.enabled ends it). Nothing
	// writes it yet.
	ReasonDisabled = "disabled"
)

// Where a block came from (account_blocks.source).
const (
	// SourceCoreEvent is an event of core's on skynotify.core.
	SourceCoreEvent = "core_event"
	// SourceErasureCommand is core's Erasure command.
	SourceErasureCommand = "erasure_command"
)

// Digest is what the record keeps of sub: its SHA-256 (SkyMail's; core's
// Redis markers hash the issuer too, MarkerKey).
func Digest(sub string) []byte {
	sum := sha256.Sum256([]byte(sub))
	return sum[:]
}

// Execer writes a block: a transaction or the pool.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// BlockErasure records that sub's account is being erased, from source, at
// now. A repeat (the event and the command, or a redelivery) keeps the first
// erasure row; a disabled row becomes an erasure row.
func BlockErasure(ctx context.Context, db Execer, sub, source string, now time.Time) error {
	if _, err := db.Exec(ctx, `
		INSERT INTO account_blocks (sub_digest, reason, source, blocked_at) VALUES ($1, 'erasure', $2, $3)
		ON CONFLICT (sub_digest) DO UPDATE SET reason = 'erasure', source = EXCLUDED.source, blocked_at = EXCLUDED.blocked_at
		WHERE account_blocks.reason <> 'erasure'`, Digest(sub), source, now); err != nil {
		// pgx's error may quote the arguments: the subject is left out.
		return errors.New("accessgate: the block could not be recorded")
	}
	return nil
}

// Querier reads the record: the pool.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Store reads account_blocks.
type Store struct{ db Querier }

// NewStore reads the record in db.
func NewStore(db Querier) *Store { return &Store{db: db} }

// Blocked says whether sub's account is blocked, for any reason; an error is
// no answer.
func (s *Store) Blocked(ctx context.Context, sub string) (bool, error) {
	if s == nil || s.db == nil {
		return false, errors.New("accessgate: no record")
	}
	var blocked bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM account_blocks WHERE sub_digest = $1)`, Digest(sub)).Scan(&blocked); err != nil {
		return false, errors.New("accessgate: the record could not be read")
	}
	return blocked, nil
}

// ErasureRecorded says whether the record holds sub's erasure (a disabled
// account is not one); an error is no answer.
func (s *Store) ErasureRecorded(ctx context.Context, sub string) (bool, error) {
	if s == nil || s.db == nil {
		return false, errors.New("accessgate: no record")
	}
	var erasing bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM account_blocks WHERE sub_digest = $1 AND reason = 'erasure')`, Digest(sub)).Scan(&erasing); err != nil {
		return false, errors.New("accessgate: the record could not be read")
	}
	return erasing, nil
}

// PostgresTimeout bounds one read of the record on /v1: a database that hangs
// answers 503 instead of holding the request.
const PostgresTimeout = time.Second

// PostgresGate is the gate's Reader on the own record.
type PostgresGate struct {
	store   *Store
	timeout time.Duration
}

// NewPostgresGate reads store, each read bounded by PostgresTimeout.
func NewPostgresGate(store *Store) *PostgresGate {
	return &PostgresGate{store: store, timeout: PostgresTimeout}
}

func (g *PostgresGate) Check(ctx context.Context, subject string) Decision {
	if g == nil || subject == "" {
		return Unavailable
	}
	ctx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	blocked, err := g.store.Blocked(ctx, subject)
	switch {
	case err != nil:
		return Unavailable
	case blocked:
		return Blocked
	default:
		return Allowed
	}
}

// Ready is nil: the record is SkyNotify's own database, which /ready checks
// already.
func (g *PostgresGate) Ready(context.Context) error {
	if g == nil {
		return errors.New("account access gate unavailable")
	}
	return nil
}
