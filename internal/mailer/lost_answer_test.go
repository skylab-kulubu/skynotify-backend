package mailer_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// staticToken is a token source that always has one, or never does.
type staticToken struct{ err error }

func (s staticToken) Token(context.Context) (string, error) { return "graph-token", s.err }
func (s staticToken) Invalidate(string)                     {}

// graphBulkMailer sends the bulk lane's mail with Graph at url.
func graphBulkMailer(t *testing.T, db *database.Store, url string, client *http.Client, tokenErr error) mailer.Transactional {
	t.Helper()
	env := decidedEnv()
	env["SKYNOTIFY_SEND_DUYURU"] = "graph"
	lanes, err := mailer.SendLanesFromEnv(getenv(env))
	if err != nil {
		t.Fatal(err)
	}
	// A worker needs a relay's name to start; no mail of these goes to it.
	m := mailer.NewMailer(db, mailer.SMTPConfig{FromEmail: "info@example.org", Host: "127.0.0.1", Port: 1, FQDN: "example.com"},
		mailer.SenderOn, mailer.WithSendLanes(lanes))
	mailer.SetGraph(m, url, client, staticToken{tokenErr})
	mailer.SetTemplateKeys(m, func(context.Context, uuid.UUID) (*string, bool, error) { return nil, false, nil })
	mailer.SetSendBudget(m, 8*time.Second)
	return m
}

// silentGraph takes a whole request and never answers it: it hangs up, or
// waits until the client gives up.
func silentGraph(t *testing.T, http2, hangUp bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var asked atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		asked.Add(1)
		if !hangUp {
			<-r.Context().Done()
		}
		panic(http.ErrAbortHandler)
	}))
	server.EnableHTTP2 = http2
	if http2 {
		server.StartTLS()
	} else {
		server.Start()
	}
	t.Cleanup(server.Close)
	return server, &asked
}

// outcome is what a send left on its queue row.
type outcome struct {
	status, class, failure string
	attempts               int
}

// outcomeOf lets m send the queue's one row and returns what became of it.
func outcomeOf(t *testing.T, db *database.Store, m mailer.Transactional, id uuid.UUID) outcome {
	t.Helper()
	startMailer(t, m, 1)
	m.Wake()
	var o outcome
	waitFor(t, "the send's outcome", 10*time.Second, func() bool {
		if err := db.Conn.QueryRow(context.Background(), `
			SELECT status::text, COALESCE(failure_class, ''), COALESCE(error, ''), attempts FROM mail_queue WHERE id = $1`, id).
			Scan(&o.status, &o.class, &o.failure, &o.attempts); err != nil {
			t.Fatal(err)
		}
		return o.attempts > 0
	})
	return o
}

// queuedAt queues one row of priority.
func queuedAt(t *testing.T, priority mailer.Priority) (*database.Store, uuid.UUID) {
	t.Helper()
	db, ids := pendingQueue(t, 1)
	if _, err := db.Conn.Exec(context.Background(), `UPDATE mail_queue SET priority = $1`, int16(priority)); err != nil {
		t.Fatal(err)
	}
	return db, ids[0]
}

// Graph took a bulk mail's whole request and its answer never came: the mail
// may have gone out, so the row is uncertain at once and nobody gets a second
// copy on its own.
func TestABulkMailWhoseAnswerIsLostIsNotSentAgain(t *testing.T) {
	for name, tc := range map[string]struct{ http2, hangUp bool }{
		"hung up":                   {false, true},
		"no answer in time":         {false, false},
		"hung up, HTTP/2":           {true, true},
		"no answer in time, HTTP/2": {true, false},
	} {
		t.Run(name, func(t *testing.T) {
			captureMailerLogs(t)
			db, id := queuedAt(t, mailer.PriorityBulk)
			graph, asked := silentGraph(t, tc.http2, tc.hangUp)
			m := graphBulkMailer(t, db, graph.URL, graph.Client(), nil)
			if !tc.hangUp {
				mailer.SetSendBudget(m, time.Second)
			}
			got := outcomeOf(t, db, m, id)
			if got.status != "failed" || got.class != mailer.FailureUncertain || !strings.HasPrefix(got.failure, "send failed: graph: ") {
				t.Errorf("%+v, want failed at once, uncertain", got)
			}
			if n := asked.Load(); n != 1 {
				t.Errorf("Graph was asked %d times, want once", n)
			}
		})
	}
}

