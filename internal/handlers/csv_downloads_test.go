package handlers

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/Nerzal/gocloak/v13"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/keycloak"
)

// One file at a time to a person and two in all; a place given back twice is
// given back once, and frees no one else's.
func TestCSVPlaces(t *testing.T) {
	first, ok := takeCSVPlace("ayse")
	if !ok {
		t.Fatal("no place for the first download")
	}
	defer first()
	if _, ok := takeCSVPlace("ayse"); ok {
		t.Error("a second download at once by one person")
	}
	second, ok := takeCSVPlace("ali")
	if !ok {
		t.Fatal("no place for a second person")
	}
	defer second()
	if _, ok := takeCSVPlace("ece"); ok {
		t.Error("a third download at once")
	}
	first()
	third, ok := takeCSVPlace("ayse")
	if !ok {
		t.Fatal("no place after one was given back")
	}
	defer third()
	first()
	if _, ok := takeCSVPlace("ece"); ok {
		t.Error("giving a place back twice freed another's")
	}
}

// Past its limit a download is refused with when to come back, before
// anything is read or recorded (it has no database here).
func TestACSVDownloadPastTheLimitIsRefused(t *testing.T) {
	free, ok := takeCSVPlace("ayse")
	if !ok {
		t.Fatal("no place")
	}
	defer free()
	app := fiber.New()
	app.Get("/", func(c fiber.Ctx) error {
		c.Locals("user_id", "ayse")
		if err := sendCSV(c, nil, csvDownload{kind: csvSends}); !errors.Is(err, errCSVDownloadLimit) {
			t.Errorf("sendCSV = %v, want errCSVDownloadLimit", err)
		}
		return c.SendStatus(errCSVDownloadLimit.Status)
	})
	response, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != fiber.StatusTooManyRequests || response.Header.Get(fiber.HeaderRetryAfter) == "" {
		t.Errorf("status %d, Retry-After %q", response.StatusCode, response.Header.Get(fiber.HeaderRetryAfter))
	}
}

// slowKeycloak answers for the group named, and for any other not before the
// caller gives up.
type slowKeycloak struct {
	keycloak.Client
	named string
	asked []string
}

func (k *slowKeycloak) GetGroup(ctx context.Context, id string) (*gocloak.Group, error) {
	k.asked = append(k.asked, id)
	if id != k.named {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	name := "Yönetim"
	return &gocloak.Group{Name: &name}, nil
}

// A group a page had no time to ask is asked with the next one, one already
// asked is not, and one without a name says so.
func TestAGroupNotAskedIsAskedWithTheNextPage(t *testing.T) {
	slow, named := uuid.New(), uuid.New()
	kc := &slowKeycloak{named: named.String()}
	h := &mailHandlerImpl{kc: kc}
	sends := []database.ListMailTaskSendsRow{{MailListID: &slow}, {MailListID: &named}}
	names := map[uuid.UUID]*string{}
	h.addGroupNames(context.Background(), names, sends)
	if _, looked := names[named]; looked || len(kc.asked) != 1 {
		t.Fatalf("names %v after asking %v: the second group was not asked", names, kc.asked)
	}
	h.addGroupNames(context.Background(), names, sends)
	if len(kc.asked) != 2 || textOf(names[named]) != "Yönetim" {
		t.Fatalf("names %v after asking %v, want the second group named", names, kc.asked)
	}
	for i, want := range []string{"Adı alınamadı", "Yönetim"} {
		if got := audienceName(SendReportItem{Recipients: 3, Audience: sendAudience(sends[i], names)}); got != want {
			t.Errorf("group %d is %q, want %q", i, got, want)
		}
	}
}
