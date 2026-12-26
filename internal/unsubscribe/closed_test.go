package unsubscribe

import (
	"testing"
	"time"

	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

func TestPeopleWhoClosed(t *testing.T) {
	const ayse, deniz = "1a000000-0000-4000-8000-00000000000a", "1a000000-0000-4000-8000-00000000000d"
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	closed := []database.ListClosedAddressesRow{
		{Address: "ayse@example.com", CreatedAt: at.Add(-time.Hour)},
		{Address: "ayse@okul.example", CreatedAt: at},
		{Address: "iki@example.com", CreatedAt: at},
		{Address: "misafir@example.com", CreatedAt: at},
	}
	holders := map[string]string{"ayse@example.com": "1A000000-0000-4000-8000-00000000000A", "ayse@okul.example": ayse, "iki@example.com": "", "misafir@example.com": ""}
	holder := func(address string) (string, bool) { sub, known := holders[address]; return sub, known }

	people := PeopleWhoClosed(closed, holder)
	if people.Unknown || !people.LastClosed(ayse).Equal(at) {
		t.Errorf("Ayşe: %+v, want her later closure %s", people, at)
	}
	for turnedOn, want := range map[time.Time]bool{{}: true, at.Add(-time.Minute): true, at: true, at.Add(time.Minute): false} {
		if got := people.Closed(ayse, turnedOn); got != want {
			t.Errorf("turned on at %s: closed %v", turnedOn, got)
		}
	}
	for _, sub := range []string{deniz, ""} {
		if people.Closed(sub, time.Time{}) {
			t.Errorf("%q is closed", sub)
		}
	}

	delete(holders, "ayse@okul.example")
	if people = PeopleWhoClosed(closed, holder); !people.Unknown || !people.Closed(ayse, time.Time{}) || people.Closed(ayse, at) {
		t.Errorf("one address not known: %+v", people)
	}
	if none := (People{}); none.Closed(ayse, time.Time{}) {
		t.Error("the zero value closes somebody")
	}
}
