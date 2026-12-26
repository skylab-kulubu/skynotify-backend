package unsubscribe

import (
	"strings"
	"time"

	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// Closed says whether an address that left a stream at at is still closed to a
// send whose category its person last turned on themselves at turnedOnAt (zero:
// never, not known, or an address without an account). The later of the two is
// their last word. Every send of the stream decides by it; a bounce is another
// record and is not asked here.
func Closed(at, turnedOnAt time.Time) bool { return !turnedOnAt.After(at) }

// People are the accounts whose person closed the duyuru stream
// (PeopleWhoClosed). The zero value is nobody.
type People struct {
	last map[string]time.Time
	// Unknown: nobody has said yet whose one of the closed addresses is, so an
	// account Closed calls open may not be.
	Unknown bool
}

// PeopleWhoClosed is who closed the stream: a person closes it, not an address,
// so each of closed (ListClosedAddresses) closes it to whoever's verified
// address it is now, whatever mail it was closed from and whether they had an
// account then. holder says whose an address is, as core has it: "" is
// nobody's, or two accounts' and so nobody's; known false is not asked yet.
// Every send of the stream and the Account Center (GetNewsAddressClosure) go by
// it.
func PeopleWhoClosed(closed []database.ListClosedAddressesRow, holder func(address string) (sub string, known bool)) People {
	people := People{last: map[string]time.Time{}}
	for _, closure := range closed {
		sub, known := holder(closure.Address)
		if !known {
			people.Unknown = true
			continue
		}
		if sub = strings.ToLower(sub); sub != "" && closure.CreatedAt.After(people.last[sub]) {
			people.last[sub] = closure.CreatedAt
		}
	}
	return people
}

// LastClosed is when the person of the account sub last closed the stream; zero
// when they did not, and for no account.
func (p People) LastClosed(sub string) time.Time { return p.last[strings.ToLower(sub)] }

// Closed says whether the stream is closed to the person of the account sub,
// who last turned the send's category on themselves at turnedOnAt.
func (p People) Closed(sub string, turnedOnAt time.Time) bool {
	at := p.LastClosed(sub)
	return !at.IsZero() && Closed(at, turnedOnAt)
}
