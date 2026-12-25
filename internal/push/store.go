package push

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// A lease outlives its database operation. No transaction or connection is
// kept while the worker obtains credentials or waits for FCM.
type deliveryQueue struct {
	db *database.Store
}

var _ deliveryStore = deliveryQueue{}

func (s deliveryQueue) Claim(ctx context.Context, mode Mode) (lease, bool, error) {
	if !mode.Writes() {
		return lease{}, false, nil
	}
	row, err := s.db.ClaimPushDelivery(ctx, string(mode))
	if errors.Is(err, pgx.ErrNoRows) {
		return lease{}, false, nil
	}
	if err != nil {
		return lease{}, false, errDeliveryStore
	}
	return lease{ID: row.ID, Attempts: row.Attempts, Mode: Mode(row.DeliveryMode), LeaseUntil: row.LeaseUntil}, true, nil
}

func (s deliveryQueue) Prepare(ctx context.Context, l lease, mode Mode) (preparedDelivery, bool, error) {
	if mode != l.Mode || !mode.Writes() {
		return preparedDelivery{}, false, nil
	}
	var delivery preparedDelivery
	var ready bool
	err := s.db.InTx(ctx, func(q *database.Queries) error {
		r, err := q.PreparePushDelivery(ctx, database.PreparePushDeliveryParams{
			ID: l.ID, Attempts: l.Attempts, LeaseUntil: l.LeaseUntil, DeliveryMode: string(mode),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if r.Refusal != "" {
			outcome := deliveryResult{Status: "failed", ErrorCode: r.Refusal}
			if r.Refusal == "expired" {
				outcome = deliveryResult{Status: "expired"}
			}
			delivery.refusalStatus, err = finishDelivery(ctx, q, l, outcome)
			return err
		}
		delivery = preparedDelivery{
			UserID: r.UserID, DeviceID: r.DeviceID, LastSeenAt: r.LastSeenAt,
			SourceKind: r.SourceKind, SourceRef: r.SourceRef, Fresh: r.Fresh,
			Input: fcmInput{
				Platform: r.Platform, TokenKind: r.TokenKind, Target: r.Token,
				NotificationID: r.NotificationID.String(), InboxID: r.InboxID, Type: r.NotificationType,
				Title: r.Title, Body: r.Body, Link: r.Link, ExpiresAt: r.ExpiresAt,
			},
		}
		if r.Platform == "ios" {
			delivery.Input.Unseen = &r.Unseen
		}
		ready = true
		return nil
	})
	if err != nil {
		return preparedDelivery{}, false, errDeliveryStore
	}
	return delivery, ready, nil
}

func (s deliveryQueue) Waiting(ctx context.Context, mode Mode, kind string, limit int) ([]uuid.UUID, error) {
	people, err := s.db.ListWaitingPushPeople(ctx, database.ListWaitingPushPeopleParams{
		DeliveryMode: string(mode), NotificationType: kind, MaxPeople: limit,
	})
	if err != nil {
		return nil, errDeliveryStore
	}
	return people, nil
}

func finishParams(l lease, r deliveryResult) database.FinishPushDeliveryParams {
	return database.FinishPushDeliveryParams{
		ID: l.ID, Attempts: l.Attempts, LeaseUntil: l.LeaseUntil, DeliveryMode: string(l.Mode),
		Status: r.Status, ErrorCode: r.ErrorCode, NextAttemptAt: r.NextAttemptAt,
	}
}

func finishDelivery(ctx context.Context, q *database.Queries, l lease, r deliveryResult) (string, error) {
	status, err := q.FinishPushDelivery(ctx, finishParams(l, r))
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", errDeliveryStore
	}
	return status, nil
}

func (s deliveryQueue) Finish(ctx context.Context, l lease, r deliveryResult) (string, error) {
	if !l.Mode.Writes() || r.Status == "sent" && l.Mode != On || r.Status == "validated" && l.Mode != Validate {
		return "", nil
	}
	if r.Status == "pending" && r.NextAttemptAt.IsZero() {
		return "", nil
	}
	d := r.Unregistered
	if d == nil {
		return finishDelivery(ctx, s.db.Queries, l, r)
	}
	if l.Mode != On || r.Status != "failed" || r.ErrorCode != "unregistered" {
		return "", nil
	}
	var status string
	err := s.db.InTx(ctx, func(q *database.Queries) error {
		n, err := q.DeleteUnregisteredPushDevice(ctx, database.DeleteUnregisteredPushDeviceParams{
			ID: l.ID, Attempts: l.Attempts, LeaseUntil: l.LeaseUntil,
			DeviceID: d.DeviceID, UserID: d.UserID, LastSeenAt: d.LastSeenAt,
			Platform: d.Platform, TokenKind: d.TokenKind, Token: d.Token,
		})
		if err != nil {
			return err
		}
		// If registration changed, keep it. Only a lease we still own may
		// record this attempt as failed. A lost lease does neither.
		if n == 0 {
			status, err = finishDelivery(ctx, q, l, r)
		} else {
			// The device removal cascades to this failed delivery.
			status = r.Status
		}
		return err
	})
	if err != nil {
		return "", errDeliveryStore
	}
	return status, nil
}
