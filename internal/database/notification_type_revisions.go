package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Who wrote a notification type's revision.
const (
	NotificationTypeSeed     = "seed"
	NotificationTypeOperator = "operator"
)

// The channel of the one notification variant there is: the inbox text.
const inboxChannel = "inbox"

// NotificationTypeAuthor is who wrote a notification type's revision, with
// the Keycloak subject of the token and the name it carried then.
type NotificationTypeAuthor struct {
	// seed: the Template seed, from the repo; operator: a person, in SkyNotify.
	Kind string `json:"kind" enums:"seed,operator"`
	// Null when not known: the first revisions, made from types written before revisions were kept.
	Sub *string `json:"sub" extensions:"x-nullable"`
	// Null when not known.
	Name *string `json:"name" extensions:"x-nullable"`
}

// NotificationTypeInbox is a type's inbox text.
type NotificationTypeInbox struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Link    string `json:"link"`
}

// NotificationTypeSnapshot is what a revision of a notification type holds.
type NotificationTypeSnapshot struct {
	Category        *string  `json:"category" extensions:"x-nullable"`
	Required        bool     `json:"required"`
	DefaultChannels []string `json:"default_channels"`
	Lane            string   `json:"lane" enums:"system,bulk"`
	// The inbox text, kept also while the channels do not hold inbox; null when the type has none.
	Inbox *NotificationTypeInbox `json:"inbox" extensions:"x-nullable"`
	// One notification's variables as an example; null when the seed gave none.
	SampleVariables json.RawMessage `json:"sample_variables" swaggertype:"object" extensions:"x-nullable"`
}

// GoesTo reports whether the type goes by the channel.
func (s NotificationTypeSnapshot) GoesTo(channel string) bool {
	return slices.Contains(s.DefaultChannels, channel)
}

// Sample is the sample variables read; false when there are none.
func (s NotificationTypeSnapshot) Sample() (map[string]any, bool) {
	var sample map[string]any
	if len(s.SampleVariables) == 0 || json.Unmarshal(s.SampleVariables, &sample) != nil || sample == nil {
		return nil, false
	}
	return sample, true
}

