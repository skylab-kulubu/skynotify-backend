package mailer

import (
	"context"
	"net/http/httptrace"
	"sync"
)

// lostAnswerError is a send whose mail was handed over whole and whose answer
// never came: Graph had the request, or the relay the mail's last line. The
// mail may have gone out. Its text is the failure's own, so a row still reads
// "send failed:" (SendFailedPrefix).
type lostAnswerError struct{ err error }

func (e lostAnswerError) Error() string { return e.err.Error() }
func (e lostAnswerError) Unwrap() error { return e.err }

// requestTrace follows a request from the HTTP client itself, to tell a
// request the server never had from one it had and did not answer.
type requestTrace struct {
	mu sync.Mutex
	// begun: the headers went out on the connection in use. cut: writing the
	// request then failed, so the server has no whole request to act on.
	begun, cut bool
}

// withRequestTrace has requests made with the returned context followed.
func withRequestTrace(ctx context.Context) (context.Context, *requestTrace) {
	r := &requestTrace{}
	set := func(begun, cut bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.begun, r.cut = begun, cut
	}
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		// The transport takes another connection only for a request the
		// server did not act on: it starts afresh.
		GetConn:      func(string) { set(false, false) },
		GotConn:      func(httptrace.GotConnInfo) { set(false, false) },
		WroteHeaders: func() { set(true, false) },
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err != nil {
				set(true, true)
			}
		},
	}), r
}

// mayHaveArrived says a request that got no answer may have reached the
// server whole. In doubt (the client gave up before it knew whether the
// writing ended) it may have.
func (r *requestTrace) mayHaveArrived() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.begun && !r.cut
}
