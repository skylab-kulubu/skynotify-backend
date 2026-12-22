package accessgate

import (
	"context"
	"time"
)

// Erasing is whether core is erasing a person, as the Erasure command needs
// to know before it erases anything (account erasure spec §5 rule 2): a
// stolen core-erasure secret must not erase someone who never asked.
type Erasing int

const (
	// ErasingUnknown: no source could say (503, core tries again).
	ErasingUnknown Erasing = iota
	// ErasingYes: core is erasing the person (or no longer knows them).
	ErasingYes
	// ErasingNo: core says the account is live (409 subject_not_blocked).
	ErasingNo
)

// Member is what core's member read says of one person (POST
// /v1/members/resolve; coremembers.Client).
type Member struct {
	// Found false: core answers for nobody by that subject (erased).
	Found bool
	// Erasing: core is erasing them.
	Erasing bool
}

// Members asks core about one person.
type Members interface {
	Member(ctx context.Context, sub string) (Member, error)
}

// ErasureCheck answers Erasing for the Erasure command.
//
//   - While the gate reads core's Redis (the redis and compare sources, log
//     or enforce), the marker core writes before it sends the command
//     decides, as before: there, Allowed, no marker, means a live account.
//   - Otherwise SkyNotify's own record decides first: a row is core's word,
//     from core.account.erasure_started. No row yet (the event may come
//     seconds after the command) asks core itself (SkyMail's way): erasing,
//     or not found, is yes; found is a live account. Without core's answer
//     (CORE_URL unset, core down, or SkyNotify's service account without
//     core's members:read) it is unknown, and the command comes again.
//
// Block then records the erasure in the own record (source
// erasure_command) before the command erases anything: whatever the order
// core's event and the command come in, no write of the person's lands
// after their erasure once the gate reads the own record.
type ErasureCheck struct {
	marker  Reader
	db      DB
	store   *Store
	members Members
	now     func() time.Time
	timeout time.Duration
}

// DB reads and writes the own record: the pool.
type DB interface {
	Querier
	Execer
}

// NewErasureCheck asks marker (nil unless the gate reads Redis), then the
// record in db, then members (nil: core is not asked).
func NewErasureCheck(marker Reader, db DB, members Members) *ErasureCheck {
	return &ErasureCheck{marker: marker, db: db, store: NewStore(db), members: members, now: time.Now, timeout: 5 * time.Second}
}

// Block records sub's erasure from the Erasure command.
func (e *ErasureCheck) Block(ctx context.Context, sub string) error {
	return BlockErasure(ctx, e.db, sub, SourceErasureCommand, e.now())
}

// BlockEvent makes the verified block visible before erasing anything,
// as the HTTP command does. The event transaction can then roll back or
// wait for core without reopening access.
func (e *ErasureCheck) BlockEvent(ctx context.Context, sub string) error {
	ctx, cancel := context.WithTimeout(ctx, PostgresTimeout)
	defer cancel()
	return BlockErasure(ctx, e.db, sub, SourceCoreEvent, e.now())
}

// Erasing says whether core is erasing sub.
func (e *ErasureCheck) Erasing(ctx context.Context, sub string) Erasing {
	if e == nil {
		return ErasingUnknown
	}
	if e.marker != nil {
		check := e.marker.Check
		if c, ok := e.marker.(interface {
			CheckErasure(context.Context, string) Decision
		}); ok {
			check = c.CheckErasure
		}
		switch check(ctx, sub) {
		case Blocked:
			return ErasingYes
		case Allowed:
			return ErasingNo
		default:
			return ErasingUnknown
		}
	}
	readCtx, cancel := context.WithTimeout(ctx, PostgresTimeout)
	recorded, err := e.store.ErasureRecorded(readCtx, sub)
	cancel()
	if err == nil && recorded {
		return ErasingYes
	}
	if e.members == nil {
		return ErasingUnknown
	}
	askCtx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	m, err := e.members.Member(askCtx, sub)
	switch {
	case err != nil:
		return ErasingUnknown
	case !m.Found || m.Erasing:
		return ErasingYes
	default:
		return ErasingNo
	}
}
