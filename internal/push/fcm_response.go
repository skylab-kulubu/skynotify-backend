package push

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type fcmOutcome uint8

const (
	fcmUnknown fcmOutcome = iota
	fcmSent
	fcmValidated
	fcmFailed
	fcmUnregistered
	fcmAppleAuth
	fcmRetry
	fcmUnauthorized
	fcmForbidden
	fcmSenderMismatch
)

// classifyFCM returns a result and a minimum retry delay. A retry still needs
// backoff, jitter and an expiry check. Status zero denotes a transport failure.
func classifyFCM(mode Mode, platform string, status int, body []byte, retryAfter string, now time.Time) (fcmOutcome, time.Duration) {
	if !mode.Writes() {
		return fcmUnknown, 0
	}
	switch status {
	case http.StatusOK:
		if mode == Validate {
			return fcmValidated, 0
		}
		return fcmSent, 0
	case http.StatusBadRequest:
		return fcmFailed, 0
	case http.StatusForbidden:
		// The device belongs to another sender. Any other 403 is about the
		// service account or the project, not about this delivery.
		if fcmErrorCode(body) == "SENDER_ID_MISMATCH" {
			return fcmSenderMismatch, 0
		}
		return fcmForbidden, 0
	case http.StatusNotFound:
		if fcmErrorCode(body) == "UNREGISTERED" {
			return fcmUnregistered, 0
		}
	case http.StatusUnauthorized:
		if platform == "ios" && fcmErrorCode(body) == "THIRD_PARTY_AUTH_ERROR" {
			return fcmAppleAuth, 0
		}
		return fcmUnauthorized, 0
	case http.StatusTooManyRequests:
		return fcmRetry, max(time.Minute, retryFloor(retryAfter, now))
	case 0:
		return fcmRetry, 0
	}
	if status >= http.StatusInternalServerError {
		return fcmRetry, retryFloor(retryAfter, now)
	}
	return fcmUnknown, 0
}

// HTTP status alone cannot distinguish a missing device from a missing project.
func fcmErrorCode(body []byte) string {
	var response struct {
		Error struct {
			Details []struct {
				Type string `json:"@type"`
				Code string `json:"errorCode"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &response) != nil {
		return ""
	}
	for _, d := range response.Error.Details {
		if d.Type == "type.googleapis.com/google.firebase.fcm.v1.FcmError" {
			return d.Code
		}
	}
	return ""
}

func retryFloor(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if strings.Trim(value, "0123456789") == "" {
		seconds, err := strconv.ParseUint(value, 10, 64)
		// Even a valid delta can overflow a nanosecond duration. Saturate
		// beyond the lifetime of any delivery instead of retrying early.
		if err != nil || seconds > math.MaxInt64/uint64(time.Second) {
			return math.MaxInt64
		}
		return time.Duration(seconds) * time.Second
	}
	if when, err := http.ParseTime(value); err == nil {
		return max(0, when.Sub(now))
	}
	return 0
}
