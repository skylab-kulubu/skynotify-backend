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
	// begun: the client got as far as the headers on the connection in use.
	// Over HTTP/2 it says so even when writing them failed, so it proves
	// nothing alone. written: the whole request went out. cut: writing it
	// failed, so the server has no whole request to act on.
	begun, written, cut bool
}

// withRequestTrace has requests made with the returned context followed.
func withRequestTrace(ctx context.Context) (context.Context, *requestTrace) {
	r := &requestTrace{}
	set := func(begun, written, cut bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.begun, r.written, r.cut = begun, written, cut
	}
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		// The transport takes another connection only for a request the
		// server did not act on: it starts afresh.
		GetConn:      func(string) { set(false, false, false) },
		GotConn:      func(httptrace.GotConnInfo) { set(false, false, false) },
		WroteHeaders: func() { set(true, false, false) },
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			set(true, info.Err == nil, info.Err != nil)
		},
	}), r
}

// mayHaveArrived says a request that got no answer may have reached the
// server whole: it was written whole, or the client gave up (gaveUp: the
// send's time ran out) before it knew whether the writing ended. On any other
// error the client waits for the writing to end first, so a request it does
// not call written was not.
func (r *requestTrace) mayHaveArrived(gaveUp bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.written || gaveUp && r.begun && !r.cut
}