// A login code whose answer is lost is sent again: a second copy is better
// than none.
func TestASystemMailWhoseAnswerIsLostIsSentAgain(t *testing.T) {
	captureMailerLogs(t)
	db, id := queuedAt(t, mailer.PrioritySystem)
	graph, _ := silentGraph(t, false, true)
	if got := outcomeOf(t, db, graphBulkMailer(t, db, graph.URL, graph.Client(), nil), id); got.status != "pending" {
		t.Errorf("%+v, want it to wait for its second attempt", got)
	}
}

// A bulk mail Graph never had, or answered for, is tried again as ever.
func TestABulkMailThatDidNotReachGraphIsSentAgain(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	// It takes the connection and hangs up on the TLS handshake.
	unsafe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unsafe.Close() })
	go func() {
		for {
			conn, err := unsafe.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	answering := func(status int) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(status)
		}))
		t.Cleanup(server.Close)
		return server.URL
	}
	for name, tc := range map[string]struct {
		url      string
		tokenErr error
		want     string
	}{
		"no connection":    {url: closed.URL, want: "send failed: graph: "},
		"no TLS":           {url: "https://" + unsafe.Addr().String(), want: "send failed: graph: "},
		"no token":         {url: closed.URL, tokenErr: errors.New("entra did not answer"), want: "send failed: graph token: "},
		"500 from Graph":   {url: answering(http.StatusInternalServerError), want: "graph_deferred: 500"},
		"503 from Graph":   {url: answering(http.StatusServiceUnavailable), want: "graph_deferred: 503"},
		"429 from Graph":   {url: answering(http.StatusTooManyRequests), want: "graph_deferred: 429"},
		"504 by a gateway": {url: answering(http.StatusGatewayTimeout), want: "graph_deferred: 504"},
	} {
		t.Run(name, func(t *testing.T) {
			captureMailerLogs(t)
			db, id := queuedAt(t, mailer.PriorityBulk)
			got := outcomeOf(t, db, graphBulkMailer(t, db, tc.url, &http.Client{}, tc.tokenErr), id)
			if got.status != "pending" || !strings.HasPrefix(got.failure, tc.want) {
				t.Errorf("%+v, want pending again with %q", got, tc.want)
			}
		})
	}
}

// A request cut while its body goes out is no mail Graph could send: tried
// again.
func TestABulkMailCutWhileItIsWrittenIsSentAgain(t *testing.T) {
	captureMailerLogs(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			// The headers, and no byte of the body.
			reader := bufio.NewReaderSize(conn, 16)
			for {
				line, err := reader.ReadString('\n')
				if err != nil || line == "\r\n" {
					break
				}
			}
			_ = conn.(*net.TCPConn).SetLinger(0)
			_ = conn.Close()
		}
	}()
	// More than the connection holds unread, under Graph's limit.
	db, id := queuedAt(t, mailer.PriorityBulk)
	if _, err := db.Conn.Exec(context.Background(), `UPDATE mail_queue SET body = repeat('Text ', 500000)`); err != nil {
		t.Fatal(err)
	}
	got := outcomeOf(t, db, graphBulkMailer(t, db, "http://"+listener.Addr().String(), &http.Client{}, nil), id)
	if got.status != "pending" {
		t.Errorf("%+v, want pending again", got)
	}
}

// breakingConn is a connection that dies: once broken it takes left more
// writes and refuses the rest, as one whose other end is long gone.
type breakingConn struct {
	net.Conn
	broken *atomic.Bool
	left   *atomic.Int32
}

func (c breakingConn) Write(p []byte) (int, error) {
	if c.broken.Load() && c.left.Add(-1) < 0 {
		return 0, &net.OpError{Op: "write", Net: "tcp", Err: syscall.ETIMEDOUT}
	}
	return c.Conn.Write(p)
}

