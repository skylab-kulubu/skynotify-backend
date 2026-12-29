package push

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

var sampleNow = time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)

func sampleInput() fcmInput {
	return fcmInput{
		Platform: "android", TokenKind: "fid", Target: "sample-device",
		Type: "event.updated", NotificationID: "sample-notification", InboxID: "sample-inbox",
		Title: "Örnek", Body: "Çizim 🎨", Link: "/sample",
		ExpiresAt: sampleNow.Add(time.Minute),
	}
}

func checkPayload(t *testing.T, mode Mode, in fcmInput, expected string) {
	t.Helper()
	body, err := fcmPayload(mode, in, sampleNow)
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if json.Unmarshal(body, &got) != nil || json.Unmarshal([]byte(expected), &want) != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("unexpected FCM request")
	}
}

func TestFCMPayload(t *testing.T) {
	in := sampleInput()
	checkPayload(t, Validate, in, `{
		"validate_only":true, "message":{
			"fid":"sample-device",
			"notification":{"title":"Örnek","body":"Çizim 🎨"},
			"data":{"type":"event.updated","inbox_id":"sample-inbox","link":"/sample"},
			"android":{"ttl":"60s","notification":{"channel_id":"event_updates","tag":"sample-notification"}}
		}
	}`)
	unseen := 0
	in.Platform, in.TokenKind, in.Link = "ios", "fcm_token", ""
	in.EventID, in.Unseen = "sample-event", &unseen
	checkPayload(t, On, in, `{"message":{
		"token":"sample-device",
		"notification":{"title":"Örnek","body":"Çizim 🎨"},
		"data":{"type":"event.updated","inbox_id":"sample-inbox"},
		"apns":{"headers":{"apns-collapse-id":"sample-notification","apns-expiration":"1796126460"},
			"payload":{"aps":{"thread-id":"sample-event","badge":0,
				"alert":{"title":"Örnek","body":"Çizim 🎨"}}}}
	}}`)
	unseen = 3
	body, err := fcmPayload(Validate, in, sampleNow)
	if err != nil || !strings.Contains(string(body), `"badge":3`) {
		t.Fatal("missing current badge")
	}
}

const sampleTitle = "GECEKODU 2026: Atölye 15 dakika geç başlayacak"

func sampleMessage() fcmInput {
	in := sampleInput()
	in.Type = "event.message"
	in.NotificationID = "11111111-1111-4111-8111-111111111111"
	in.InboxID = "22222222-2222-4222-8222-222222222222"
	in.Title, in.Body, in.Link = sampleTitle, "", ""
	return in
}

func TestFCMEventMessage(t *testing.T) {
	// Check the queued title and preview on both platforms. The APNs override
	// must match, and only the inbox item may be used to open the message.
	prefix := strings.Repeat("ğ", 238) + "🎨"
	turkishTitle := strings.Repeat("İ", 118) + ": " + strings.Repeat("ş", 80)
	emojiTitle := strings.Repeat("🌿", 118) + ": " + strings.Repeat("🎨", 80)
	emojiBody := strings.Repeat("🚀", 240)
	for _, tc := range []struct {
		name, title, body, link, event, preview string
	}{
		{"legacy without body", "Yeni bir etkinlik mesajın var", "", "/events/example", "example", ""},
		{"message", sampleTitle, "Giriş değişti 🎨", "", "", "Giriş değişti 🎨"},
		{"multiline", "Örnek Atölye: Kişisel başlık", "İlk satır\n\"Çıkış\" 🌿", "/events/example", "example", "İlk satır\n\"Çıkış\" 🌿"},
		{"ticket", sampleTitle, "Salon değişti", "/tickets/TEST-000", "private-name", "Salon değişti"},
		{"arbitrary", sampleTitle, "Serbest metin", "https://example.invalid/private", "private-event", "Serbest metin"},
		{"Turkish boundary", turkishTitle, prefix + "ş", "", "", prefix + "ş"},
		{"four-byte boundary", emojiTitle, emojiBody, "", "", emojiBody},
		{"long", sampleTitle, prefix + "şı", "", "", prefix + "…"},
		{"trim space before ellipsis", sampleTitle, strings.Repeat("ç", 238) + " ab", "", "", strings.Repeat("ç", 238) + "…"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := sampleMessage()
			in.Title, in.Body, in.Link, in.EventID = tc.title, tc.body, tc.link, tc.event
			text := map[string]string{"title": tc.title}
			if tc.preview != "" {
				text["body"] = tc.preview
			}
			alert, err := json.Marshal(text)
			if err != nil {
				t.Fatal(err)
			}
			checkPayload(t, On, in, `{"message":{
				"fid":"sample-device",
				"notification":`+string(alert)+`,
				"data":{"type":"event.message","inbox_id":"22222222-2222-4222-8222-222222222222"},
				"android":{"ttl":"60s","notification":{
					"channel_id":"event_messages","tag":"11111111-1111-4111-8111-111111111111"}}
			}}`)
			in.Platform, in.TokenKind, in.Unseen = "ios", "fcm_token", new(int)
			checkPayload(t, On, in, `{"message":{
				"token":"sample-device",
				"notification":`+string(alert)+`,
				"data":{"type":"event.message","inbox_id":"22222222-2222-4222-8222-222222222222"},
				"apns":{"headers":{"apns-collapse-id":"11111111-1111-4111-8111-111111111111","apns-expiration":"1796126460"},
					"payload":{"aps":{"thread-id":"event_messages","badge":0,
						"alert":`+string(alert)+`}}}
			}}`)
		})
	}
}

