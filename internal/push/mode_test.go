package push

import "testing"

func TestModeFromEnv(t *testing.T) {
	for value, want := range map[string]struct {
		mode   Mode
		writes bool
		ok     bool
	}{
		"": {Off, false, true}, "off": {Off, false, true}, "validate": {Validate, true, true}, "on": {On, true, true},
		"true": {"", false, false}, "ON": {"", false, false},
	} {
		mode, err := ModeFromEnv(func(name string) string {
			if name != "SKYNOTIFY_PUSH" {
				t.Errorf("read %s", name)
			}
			return value
		})
		if mode != want.mode || mode.Writes() != want.writes || (err == nil) != want.ok {
			t.Errorf("%q: %q writes %v %v", value, mode, mode.Writes(), err)
		}
	}
}
