package mailer

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// duplicateKeys is the members a JSON object names more than once.
func duplicateKeys(t *testing.T, line string) []string {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(line))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		t.Fatalf("not a JSON object: %q", line)
	}
	seen := map[string]bool{}
	var twice []string
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		key := token.(string)
		if seen[key] {
			twice = append(twice, key)
		}
		seen[key] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
	}
	return twice
}

// The mailer's, the dispatcher's and a worker's lines name their component
// once (component mailer; the dispatcher and the workers as part): a JSON
// object with a member twice is read differently by each reader.
func TestMailerLoggersNameEachMemberOnce(t *testing.T) {
	var out bytes.Buffer
	previous := log.Logger
	log.Logger = zerolog.New(&out).With().Str("service", "skynotify-backend").Logger()
	t.Cleanup(func() { log.Logger = previous })

	m := NewMailer(nil, SMTPConfig{}, SenderPaused).(*mailerImpl)
	m.logger.Info().Msg("mailer")
	dispatcher := m.dispatcherLogger()
	dispatcher.Info().Msg("dispatcher")
	worker := m.workerLogger(2)
	worker.Info().Msg("worker")

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines = %q", lines)
	}
	for i, want := range []string{"", "dispatcher", "worker"} {
		if twice := duplicateKeys(t, lines[i]); len(twice) != 0 {
			t.Errorf("%s names %v twice", lines[i], twice)
		}
		var line map[string]any
		_ = json.Unmarshal([]byte(lines[i]), &line)
		if line["component"] != "mailer" || (want != "" && line["part"] != want) {
			t.Errorf("line %d = %v", i, line)
		}
	}
}