// Older queue rows can still carry whitespace around the inbox text. It
// never reaches the phone, and never precedes the ellipsis of a preview.
func TestFCMTrimsInboxText(t *testing.T) {
	in := sampleInput()
	in.Title, in.Body = " \tÖrnek\n", "\u00a0Çizim 🎨\u3000\n"
	checkPayload(t, On, in, `{"message":{
		"fid":"sample-device",
		"notification":{"title":"Örnek","body":"Çizim 🎨"},
		"data":{"type":"event.updated","inbox_id":"sample-inbox","link":"/sample"},
		"android":{"ttl":"60s","notification":{"channel_id":"event_updates","tag":"sample-notification"}}
	}}`)
	long := strings.Repeat("ç", 238)
	for _, tc := range []struct{ name, title, body, preview string }{
		{"around", "\n" + sampleTitle + " ", "  Salon 2\n", "Salon 2"},
		{"only spaces", sampleTitle, " \n\u2003", ""},
		{"newline before the cut", sampleTitle, "\n " + long + "\nab ", long + "…"},
		{"wide space before the cut", sampleTitle, long + "\u2003\u00a0ab", long + "…"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := sampleMessage()
			in.Title, in.Body = tc.title, tc.body
			text := map[string]string{"title": sampleTitle}
			if tc.preview != "" {
				text["body"] = tc.preview
			}
			alert, err := json.Marshal(text)
			if err != nil {
				t.Fatal(err)
			}
			checkPayload(t, On, in, `{"message":{
				"fid":"sample-device",
				"notification":`+string(alert)+`,
				"data":{"type":"event.message","inbox_id":"22222222-2222-4222-8222-222222222222"},
				"android":{"ttl":"60s","notification":{
					"channel_id":"event_messages","tag":"11111111-1111-4111-8111-111111111111"}}
			}}`)
		})
	}
}

func TestFCMEventMessageRejectsInvalidInput(t *testing.T) {
	for name, change := range map[string]func(*fcmInput){
		"empty title":               func(i *fcmInput) { i.Title = "" },
		"blank title":               func(i *fcmInput) { i.Title = " \t\n" },
		"invalid title UTF-8":       func(i *fcmInput) { i.Title += "\xff" },
		"title over 200 characters": func(i *fcmInput) { i.Title = strings.Repeat("ş", 201) },
		"missing inbox item":        func(i *fcmInput) { i.InboxID = "" },
		"nil inbox ID":              func(i *fcmInput) { i.InboxID = "00000000-0000-0000-0000-000000000000" },
		"arbitrary target":          func(i *fcmInput) { i.InboxID = "/events/example" },
		"noncanonical target":       func(i *fcmInput) { i.InboxID = "urn:uuid:" + i.InboxID },
		"missing notification":      func(i *fcmInput) { i.NotificationID = "" },
		"arbitrary tag":             func(i *fcmInput) { i.NotificationID = "TEST-000" },
		"unknown message type":      func(i *fcmInput) { i.Type = "event.message.extra" },
		"invalid preview UTF-8":     func(i *fcmInput) { i.Body = strings.Repeat("ş", 240) + "\xff" },
	} {
		for _, platform := range []string{"ios", "android"} {
			in := sampleMessage()
			in.Platform, in.EventID, in.Unseen = platform, "sample-event", new(int)
			change(&in)
			if body, err := fcmPayload(On, in, sampleNow); body != nil || !errors.Is(err, errFCMInput) {
				t.Errorf("%s: %s accepted", platform, name)
			}
		}
	}
}

