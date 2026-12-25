package database

import (
	"context"
	"errors"
)

// DevicesPerPerson is how many devices a person has at most: the longest
// unseen goes when one more is registered.
const DevicesPerPerson = 10

// ErrPersonBlocked says the person's account was blocked while their device
// was being written; nothing of theirs is kept.
var ErrPersonBlocked = errors.New("the person's account is blocked")

// RegisterDevice writes or refreshes a person's device. The id and the token
// are one person's from then on: whoever else had either loses it.
func (s *Store) RegisterDevice(ctx context.Context, device UpsertDeviceRegistrationParams) (DeviceRegistration, error) {
	var row DeviceRegistration
	err := s.InTx(ctx, func(q *Queries) error {
		if err := q.LockDeviceRegistration(ctx, LockDeviceRegistrationParams{ID: device.ID, UserID: device.UserID, App: device.App, Token: device.Token}); err != nil {
			return err
		}
		if err := q.DeleteReplacedDevices(ctx, DeleteReplacedDevicesParams{App: device.App, Token: device.Token, ID: device.ID, UserID: device.UserID}); err != nil {
			return err
		}
		var err error
		if row, err = q.UpsertDeviceRegistration(ctx, device); err != nil {
			return err
		}
		return q.DeleteDevicesOverLimit(ctx, DeleteDevicesOverLimitParams{UserID: device.UserID, Written: device.ID, OtherDevices: DevicesPerPerson - 1})
	})
	if err != nil {
		return DeviceRegistration{}, err
	}
	// The gate let the request in before the block was recorded, and the
	// block is recorded before anything is erased: so a row the erasure did
	// not see is seen here, after its commit.
	blocked, err := s.DeleteDevicesOfBlockedPerson(ctx, device.UserID)
	if err != nil {
		return DeviceRegistration{}, err
	}
	if blocked > 0 {
		return DeviceRegistration{}, ErrPersonBlocked
	}
	return row, nil
}
