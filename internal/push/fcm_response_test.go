package push

import (
	"math"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestFCMResponse(t *testing.T) {
	const unregistered = `{"error":{"details":[{"@type":"type.googleapis.com/google.rpc.BadRequest"},
		{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`
	const thirdParty = `{"error":{"details":[
		{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"THIRD_PARTY_AUTH_ERROR"}]}}`
	const mismatch = `{"error":{"details":[
		{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"SENDER_ID_MISMATCH"}]}}`
	for _, tc := range []struct {
		name     string
		mode     Mode
		platform string
		status   int
		body     string
		want     fcmOutcome
	}{
		{"sent", On, "ios", 200, "", fcmSent},
		{"checked", Validate, "android", 200, "", fcmValidated},
		{"off", Off, "ios", 200, "", fcmUnknown},
		{"bad request", On, "ios", 400, unregistered, fcmFailed},
		{"forbidden", On, "android", 403, unregistered, fcmForbidden},
		{"other sender", On, "android", 403, mismatch, fcmSenderMismatch},
		{"unregistered", On, "android", 404, unregistered, fcmUnregistered},
		{"unknown project", On, "ios", 404, `{"error":{"status":"NOT_FOUND"}}`, fcmUnknown},
		{"wrong type", On, "android", 404, strings.Replace(unregistered, "v1.FcmError", "v1.Other", 1), fcmUnknown},
		{"message only", On, "ios", 404, `{"error":{"message":"UNREGISTERED"}}`, fcmUnknown},
		{"invalid JSON", On, "ios", 404, unregistered + "?", fcmUnknown},
		{"apple", On, "ios", 401, thirdParty, fcmAppleAuth},
		{"other platform", On, "android", 401, thirdParty, fcmUnauthorized},
		{"other auth", On, "ios", 401, unregistered, fcmUnauthorized},
		{"unknown", On, "ios", 202, "", fcmUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, delay := classifyFCM(tc.mode, tc.platform, tc.status, []byte(tc.body), "90", time.Time{})
			if got != tc.want || delay != 0 {
				t.Fatalf("got result %d, delay %v", got, delay)
			}
		})
	}
}

func TestFCMRetryFloor(t *testing.T) {
	now := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		status int
		header string
		want   time.Duration
	}{
		{"network", 0, "120", 0},
		{"rate limit", 429, "", time.Minute},
		{"short", 429, "59", time.Minute},
		{"long", 429, " 90 ", 90 * time.Second},
		{"rate limit date", 429, now.Add(2 * time.Minute).Format(http.TimeFormat), 2 * time.Minute},
		{"unavailable", 503, "42", 42 * time.Second},
		{"server date", 500, now.Add(time.Second).Format(http.TimeFormat), time.Second},
		{"past", 503, now.Add(-time.Hour).Format(http.TimeFormat), 0},
		{"invalid", 429, "tomorrow", time.Minute},
		{"negative", 503, "-1", 0},
		{"signed", 500, "+42", 0},
		{"overflow seconds", 500, "9223372037", math.MaxInt64},
		{"overflow integer", 429, "18446744073709551616", math.MaxInt64},
		{"invalid huge number", 503, strings.Repeat("9", 100) + "n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, delay := classifyFCM(On, "ios", tc.status, nil, tc.header, now)
			if got != fcmRetry || delay != tc.want {
				t.Fatalf("got result %d, delay %v; want retry after at least %v", got, delay, tc.want)
			}
		})
	}
}