func TestFCMChannels(t *testing.T) {
	for channel, types := range map[string][]string{
		"event_updates": {
			"event.ticket-created", "event.ticket-cancelled", "event.waitlist-promoted", "event.updated",
			"event.changed", "core.event-cancelled", "core.event-reinstated", "event.door-staff-added",
			"core.event-co-organizer-added", "core.event-co-organizer-removed",
			"core.certificate", "core.award-certificate", "core.certificate-revoked", "competition.entry-added", "competition.entry-removed",
		},
		"event_reminders":    {"event.reminder", "core.feedback-request", "core.feedback-reminder"},
		"account_membership": {"club.team-membership", "club.role-membership", "club.group-membership", "club.app-role", "club.management-term"},
		"account_security":   {"account.security-alert"},
		"team_tasks":         {"team.task.assigned", "team.task.returned", "team.task.reviewed", "team.task.due-soon", "team.task.changed"},
	} {
		for _, typ := range types {
			in := sampleInput()
			in.Type = typ
			body, err := fcmPayload(On, in, sampleNow)
			if err != nil || !strings.Contains(string(body), `"channel_id":"`+channel+`"`) {
				t.Errorf("%s: wrong channel", typ)
			}
		}
	}
}

func TestFCMRejectsIncompleteOrUnsupportedInput(t *testing.T) {
	good := sampleInput()
	if body, err := fcmPayload(On, good, time.Time{}); body != nil || !errors.Is(err, errFCMInput) {
		t.Fatal("missing current time must be rejected")
	}
	for _, mode := range []Mode{"", Off, "other"} {
		if body, err := fcmPayload(mode, good, sampleNow); body != nil || err == nil {
			t.Fatal("disabled or unknown mode created a payload")
		}
	}
	negative, zero := -1, 0
	for name, change := range map[string]func(*fcmInput){
		"missing expiry": func(i *fcmInput) { i.ExpiresAt = time.Time{} },
		"platform":       func(i *fcmInput) { i.Platform = "" },
		"kind":           func(i *fcmInput) { i.TokenKind = "token" },
		"target":         func(i *fcmInput) { i.Target = "" },
		"invalid target": func(i *fcmInput) { i.Target += "\n" },
		"notification":   func(i *fcmInput) { i.NotificationID = "" },
		"inbox":          func(i *fcmInput) { i.InboxID = "" },
		"title":          func(i *fcmInput) { i.Title = " " },
		"invalid UTF-8":  func(i *fcmInput) { i.Body += "\xff" },
		"unknown":        func(i *fcmInput) { i.Type = "event.other" },
		"missing badge":  func(i *fcmInput) { i.Platform, i.EventID = "ios", "sample-event" },
		"negative badge": func(i *fcmInput) { i.Platform, i.EventID, i.Unseen = "ios", "sample-event", &negative },
		"missing event":  func(i *fcmInput) { i.Platform, i.Unseen = "ios", &zero },
	} {
		in := good
		change(&in)
		if body, err := fcmPayload(On, in, sampleNow); body != nil || !errors.Is(err, errFCMInput) {
			t.Errorf("%s: expected fixed input error", name)
		}
	}
}

func TestFCMExpiry(t *testing.T) {
	in := sampleInput()
	for _, now := range []time.Time{in.ExpiresAt, in.ExpiresAt.Add(time.Nanosecond)} {
		if body, err := fcmPayload(On, in, now); body != nil || !errors.Is(err, errFCMExpired) {
			t.Fatal("expired delivery produced a payload")
		}
	}
	for _, tc := range []struct {
		left            time.Duration
		ttl, expiration string
	}{
		{time.Second - time.Nanosecond, "0s", "0"},
		{time.Second, "1s", "1796126401"},
		{2*time.Second - time.Nanosecond, "1s", "1796126401"},
		{72 * time.Hour, "259200s", "1796385600"},
		{73 * time.Hour, "259200s", "1796385600"},
	} {
		in := sampleInput()
		in.ExpiresAt = sampleNow.Add(tc.left)
		android, err := fcmPayload(On, in, sampleNow)
		if err != nil || !strings.Contains(string(android), `"ttl":"`+tc.ttl+`"`) {
			t.Errorf("wrong Android TTL for %s", tc.left)
		}
		in.Platform, in.EventID, in.Unseen = "ios", "sample-event", new(int)
		ios, err := fcmPayload(On, in, sampleNow)
		if err != nil || !strings.Contains(string(ios), `"apns-expiration":"`+tc.expiration+`"`) {
			t.Errorf("wrong APNs expiry for %s", tc.left)
		}
	}
}

