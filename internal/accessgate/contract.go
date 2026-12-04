// Package accessgate is SkyNotify's account access gate
// (docs/account-access-gate.md): after the token's local check, /v1 refuses
// a person whose account core is erasing, whatever token they still hold.
//
// It reads one of two sources (ACCOUNT_ACCESS_GATE_SOURCE): core's markers
// in the shared Redis (RedisGate; the subject hashed with the exact issuer,
// never stored), or SkyNotify's own record, account_blocks (PostgresGate),
// which core's events on skynotify.core and core's Erasure command feed, as
// SkyMail's does. The compare source decides on Redis and counts whether the
// own record agrees (CompareGate): the step between the two. Subjects are
// never stored directly in either.
package accessgate

import (
	"crypto/sha256"
	"encoding/hex"
)

const (
	Issuer          = "https://e.yildizskylab.com/realms/e-skylab"
	ContractKey     = "skylab:account-access:v1:contract"
	ContractValue   = `sha256(iss\0sub);marker=1;ttl=none`
	MarkerKeyPrefix = "skylab:account-access:v1:blocked:"
	MarkerValue     = "1"
)

func MarkerKey(subject string) string {
	return MarkerKeyForIssuer(Issuer, subject)
}

func MarkerKeyForIssuer(issuer, subject string) string {
	digest := sha256.Sum256([]byte(issuer + "\x00" + subject))
	return MarkerKeyPrefix + hex.EncodeToString(digest[:])
}
