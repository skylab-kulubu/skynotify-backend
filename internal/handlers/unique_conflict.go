package handlers

import "github.com/skylab-kulubu/skynotify-backend/internal/apperrors"

// uniqueConflicts is what a write breaking a unique constraint means to the
// caller, for the constraints a request can break. The others guard races and
// SkyNotify's own bookkeeping.
var uniqueConflicts = map[string]*apperrors.AppError{
	"templates_key_key": errTemplateKeyTaken,
}

// UniqueConflict is the answer to a unique violation (SQLSTATE 23505) of
// constraint: its own code where the caller can act on it, else
// server.conflict. The constraint is never named to the caller.
func UniqueConflict(constraint string) *apperrors.AppError {
	if known, ok := uniqueConflicts[constraint]; ok {
		return known
	}
	return apperrors.ErrConflict
}