func TestFCMRetryKeepsDeadlineAndNotificationID(t *testing.T) {
	for _, android := range []fcmInput{sampleInput(), sampleMessage()} {
		android.Body = "Salon değişti 🌿"
		checkRetry(t, android)
	}
}

func checkRetry(t *testing.T, android fcmInput) {
	t.Helper()
	ios := android
	ios.Platform, ios.EventID, ios.Unseen = "ios", "sample-event", new(int)
	for _, attempt := range []struct {
		now time.Time
		ttl string
	}{
		{sampleNow, "60s"},
		{sampleNow.Add(17 * time.Second), "43s"},
	} {
		body, err := fcmPayload(On, android, attempt.now)
		if err != nil || !strings.Contains(string(body), `"ttl":"`+attempt.ttl+`"`) ||
			!strings.Contains(string(body), `"tag":"`+android.NotificationID+`"`) {
			t.Fatal("Android retry must preserve the tag and use the remaining TTL")
		}
		body, err = fcmPayload(On, ios, attempt.now)
		if err != nil || !strings.Contains(string(body), `"apns-expiration":"1796126460"`) ||
			!strings.Contains(string(body), `"apns-collapse-id":"`+ios.NotificationID+`"`) {
			t.Fatal("APNs retry must preserve both expiry and collapse ID")
		}
	}
}

func TestFCMPayloadSizeInBytes(t *testing.T) {
	message := sampleMessage()
	message.Title = strings.Repeat("🌿", 118) + ": " + strings.Repeat("🎨", 80)
	for _, platform := range []string{"android", "ios"} {
		for _, in := range []fcmInput{sampleInput(), message} {
			in.Platform, in.EventID, in.Unseen = platform, "sample-event", new(int)
			in.Body = strings.Repeat("🚀", 240)
			exact, want := paddedRequest(t, in, 4096)
			checkWire(t, exact, want)

			over, _ := paddedRequest(t, in, 4097)
			if in.Type == "event.message" {
				// Replacing one four-byte character saves a byte per alert.
				in.Body = strings.Repeat("🚀", 239) + "…"
				size := 4096
				if platform == "ios" {
					size--
				}
				_, want = paddedRequest(t, in, size)
				checkWire(t, over, want)
			} else if body, err := fcmPayload(Validate, over, sampleNow); body != nil || !errors.Is(err, errFCMTooLarge) {
				t.Fatal("other notification types must still reject 4097 bytes")
			}
		}
	}

	// The repeated APNs alert puts this delivery over the limit on iOS only.
	message.Target = strings.Repeat("x", 256)
	message.Body = strings.Repeat("🚀", 240)
	if body, err := fcmPayload(On, message, sampleNow); err != nil || !bytes.Contains(body, []byte(message.Body)) {
		t.Fatal("Android preview should fit unchanged")
	}
	message.Platform, message.Unseen = "ios", new(int)
	body, err := fcmPayload(On, message, sampleNow)
	if err != nil || len(body) > 4096 || len(body)+8 <= 4096 || bytes.Count(body, []byte("🚀…")) != 2 {
		t.Fatal("both iOS previews must fit with less than one more emoji of space")
	}
}