// On the HTTP/2 connection the mails share, a request whose headers or body
// could not be written is none Graph has: tried again. The client says
// WroteHeaders there even when writing them failed.
func TestABulkMailADeadHTTP2ConnectionDidNotTakeIsSentAgain(t *testing.T) {
	for name, writes := range map[string]int32{"headers": 0, "body": 1} {
		t.Run(name, func(t *testing.T) {
			captureMailerLogs(t)
			db, id := queuedAt(t, mailer.PriorityBulk)
			var mails atomic.Int32
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := io.Copy(io.Discard, r.Body); err == nil && r.Method == http.MethodPost {
					mails.Add(1)
				}
				w.WriteHeader(http.StatusAccepted)
			}))
			server.EnableHTTP2 = true
			server.StartTLS()
			t.Cleanup(server.Close)

			var broken atomic.Bool
			var left, dials atomic.Int32
			left.Store(writes)
			client := server.Client()
			client.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				dials.Add(1)
				conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
				return breakingConn{conn, &broken, &left}, err
			}
			// The connection is up and has carried a request before it dies.
			resp, err := client.Get(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.ProtoMajor != 2 {
				t.Fatalf("the client speaks %s, want HTTP/2", resp.Proto)
			}
			broken.Store(true)

			got := outcomeOf(t, db, graphBulkMailer(t, db, server.URL, client, nil), id)
			if got.status != "pending" || !strings.HasPrefix(got.failure, "send failed: graph: ") {
				t.Errorf("%+v, want pending again", got)
			}
			if m, d := mails.Load(), dials.Load(); m != 0 || d != 1 {
				t.Errorf("Graph had %d mails over %d connections, want none over the one that died", m, d)
			}
		})
	}
}

// The relay hangs up after the mail's last line without its 250: it may have
// taken the mail. Hanging up before that, it did not.
func TestABulkMailTheRelayHungUpOn(t *testing.T) {
	for _, tc := range []struct {
		name, hangUpOn string
		priority       mailer.Priority
		status, class  string
	}{
		{"after the mail", ".", mailer.PriorityBulk, "failed", mailer.FailureUncertain},
		{"after a login code", ".", mailer.PrioritySystem, "pending", ""},
		{"at DATA", "DATA", mailer.PriorityBulk, "pending", ""},
		{"at RCPT TO", "RCPT", mailer.PriorityBulk, "pending", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captureMailerLogs(t)
			db, id := queuedAt(t, tc.priority)
			relay := startHangingUpRelay(t, tc.hangUpOn)
			m := mailer.NewMailer(db, mailer.SMTPConfig{FromEmail: "skynotify@example.com", Host: "127.0.0.1",
				Port: relay.Addr().(*net.TCPAddr).Port, FQDN: "example.com"}, mailer.SenderOn)
			plainSMTP(m)
			if got := outcomeOf(t, db, m, id); got.status != tc.status || got.class != tc.class {
				t.Errorf("%+v, want %s %q", got, tc.status, tc.class)
			}
		})
	}
}

// startHangingUpRelay speaks SMTP and closes the connection instead of
// answering verb ("." is the end of the mail).
func startHangingUpRelay(t *testing.T, verb string) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	serve := func(conn net.Conn) {
		defer conn.Close()
		reader := bufio.NewReader(conn)
		reply := func(line string) { _, _ = io.WriteString(conn, line+"\r\n") }
		reply("220 relay.test ESMTP")
		for inData := false; ; {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			command, _, _ := strings.Cut(strings.TrimSpace(line), " ")
			if inData && command != "." {
				continue
			}
			if command == verb {
				return
			}
			switch command {
			case "DATA":
				inData = true
				reply("354 go ahead")
			case ".":
				inData = false
				reply("250 queued")
			default:
				reply("250 OK")
			}
		}
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	return listener
}

// The address in a lost answer's error can read like a throttling reply's
// 4.7.x: it asks nobody to slow down, and the row is not put back.
func TestALostAnswersAddressIsNoThrottling(t *testing.T) {
	for _, address := range []string{"10.4.7.12:51234->203.0.113.4:443", "[2001:db8::421]:443"} {
		if err := mailer.LostAnswer(errors.New("send failed: graph: read tcp " + address + ": connection reset by peer")); mailer.Throttled(err) {
			t.Errorf("%v holds the bulk lane", err)
		}
	}
	if !mailer.Throttled(errors.New("send failed: 421 4.7.0 try again later")) {
		t.Error("a 421 at the greeting no longer holds the bulk lane")
	}
}
