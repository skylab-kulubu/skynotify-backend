package push

import (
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

func sampleMessage() fcmInput {
	in := sampleInput()
	in.Type = "event.message"
	in.NotificationID = "11111111-1111-4111-8111-111111111111"
	in.InboxID = "22222222-2222-4222-8222-222222222222"
	in.Title, in.Body, in.Link = "Yeni bir etkinlik mesajın var", "", ""
	return in
}

func TestFCMEventMessage(t *testing.T) {
	// Only the preview may come from the organizer. Check the entire request,
	// including the APNs override, to exclude other text and navigation fields.
	prefix := strings.Repeat("ğ", 238) + "🎨"
	for _, tc := range []struct {
		name, title, body, link, event, preview string
	}{
		{"empty", "Önceki başlık", "", "/events/example", "example", ""},
		{"message", "Yeni bir etkinlik mesajın var", "Giriş değişti 🎨", "", "", "Giriş değişti 🎨"},
		{"multiline", "Örnek Atölye: Kişisel başlık", "İlk satır\n\"Çıkış\" 🌿", "/events/example", "example", "İlk satır\n\"Çıkış\" 🌿"},
		{"ticket", "Örnek kişi", "Salon değişti", "/tickets/TEST-000", "private-name", "Salon değişti"},
		{"arbitrary", "", "Serbest metin", "https://example.invalid/private", "private-event", "Serbest metin"},
		{"exact", "", prefix + "ş", "", "", prefix + "ş"},
		{"long", "", prefix + "şı", "", "", prefix + "…"},
		{"trim space before ellipsis", "", strings.Repeat("ç", 238) + " ab", "", "", strings.Repeat("ç", 238) + "…"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := sampleMessage()
			in.Title, in.Body, in.Link, in.EventID = tc.title, tc.body, tc.link, tc.event
			text := map[string]string{"title": "Yeni bir etkinlik mesajın var"}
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

func TestFCMEventMessageRejectsInvalidInput(t *testing.T) {
	for name, change := range map[string]func(*fcmInput){
		"missing inbox item":    func(i *fcmInput) { i.InboxID = "" },
		"nil inbox ID":          func(i *fcmInput) { i.InboxID = "00000000-0000-0000-0000-000000000000" },
		"arbitrary target":      func(i *fcmInput) { i.InboxID = "/events/example" },
		"noncanonical target":   func(i *fcmInput) { i.InboxID = "urn:uuid:" + i.InboxID },
		"missing notification":  func(i *fcmInput) { i.NotificationID = "" },
		"arbitrary tag":         func(i *fcmInput) { i.NotificationID = "TEST-000" },
		"unknown message type":  func(i *fcmInput) { i.Type = "event.message.extra" },
		"invalid preview UTF-8": func(i *fcmInput) { i.Body = strings.Repeat("ş", 240) + "\xff" },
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
		},
		"event_reminders": {"event.reminder", "core.feedback-request", "core.feedback-reminder"},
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
	for _, in := range []fcmInput{sampleInput(), sampleMessage()} {
		in.Body = strings.Repeat("🎨", 236) + " \"\\\n"
		checkPayloadSize(t, in)
		in.Platform, in.EventID, in.Unseen = "ios", "sample-event", new(int)
		checkPayloadSize(t, in)
	}
}

func checkPayloadSize(t *testing.T, in fcmInput) {
	t.Helper()
	body, err := fcmPayload(Validate, in, sampleNow)
	if err != nil {
		t.Fatal(err)
	}
	in.Target += strings.Repeat("x", 4096-len(body))
	if body, err = fcmPayload(Validate, in, sampleNow); err != nil || len(body) != 4096 {
		t.Fatal("exactly 4096 bytes should fit")
	}
	in.Target += "x"
	if body, err = fcmPayload(Validate, in, sampleNow); body != nil || !errors.Is(err, errFCMTooLarge) {
		t.Fatal("4097 bytes should fail")
	}
}
