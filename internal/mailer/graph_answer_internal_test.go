package mailer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	netmail "net/mail"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

type answerTransport func(*http.Request) (*http.Response, error)

func (f answerTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func (answerTransport) Token(context.Context) (string, error)               { return "test", nil }
func (answerTransport) Invalidate(string)                                   {}

// Send through the real lane and JSON encoder, without a listener or credentials.
// An empty wantType means the mail must fail before the handoff.
func sendAnswer(t *testing.T, template sendLane, job database.MailQueue, wantType string) int {
	t.Helper()
	var log bytes.Buffer
	logger := zerolog.New(&log)
	var reads, begins, posts, size int
	transport := answerTransport(func(r *http.Request) (*http.Response, error) {
		posts++
		defer r.Body.Close()
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Fatal("expected a Graph JSON POST")
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil || len(raw) > graphMaxRequest || !bytes.Contains(raw, []byte(`"saveToSentItems":false`)) {
			t.Fatal("invalid Graph envelope")
		}
		size = len(raw)
		var sent graphSendMail
		if json.Unmarshal(raw, &sent) != nil {
			t.Fatal("invalid Graph JSON")
		}
		m := sent.Message
		if m.Subject != job.Subject || len(m.ToRecipients) != 1 || m.ToRecipients[0].EmailAddress.Address != job.RecipientEmail {
			t.Fatal("subject or recipient changed")
		}
		want := job.Body
		if wantType == "HTML" {
			want = *job.BodyHtml
		}
		if m.Body.ContentType != wantType || m.Body.Content != want {
			t.Fatal("wrong body format or incomplete answer")
		}
		return &http.Response{StatusCode: http.StatusAccepted, Body: http.NoBody}, nil
	})
	s := emailSender{
		logger: &logger,
		lanes: SendLanes{Lanes: map[Lane]LaneConfig{
			LaneBilgi: {Transport: TransportGraph, From: &netmail.Address{Address: "bilgi@example.org"}},
		}},
		templateKey: func(context.Context, uuid.UUID) (sendLane, error) {
			reads++
			return template, nil
		},
		attachments: func(context.Context, uuid.UUID) ([]Attachment, error) { return nil, nil },
		graphTokens: transport,
		graphURL:    "https://graph.invalid",
		graphClient: &http.Client{Transport: transport},
		sendBudget:  time.Second,
		begin:       func(context.Context, database.MailQueue) error { begins++; return nil },
	}
	err := s.Send(t.Context(), job)
	if reads != 1 || strings.Contains(log.String(), "private-reply") {
		t.Fatal("unexpected template lookup count or leaked answer")
	}
	if wantType == "" {
		var permanent permanentError
		if !errors.As(err, &permanent) || err.Error() != graphTooLargeError || begins != 0 || posts != 0 {
			t.Fatal("oversize mail must fail permanently and privately before handoff")
		}
	} else if err != nil || begins != 1 || posts != 1 {
		t.Fatalf("expected one accepted handoff, got %d starts and %d posts", begins, posts)
	}
	return size
}

func TestGraphProblemAnswer(t *testing.T) {
	key := "app.problem-answered"
	other := key + ".other"
	template := sendLane{Key: &key, System: true}
	job := database.MailQueue{Priority: int16(PrioritySystem), RecipientEmail: "reporter@example.org", Subject: "SkyApp: Sorun bildirimin yanıtlandı"}
	// A short answer stays HTML. Measure the whole envelope to hit the exact
	// boundary, including JSON's escaping of a quote and a Unicode separator.
	html := "private-reply \"ğ\" \u2028"
	job.BodyHtml, job.Body = &html, "private-reply"
	small := sendAnswer(t, template, job, "HTML")
	sendAnswer(t, sendLane{System: true, Key: &other}, job, "HTML")
	// 4,000,000 bytes is the last HTML answer; one more goes as plain text.
	html += strings.Repeat("a", 4_000_000-small)
	if sendAnswer(t, template, job, "HTML") != 4_000_000 {
		t.Fatal("expected exactly 4,000,000 bytes")
	}
	html += "x"
	sendAnswer(t, template, job, "Text")
	// Any other mail stays HTML up to 4 MiB and is refused above it.
	if sendAnswer(t, sendLane{System: true, Key: &other}, job, "HTML") != 4_000_001 {
		t.Fatal("expected another mail to stay HTML above 4,000,000 bytes")
	}
	html += strings.Repeat("a", graphMaxRequest-4_000_001)
	if sendAnswer(t, sendLane{System: true, Key: &other}, job, "HTML") != graphMaxRequest {
		t.Fatal("expected exactly 4 MiB")
	}
	sendAnswer(t, template, job, "Text")
	html += "x"
	sendAnswer(t, sendLane{System: true, Key: &other}, job, "")
	sendAnswer(t, template, job, "Text")

	// A valid PATCH can expand beyond 4 MiB when HTML escapes the answer.
	answer := "private-reply \"Yanıt\"\n🌿\u2028\u2029\\<b>" + strings.Repeat("&", 900000)
	vars, err := json.Marshal(map[string]string{"Answer": answer})
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := Render(job.Subject, "Yanıt\n{{.Answer}}", "<p>{{.Answer}}</p>", vars, RecipientInfo{})
	if err != nil || rendered.PlainText != "Yanıt\n"+answer || len(rendered.HTML) <= graphMaxRequest {
		t.Fatal("unexpected answer rendering")
	}
	job.BodyHtml, job.Body = &rendered.HTML, rendered.PlainText
	sendAnswer(t, template, job, "Text")
	sendAnswer(t, sendLane{System: true, Key: &other}, job, "")
	sendAnswer(t, sendLane{System: true}, job, "")
	sendAnswer(t, sendLane{Key: &key}, job, "")
	job.Body = "   "
	sendAnswer(t, template, job, "")
	job.Body = "private-reply" + strings.Repeat("\u2029", graphMaxRequest/6)
	sendAnswer(t, template, job, "")
	job.BodyHtml = nil
	sendAnswer(t, template, job, "")
	job.Body = answer
	sendAnswer(t, sendLane{}, job, "Text")
}
