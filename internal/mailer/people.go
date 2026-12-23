package mailer

import (
	"context"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// SendsHook is SendHook for several sends written together: it runs in their
// transaction, after all of them, with their ids in order. An error rolls all
// of them back.
type SendsHook func(ctx context.Context, q *database.Queries, ids []uuid.UUID) error

func (m *mailerImpl) EnqueuePeople(ctx context.Context, sends []database.CreateSingleMailTaskParams, bulk bool, hook SendsHook) ([]uuid.UUID, error) {
	if len(sends) == 0 {
		return nil, nil
	}
	priority := PrioritySystem
	var preferences *TrackingPreferences
	var verdicts *PreferenceVerdicts
	if bulk {
		// Keycloak and core are asked before the transaction begins, once for
		// all of them: it is one mail.
		priority = PriorityBulk
		people := make([]RecipientInfo, len(sends))
		for i, send := range sends {
			people[i] = RecipientInfo{FullName: send.RecipientFullName, Email: send.RecipientEmail}
		}
		first := sends[0]
		if first.TrackingRequested && first.TemplateID != nil {
			preferences = m.ResolvePeopleTracking(ctx, *first.TemplateID, people)
		}
		var err error
		if verdicts, err = m.ResolvePreferences(ctx, SendPurpose{Purpose: first.Purpose, Category: first.Category}, people); err != nil {
			return nil, err
		}
	}
	ids := make([]uuid.UUID, len(sends))
	queued := false
	err := m.db.InTx(ctx, func(q *database.Queries) error {
		queue := m.queueOf(q, priority, verdicts)
		for i, send := range sends {
			id, result, err := queue.enqueueSingle(ctx, send, preferences, false)
			if err != nil {
				return err
			}
			ids[i], queued = id, queued || result.queued
		}
		if hook == nil {
			return nil
		}
		return hook(ctx, q, ids)
	})
	if err != nil {
		return nil, err
	}
	m.wakeIf(queued)
	return ids, nil
}

func (m *mailerImpl) SchedulePeople(ctx context.Context, sends []ScheduleParams, hook SendsHook) ([]Scheduled, error) {
	scheduled := make([]Scheduled, len(sends))
	err := m.db.InTx(ctx, func(q *database.Queries) error {
		ids := make([]uuid.UUID, len(sends))
		for i, send := range sends {
			var err error
			if scheduled[i], err = m.schedule(ctx, q, send); err != nil {
				return err
			}
			ids[i] = scheduled[i].ID
		}
		if hook == nil {
			return nil
		}
		return hook(ctx, q, ids)
	})
	if err != nil {
		return nil, err
	}
	return scheduled, nil
}