func TestFCMEventMessagePreviewFallback(t *testing.T) {
	for _, platform := range []string{"android", "ios"} {
		for _, tc := range []struct {
			name, body, preview string
			size                int
		}{
			{"JSON escapes", "İ\n\"\\&<🚀>son", "İ\n\"\\&<🚀…", 4096},
			{"trailing whitespace", "ş \t 🚀son", "ş…", 4093},
			{"one retained rune", "🎨🚀🚀", "🎨…", 4096},
			{"one input rune", "🎨", "", 4096},
			{"no room for preview", "Çok uzun", "", 4096},
			{"whitespace only", "  \t  ", "", 4096},
		} {
			t.Run(platform+"/"+tc.name, func(t *testing.T) {
				in := sampleMessage()
				in.Platform, in.Unseen, in.Body = platform, new(int), tc.preview
				in, want := paddedRequest(t, in, tc.size)
				in.Body = tc.body
				checkWire(t, in, want)
			})
		}
		in := sampleMessage()
		in.Platform, in.Unseen = platform, new(int)
		in, _ = paddedRequest(t, in, 4097)
		for _, preview := range []string{"", "Metin"} {
			in.Body = preview
			if body, err := fcmPayload(Validate, in, sampleNow); body != nil || !errors.Is(err, errFCMTooLarge) {
				t.Fatal("a title that does not fit must fail")
			}
		}
	}
}

// Pad only the synthetic target after encoding a request known to fit. The
// expected bytes thus include every original setting and both iOS alerts.
func paddedRequest(t *testing.T, in fcmInput, size int) (fcmInput, []byte) {
	t.Helper()
	body, err := fcmPayload(Validate, in, sampleNow)
	if err != nil || len(body) > size {
		t.Fatal("unexpected fixture size")
	}
	original := in.Target
	in.Target += strings.Repeat("x", size-len(body))
	return in, bytes.Replace(body, []byte(original), []byte(in.Target), 1)
}

func checkWire(t *testing.T, in fcmInput, want []byte) {
	t.Helper()
	body, err := fcmPayload(Validate, in, sampleNow)
	if err != nil || !bytes.Equal(body, want) {
		t.Fatalf("%s: unexpected request, got %d bytes, want %d", in.Platform, len(body), len(want))
	}
}

// A task's title is what somebody typed: the phone shows a fixed sentence.
func TestFCMTaskBodyIsFixed(t *testing.T) {
	for _, platform := range []string{"ios", "android"} {
		in := sampleInput()
		in.Platform, in.Type, in.EventID, in.Unseen = platform, "team.task.assigned", "team_tasks", new(int)
		in.Title, in.Body = "WEBLAB: sana görev verildi", "Gizli taslak · Son tarih 10.01.2027 23:59"
		body, err := fcmPayload(On, in, sampleNow)
		if err != nil || strings.Contains(string(body), "Gizli taslak") || !strings.Contains(string(body), "Ekibinde bir görev güncellendi.") ||
			!strings.Contains(string(body), "WEBLAB: sana görev verildi") {
			t.Errorf("%s: %s %v", platform, body, err)
		}
	}
	if FixedBody("event.updated") != "" || FixedBody("club.app-role") != "" || FixedBody("team.poll.opened") != "" {
		t.Error("another type's body is replaced")
	}
}

// Core has other notifications, and some it lets push for, that the phone has
// no channel for.
func TestPushDoesNotSendOtherTypes(t *testing.T) {
	for _, typ := range []string{
		"", "account.primary-email-changed", "club.privilege-change", "core.guest-items-linked", "club.access-review", "app.problem-reported",
		"app.problem-answered", "news.approval-requested", "team.meeting.reminder", "team.poll.opened", "team.notice.posted",
		"team.leader.weekly-digest", "club.membership-invite", "competition.result-published",
	} {
		if Sends(typ) {
			t.Errorf("%q is sent", typ)
		}
	}
}

// A certificate's verification number stays out of what Google and Apple
// carry: the push opens the person's own notifications.
func TestFCMCertificateLinkHasNoNumber(t *testing.T) {
	const serial = "9F86D081884C7D659A2FEAA0C55AD015"
	for _, platform := range []string{"ios", "android"} {
		for _, typ := range []string{"core.certificate", "core.award-certificate", "core.certificate-revoked"} {
			in := sampleInput()
			in.Platform, in.Type, in.EventID, in.Unseen = platform, typ, "event_updates", new(int)
			in.Link = "https://yildizskylab.com/sertifika/" + serial
			body, err := fcmPayload(On, in, sampleNow)
			if err != nil || strings.Contains(string(body), serial) || !strings.Contains(string(body), `"https://my.yildizskylab.com/notifications"`) {
				t.Errorf("%s %s: %s %v", platform, typ, body, err)
			}
		}
	}
}
