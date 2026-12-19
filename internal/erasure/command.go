// Package erasure validates core's account erasure commands. HTTP, the
// claim check and a restore read the same bounded JSON and address list.
package erasure

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

const (
	MaxBody        = 4096
	maxEmails      = 3
	maxEmailLength = 254
)

// object rejects duplicate keys, non-objects and trailing JSON.
func object(body []byte) (map[string]json.RawMessage, bool) {
	if len(body) > MaxBody || !utf8.Valid(body) {
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, false
	}
	fields := map[string]json.RawMessage{}
	for decoder.More() {
		token, err := decoder.Token()
		name, isName := token.(string)
		if err != nil || !isName {
			return nil, false
		}
		if _, seen := fields[name]; seen {
			return nil, false
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, false
		}
		fields[name] = value
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, false
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, false
	}
	return fields, true
}

// ValidEnvelope checks the structured envelope's exact property names.
// The CloudEvents decoder reads the values, but merges duplicate keys
// and treats JSON property names case-insensitively.
func ValidEnvelope(body []byte) bool {
	fields, ok := object(body)
	if !ok {
		return false
	}
	for _, key := range []string{"specversion", "id", "type", "source", "time", "dataschema", "datacontenttype", "data"} {
		if _, seen := fields[key]; !seen {
			return false
		}
	}
	if typ, ok := jsonString(fields["datacontenttype"]); !ok || typ != "application/json" {
		return false
	}
	if trace, has := fields["traceparent"]; has {
		if _, ok := jsonString(trace); !ok {
			return false
		}
		delete(fields, "traceparent")
	}
	return len(fields) == 8
}

// ParseRequest reads the entire data of erasure_requested. An address or
// any other extra property is a contract violation.
func ParseRequest(body []byte) (database.AccountErasure, bool) {
	fields, ok := object(body)
	if !ok || len(fields) != 2 {
		return database.AccountErasure{}, false
	}
	return identities(fields, "sub", true)
}

func identities(fields map[string]json.RawMessage, subjectKey string, canonical bool) (database.AccountErasure, bool) {
	var command database.AccountErasure
	requestID, ok := jsonString(fields["request_id"])
	if !ok {
		return database.AccountErasure{}, false
	}
	if command.RequestID, ok = ParseUUID(requestID); !ok {
		return database.AccountErasure{}, false
	}
	// Keycloak subjects are lower-case hyphenated UUIDs, and SkyNotify stores
	// them as they come: another spelling would match no row.
	subject, ok := jsonString(fields[subjectKey])
	parsed, err := uuid.Parse(subject)
	if !ok || err != nil || parsed.String() != subject || subject == database.DeletedUserSubject {
		return database.AccountErasure{}, false
	}
	// Events and restore lines use distinct, non-zero, canonical UUIDs.
	// Preserve the existing HTTP endpoint's spelling rules.
	if canonical && (command.RequestID == uuid.Nil || parsed == uuid.Nil || command.RequestID.String() != requestID || subject == requestID) {
		return database.AccountErasure{}, false
	}
	command.Subject = subject
	return command, true
}

// ParseCommand reads exactly request_id, subject_id and emails. These
// addresses are searched for in free text, so each must be whole.
func ParseCommand(contentType string, body []byte) (database.AccountErasure, bool) {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "application/json" {
		return database.AccountErasure{}, false
	}
	return parseCommand(body, false)
}

// ParseReplay applies the event's identity checks to each restore line.
func ParseReplay(body []byte) (database.AccountErasure, bool) {
	return parseCommand(body, true)
}

func parseCommand(body []byte, canonical bool) (database.AccountErasure, bool) {
	fields, ok := object(body)
	if !ok || len(fields) != 3 {
		return database.AccountErasure{}, false
	}
	command, ok := identities(fields, "subject_id", canonical)
	if !ok {
		return database.AccountErasure{}, false
	}
	raw := bytes.TrimSpace(fields["emails"])
	if len(raw) == 0 || raw[0] != '[' {
		return database.AccountErasure{}, false
	}
	var emails []json.RawMessage
	if err := json.Unmarshal(raw, &emails); err != nil || len(emails) > maxEmails {
		return database.AccountErasure{}, false
	}
	command.Emails = make([]string, 0, len(emails))
	for _, item := range emails {
		email, ok := jsonString(item)
		if !ok || !plainAddress(email) {
			return database.AccountErasure{}, false
		}
		command.Emails = append(command.Emails, email)
	}
	return command, true
}

// jsonString is a JSON string value; null and every other type are not.
func jsonString(raw json.RawMessage) (string, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

// plainAddress is an address as core sends one: no spaces or control
// characters, a local part and a domain around the last @, at most 254
// characters.
func plainAddress(email string) bool {
	if email == "" || utf8.RuneCountInString(email) > maxEmailLength {
		return false
	}
	for _, r := range email {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	at := strings.LastIndex(email, "@")
	return at > 0 && at < len(email)-1
}

// ParseUUID takes a UUID in its 36-character hyphenated form, in
// either case — not the braced, URN or bare forms uuid.Parse also accepts.
func ParseUUID(s string) (uuid.UUID, bool) {
	if len(s) != 36 {
		return uuid.UUID{}, false
	}
	id, err := uuid.Parse(s)
	return id, err == nil
}
