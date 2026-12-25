package mailer_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
)

// With both SKYNOTIFY_TRACKING_OPERATOR and SKYNOTIFY_BULK_PREFERENCE on, a
// duyuru send to people named by address — one person, or a Forms source's
// respondents — gives each row the account Keycloak found, while core was asked
// by the address. Core's answer is the row's all the same: the link it goes out
// with, or its no. Whoever has no account gets SkyNotify's own link as before.
func TestATrackedAnnouncementByAddressObeysCore(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	core := preferenceCore()
	core.accounts["baris@example.com"] = barisSub.String()
	m := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn,
		mailer.WithSendLanes(mailer.SendLanes{Purpose: true}),
		mailer.WithPreferenceGate(mailer.PreferenceGate{On: true, Core: core, Links: skynotifyLinks(t)}),
		operatorTracking(tracking.ModeOn, coreSays(), &fakeAccounts{accounts: map[string]uuid.UUID{
			"uye@example.com": ayseSub, "baris@example.com": barisSub}}))
	mailer.PrepareTurns(m, 20)
	mailer.SetPreferenceTiming(m, time.Minute, 2*time.Second, 30*time.Second, 0, nil)
	ctx, purpose := context.Background(), duyuruSend(true)
	addresses := []string{"uye@example.com", "baris@example.com", "misafir@example.com"}

	sends := map[string]map[string]uuid.UUID{"one person": {}, "respondents": {}}
	for _, address := range addresses {
		arg := personTo(initialTemplate, address, "Uye", `{"code":"123456"}`)
		arg.Purpose, arg.Category, arg.CommercialContentAbsent = purpose.Purpose, purpose.Category, purpose.CommercialContentAbsent
		task, err := m.EnqueueTrackedSingle(ctx, arg, nil)
		if err != nil {
			t.Fatal(err)
		}
		sends["one person"][address] = task
	}
	respondents := make([]mailer.RecipientInfo, len(addresses))
	for i, address := range addresses {
		respondents[i] = mailer.RecipientInfo{FullName: "Uye", Email: address}
	}
	task, err := m.EnqueueWithRecipients(ctx, mailer.EnqueueWithRecipientsParams{
		SentBy: laneSender, TemplateID: initialTemplate, BodyVariables: []byte(`{"code":"123456"}`), Recipients: respondents,
		Purpose: purpose, Tracking: true, Preferences: m.ResolvePeopleTracking(ctx, respondents),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range addresses {
		sends["respondents"][address] = task
	}

	for name, tasks := range sends {
		if link := storedLink(t, db, tasks["uye@example.com"], "uye@example.com"); link != personLink(ayseSub.String()) {
			t.Errorf("%s: link %q, want the person's", name, link)
		}
		if storedLink(t, db, tasks["misafir@example.com"], "misafir@example.com") == "" {
			t.Errorf("%s: no link for who has no account", name)
		}
		if got := rowTo(t, db, tasks["baris@example.com"], "baris@example.com"); got.status != "failed" || got.error != "preference: opted_out" || got.attempts != 0 {
			t.Errorf("%s: who turned it off: %+v", name, got)
		}
	}
	if taken := preferenceTurn(t, m); len(taken) != 4 {
		t.Errorf("sent %d, want the four that may be", len(taken))
	}
	for name, tasks := range sends {
		if got := rowTo(t, db, tasks["uye@example.com"], "uye@example.com"); got.status == "failed" {
			t.Errorf("%s: the member's mail did not go: %+v", name, got)
		}
	}
}