func sameChannels(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

func (s NotificationTypeSnapshot) equal(o NotificationTypeSnapshot) bool {
	mine, hasMine := s.Sample()
	theirs, hasTheirs := o.Sample()
	return reflect.DeepEqual(s.Category, o.Category) && s.Required == o.Required && s.Lane == o.Lane &&
		sameChannels(s.DefaultChannels, o.DefaultChannels) && reflect.DeepEqual(s.Inbox, o.Inbox) &&
		hasMine == hasTheirs && reflect.DeepEqual(mine, theirs)
}

// overwritten names what a seed asking for want would change of what an
// operator can set: the channels and the inbox text, the one a closed inbox
// keeps too. seeded is the seed's own inbox text: with the inbox closed on
// both sides, that one may go unasked.
func (s NotificationTypeSnapshot) overwritten(want NotificationTypeSnapshot, seeded *NotificationTypeInbox) []string {
	fields := []string{}
	if !sameChannels(s.DefaultChannels, want.DefaultChannels) {
		fields = append(fields, "default_channels")
	}
	if !s.GoesTo(inboxChannel) && !want.GoesTo(inboxChannel) && reflect.DeepEqual(s.Inbox, seeded) {
		return fields
	}
	var now, asked NotificationTypeInbox
	if s.Inbox != nil {
		now = *s.Inbox
	}
	if want.Inbox != nil {
		asked = *want.Inbox
	}
	for _, field := range []struct {
		name string
		same bool
	}{
		{"inbox.title", now.Title == asked.Title},
		{"inbox.summary", now.Summary == asked.Summary},
		{"inbox.link", now.Link == asked.Link},
	} {
		if !field.same {
			fields = append(fields, field.name)
		}
	}
	return fields
}

// NotificationTypeState is a notification type with its inbox text and, while
// it is as an operator left it, that operator's name.
type NotificationTypeState struct {
	NotificationType
	Inbox        *NotificationTypeInbox
	OperatorName *string
}

// Snapshot is what a revision of the type as it is now holds.
func (t NotificationTypeState) Snapshot() NotificationTypeSnapshot {
	return NotificationTypeSnapshot{Category: t.Category, Required: t.Required, DefaultChannels: t.DefaultChannels,
		Lane: t.Lane, Inbox: t.Inbox, SampleVariables: t.SampleVariables}
}

// NotificationTypeSeedConflict refuses a Template seed that would write over
// what an operator changed since the last one. The type was left as it was,
// but for its sample variables, which are the seed's.
type NotificationTypeSeedConflict struct {
	ChangedAt     time.Time
	ChangedByName *string
	// What the seed would have written over: default_channels, inbox.title, inbox.summary, inbox.link.
	Fields []string
}

func (e *NotificationTypeSeedConflict) Error() string {
	return fmt.Sprintf("an operator changed the notification type since the last seed: %v", e.Fields)
}

// NotificationTypeRevisionConflict refuses an operator's write that names
// another revision than the type's: somebody wrote it in between.
type NotificationTypeRevisionConflict struct{ Revision int }

func (e *NotificationTypeRevisionConflict) Error() string {
	return fmt.Sprintf("the notification type is at revision %d", e.Revision)
}

// ReadNotificationType reads a type with its inbox text. The row is read
// first: a write in between leaves the revision older than the text, and an
// edit of it is refused.
func (q *Queries) ReadNotificationType(ctx context.Context, key string) (NotificationTypeState, error) {
	row, err := q.GetNotificationType(ctx, key)
	if err != nil {
		return NotificationTypeState{}, err
	}
	return q.notificationTypeState(ctx, row)
}

func (q *Queries) notificationTypeState(ctx context.Context, row NotificationType) (NotificationTypeState, error) {
	state := NotificationTypeState{NotificationType: row}
	variant, err := q.GetNotificationVariant(ctx, GetNotificationVariantParams{Type: row.Key, Channel: inboxChannel})
	switch {
	case err == nil:
		state.Inbox = &NotificationTypeInbox{Title: variant.Title, Summary: variant.Summary, Link: variant.Link}
	case !errors.Is(err, pgx.ErrNoRows):
		return state, err
	}
	if row.OperatorChangedAt == nil {
		return state, nil
	}
	operators, err := q.ListNotificationTypeOperators(ctx, &row.Key)
	if err != nil {
		return state, err
	}
	for _, operator := range operators {
		state.OperatorName = operator.AuthorName
	}
	return state, nil
}

// SeedNotificationType writes the type of the key as the Template seed asks
// for it. A type already so gets no new revision, and is never refused. One an
// operator changed since the last seed is written over only when forced, or
// when the seed leaves what the operator can set as the operator has it;
// otherwise only its sample variables are written, with no new revision, and
// the error is a *NotificationTypeSeedConflict.
func (s *Store) SeedNotificationType(ctx context.Context, key string, author NotificationTypeAuthor, want NotificationTypeSnapshot, force bool) (NotificationTypeState, error) {
	author.Kind = NotificationTypeSeed
	var seeded NotificationTypeState
	var conflict *NotificationTypeSeedConflict
	err := s.InTx(ctx, func(q *Queries) error {
		created, err := q.InsertNotificationType(ctx, InsertNotificationTypeParams{Key: key, Category: want.Category, Required: want.Required,
			DefaultChannels: want.DefaultChannels, Lane: want.Lane, SampleVariables: want.SampleVariables})
		if err != nil {
			return err
		}
		if created == 1 {
			if err := q.writeNotificationTypeInbox(ctx, key, want.Inbox); err != nil {
				return err
			}
			if err := q.recordNotificationType(ctx, key, 1, author, want); err != nil {
				return err
			}
			seeded, err = q.ReadNotificationType(ctx, key)
			return err
		}

		now, err := q.lockNotificationType(ctx, key)
		if err != nil {
			return err
		}
		if now.Snapshot().equal(want) {
			seeded = now
			if now.OperatorChangedAt == nil {
				return nil
			}
			seeded.OperatorName = nil
			seeded.NotificationType, err = q.MarkNotificationTypeSeeded(ctx, key)
			return err
		}
		if now.OperatorChangedAt != nil && !force {
			text, err := q.seededInbox(ctx, now)
			if err != nil {
				return err
			}
			if fields := now.Snapshot().overwritten(want, text); len(fields) > 0 {
				conflict = &NotificationTypeSeedConflict{ChangedAt: *now.OperatorChangedAt, ChangedByName: now.OperatorName, Fields: fields}
				return q.SetNotificationTypeSample(ctx, SetNotificationTypeSampleParams{Key: key, SampleVariables: want.SampleVariables})
			}
		}
		seeded, err = q.writeNotificationType(ctx, now, author, want)
		return err
	})
	if err == nil && conflict != nil {
		return seeded, conflict
	}
	return seeded, err
}

// seededInbox is the inbox text of the revision the Template seed last wrote
// or took over; nil when it had none, or is not recorded.
func (q *Queries) seededInbox(ctx context.Context, now NotificationTypeState) (*NotificationTypeInbox, error) {
	if now.SeededRevision == nil {
		return nil, nil
	}
	row, err := q.GetNotificationTypeRevision(ctx, GetNotificationTypeRevisionParams{Type: now.Key, Revision: *now.SeededRevision})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	snapshot, _, err := row.Read()
	return snapshot.Inbox, err
}

// EditNotificationType writes an operator's change of the type of the key:
// its channels and inbox text. revision must be the type's; otherwise the
// error is a *NotificationTypeRevisionConflict. A change that leaves the type
// as it is writes nothing.
func (s *Store) EditNotificationType(ctx context.Context, key string, author NotificationTypeAuthor, revision int, channels []string, inbox *NotificationTypeInbox) (NotificationTypeState, error) {
	author.Kind = NotificationTypeOperator
	var edited NotificationTypeState
	err := s.InTx(ctx, func(q *Queries) error {
		now, err := q.lockNotificationType(ctx, key)
		if err != nil {
			return err
		}
		if revision != now.Revision {
			return &NotificationTypeRevisionConflict{Revision: now.Revision}
		}
		want := now.Snapshot()
		want.DefaultChannels, want.Inbox = channels, inbox
		if now.Snapshot().equal(want) {
			edited = now
			return nil
		}
		edited, err = q.writeNotificationType(ctx, now, author, want)
		return err
	})
	return edited, err
}

func (q *Queries) lockNotificationType(ctx context.Context, key string) (NotificationTypeState, error) {
	row, err := q.LockNotificationType(ctx, key)
	if err != nil {
		return NotificationTypeState{}, err
	}
	return q.notificationTypeState(ctx, row)
}

// writeNotificationType writes a locked type's next revision.
func (q *Queries) writeNotificationType(ctx context.Context, now NotificationTypeState, author NotificationTypeAuthor, want NotificationTypeSnapshot) (NotificationTypeState, error) {
	// A type an image from before revisions wrote has no row for the revision
	// being written over: what it was is recorded, as the seed's.
	if err := q.recordNotificationType(ctx, now.Key, now.Revision, NotificationTypeAuthor{Kind: NotificationTypeSeed}, now.Snapshot()); err != nil {
		return now, err
	}
	if err := q.writeNotificationTypeInbox(ctx, now.Key, want.Inbox); err != nil {
		return now, err
	}
	operator := author.Kind == NotificationTypeOperator
	row, err := q.UpdateNotificationType(ctx, UpdateNotificationTypeParams{Key: now.Key, Category: want.Category, Required: want.Required,
		DefaultChannels: want.DefaultChannels, Lane: want.Lane, SampleVariables: want.SampleVariables, ByOperator: operator, AuthorSub: author.Sub})
	if err != nil {
		return now, err
	}
	if err := q.recordNotificationType(ctx, row.Key, row.Revision, author, want); err != nil {
		return now, err
	}
	written := NotificationTypeState{NotificationType: row, Inbox: want.Inbox}
	if operator {
		written.OperatorName = author.Name
	}
	return written, nil
}

func (q *Queries) writeNotificationTypeInbox(ctx context.Context, key string, inbox *NotificationTypeInbox) error {
	if inbox == nil {
		return q.DeleteNotificationVariant(ctx, DeleteNotificationVariantParams{Type: key, Channel: inboxChannel})
	}
	_, err := q.UpsertNotificationVariant(ctx, UpsertNotificationVariantParams{
		Type: key, Channel: inboxChannel, Title: inbox.Title, Summary: inbox.Summary, Link: inbox.Link,
	})
	return err
}

func (q *Queries) recordNotificationType(ctx context.Context, key string, revision int, author NotificationTypeAuthor, snapshot NotificationTypeSnapshot) error {
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	return q.InsertNotificationTypeRevision(ctx, InsertNotificationTypeRevisionParams{Type: key, Revision: revision,
		AuthorKind: author.Kind, AuthorSub: author.Sub, AuthorName: author.Name, Snapshot: raw})
}

// Read is the revision's snapshot and author.
func (r NotificationTypeRevision) Read() (NotificationTypeSnapshot, NotificationTypeAuthor, error) {
	var snapshot NotificationTypeSnapshot
	if err := json.Unmarshal(r.Snapshot, &snapshot); err != nil {
		return snapshot, NotificationTypeAuthor{}, fmt.Errorf("revision %d of %s: %w", r.Revision, r.Type, err)
	}
	return snapshot, NotificationTypeAuthor{Kind: r.AuthorKind, Sub: r.AuthorSub, Name: r.AuthorName}, nil
}
