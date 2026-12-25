// Package push is the push channel (docs/push.md).
package push

import "fmt"

// Mode is SKYNOTIFY_PUSH.
type Mode string

const (
	// Off writes no delivery: a type's push is counted as skipped.
	Off Mode = "off"
	// Validate writes the deliveries; they are to be checked with FCM and
	// shown on no phone.
	Validate Mode = "validate"
	// On writes the deliveries to be sent.
	On Mode = "on"
)

// Writes reports whether a notification writes push deliveries. The zero
// Mode is off.
func (m Mode) Writes() bool { return m == Validate || m == On }

// ModeFromEnv reads SKYNOTIFY_PUSH: off when unset.
func ModeFromEnv(value func(string) string) (Mode, error) {
	switch mode := Mode(value("SKYNOTIFY_PUSH")); mode {
	case "":
		return Off, nil
	case Off, Validate, On:
		return mode, nil
	}
	return "", fmt.Errorf("SKYNOTIFY_PUSH must be off, validate or on")
}
