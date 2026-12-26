package mailer

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
)

// The inbox channel of a send to a Forms source's respondents: they are known
// by address, and core says whose verified address each is. The item follows
// the mail: whom the contact consents hold gets none.

// ErrInboxAccountsUnavailable refuses a send whose inbox items' accounts core
// did not name.
var ErrInboxAccountsUnavailable = apperrors.New("send.inbox_accounts_unavailable",
	"core did not say whose accounts the respondents' addresses are, or who consented: nothing was sent. Try again in a moment.",
	http.StatusServiceUnavailable).WithRetryAfter(PreferenceRetryAfter)

var errCoreLeftOut = errors.New("core answered without an address it was asked about")

// InboxAccounts is what core said of the respondents before the send's
// transaction (ResolveInboxAccounts).
type InboxAccounts struct {
	byAddress map[string]inboxAccount
}

type inboxAccount struct {
	// sub is the one account whose verified address it is; uuid.Nil when core
	// names none, or two.
	sub uuid.UUID
	// refused is why the mail does not go to the address, by the contact
	// consents or the account's state; empty when it may.
	refused string
}

func (a *InboxAccounts) of(address string) inboxAccount {
	return a.byAddress[consent.NormalizeAddress(address)]
}

// People is how many people have an account.
func (a *InboxAccounts) People() int64 {
	people := map[uuid.UUID]bool{}
	for _, account := range a.byAddress {
		if account.sub != uuid.Nil {
			people[account.sub] = true
		}
	}
	return int64(len(people))
}

// ResolveInboxAccounts asks core whose addresses respondents' are, and decides
// by the dispatcher's own rule (consentNeedOf, decide, settlePersons) whom the
// contact consents hold.
func (m *mailerImpl) ResolveInboxAccounts(ctx context.Context, purpose SendPurpose, respondents []RecipientInfo) (*InboxAccounts, error) {
	rows := make([]gatedRow, len(respondents))
	for i, r := range respondents {
		rows[i] = gatedRow{id: uuid.New(), address: consent.NormalizeAddress(r.Email), respondent: true}
		if purpose.Category != nil {
			rows[i].sendCategory = *purpose.Category
		}
	}
	unavailable := func(err error) error {
		m.logger.Warn().Ctx(ctx).Err(err).Msg("Core did not name the accounts of a form's respondents: the send with an inbox channel is refused")
		return ErrInboxAccountsUnavailable
	}
	accounts, err := m.accountsNow(ctx, rows)
	if err != nil {
		return nil, unavailable(err)
	}
	var v verdict
	if m.consentNeedOf(consentFacts{toForm: true, purpose: purpose.Purpose, priority: PriorityBulk}) == consentAnnouncement {
		if v, err = m.consentsNow(ctx, nil, slices.Clone(rows)); err != nil {
			return nil, unavailable(err)
		}
		if len(v.waiting) > 0 {
			return nil, unavailable(nil)
		}
		if err := m.settlePersons(ctx, m.db.Queries, m.countConsents, &v); err != nil {
			return nil, err
		}
		// Asked at once: whose the closed addresses are, then whether those
		// people turned the category on since.
		for round := 0; len(v.waiting) > 0; round++ {
			if round == 2 {
				return nil, unavailable(nil)
			}
			if err := m.fetchNeeds(ctx, m.countConsents); err != nil {
				return nil, unavailable(err)
			}
			v.waiting = nil
			if err := m.settlePersons(ctx, m.db.Queries, m.countConsents, &v); err != nil {
				return nil, err
			}
		}
	}
	found := &InboxAccounts{byAddress: make(map[string]inboxAccount, len(rows))}
	for _, row := range rows {
		match := accounts[row.address]
		account := inboxAccount{refused: v.held[row.id]}
		if sub, err := uuid.Parse(match.Sub); err == nil {
			account.sub = sub
		}
		if match.Refused == consent.ReasonInactive {
			account.refused = preferenceErrorPrefix + consent.ReasonInactive
		}
		found.byAddress[row.address] = account
	}
	return found, nil
}

// accountsNow is whose rows' addresses are, core asked at once for what the
// counts' cache does not know.
func (m *mailerImpl) accountsNow(ctx context.Context, rows []gatedRow) (map[string]consent.Match, error) {
	cache := m.countConsents
	found := make(map[string]consent.Match, len(rows))
	missing := map[string]bool{}
	cache.mu.Lock()
	for _, row := range rows {
		if account, known := cache.accountOf(row); known {
			found[row.address] = account.Match
		} else {
			missing[row.address] = true
		}
	}
	cache.mu.Unlock()
	if len(missing) == 0 {
		return found, nil
	}
	if err := m.fetchInto(ctx, cache, consentNeeds{addresses: map[string]map[string]bool{clubAnnouncements: missing}}); err != nil {
		return nil, err
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for address := range missing {
		account, known := cache.accounts[verdictKey(clubAnnouncements, address)]
		if !known {
			return nil, errCoreLeftOut
		}
		found[address] = account.Match
	}
	return found, nil
}
