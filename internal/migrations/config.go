// Package migrations applies the schema version bundled with the application.
package migrations

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

type Mode string

const (
	ModeOff   Mode = "off"
	ModeApply Mode = "apply"
)

type Config struct {
	Mode            Mode
	BaselineVersion uint
}

func ConfigFromEnv(getenv func(string) string) (Config, error) {
	mode := Mode(strings.TrimSpace(getenv("DATABASE_MIGRATIONS_MODE")))
	if mode == "" {
		mode = ModeOff
	}
	config := Config{Mode: mode}
	if mode == ModeOff {
		return config, nil
	}
	if mode != ModeApply {
		return Config{}, errors.New("DATABASE_MIGRATIONS_MODE must be off or apply")
	}

	baseline, err := BaselineFromEnv(getenv)
	if err != nil {
		return Config{}, err
	}
	config.BaselineVersion = baseline
	return config, nil
}

// BaselineFromEnv reads DATABASE_MIGRATIONS_BASELINE_VERSION: 0 when unset,
// else a positive migration version. The server reads it with apply, the
// migrate command always.
func BaselineFromEnv(getenv func(string) string) (uint, error) {
	rawBaseline := strings.TrimSpace(getenv("DATABASE_MIGRATIONS_BASELINE_VERSION"))
	if rawBaseline == "" {
		return 0, nil
	}
	baseline, err := strconv.ParseUint(rawBaseline, 10, 0)
	if err != nil || baseline == 0 {
		return 0, fmt.Errorf("DATABASE_MIGRATIONS_BASELINE_VERSION must be a positive migration version")
	}
	return uint(baseline), nil
}
