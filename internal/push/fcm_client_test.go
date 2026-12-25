package push

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

type fcmTrip func(*http.Request) (*http.Response, error)

func confirmed(context.Context) error { return nil }

func (trip fcmTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	defer func() { _ = r.Body.Close() }()
	return trip(r)
}

type fcmReplyBody struct {
	io.Reader
	closed bool
}

func (b *fcmReplyBody) Close() error { b.closed = true; return nil }

func testFCMClient(t *testing.T, trip fcmTrip) *fcmClient {
	t.Helper()
	c, err := newFCMClient("sample-project", trip, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return sampleNow }
	return c
}

func TestFCMClientRejectsInvalidInput(t *testing.T) {
	unexpected := fcmTrip(func(*http.Request) (*http.Response, error) {
		t.Fatal("unexpected request")
		return nil, nil
	})
	for _, id := range []string{"", ".", "..", "bad/path", "%2f", "example?key", "example#part", "foo\nbar", "https://example.invalid"} {
		if c, err := newFCMClient(id, unexpected, time.Second); c != nil || err != errFCMClient {
			t.Error("accepted invalid project")
		}
	}
	if _, err := newFCMClient("example", nil, time.Second); err != errFCMClient {
		t.Error("accepted missing transport")
	}
	if _, err := newFCMClient("example", unexpected, 0); err != errFCMClient {
		t.Error("accepted unbounded timeout")
	}
	c := testFCMClient(t, unexpected)
	if _, _, err := c.send(t.Context(), On, sampleInput(), sampleNow.Add(time.Minute), nil); err != errFCMClient {
		t.Fatal("missing final check must not send")
	}
	if _, _, err := c.send(t.Context(), Off, sampleInput(), sampleNow.Add(time.Minute), confirmed); err != errFCMInput {
		t.Error("expected off mode to skip sending")
	}
	in := sampleInput()
	in.ExpiresAt = sampleNow
	if _, _, err := c.send(t.Context(), On, in, sampleNow.Add(time.Minute), confirmed); err != errFCMExpired {
		t.Error("expected expiry")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := c.send(ctx, On, sampleInput(), sampleNow.Add(time.Minute), confirmed); err != context.Canceled {
		t.Error("expected cancellation")
	}
}

func TestFCMClientRechecksBeforeTransport(t *testing.T) {
	for _, tc := range []struct {
		name    string
		elapsed time.Duration
		outcome fcmOutcome
		wantErr error
	}{
		{"expired", time.Millisecond, fcmUnknown, errFCMExpired},
		{"lease ended", 2 * time.Second, fcmUnknown, context.DeadlineExceeded},
		{"cancelled", 0, fcmUnknown, context.Canceled},
		{"timeout", 5 * time.Second, fcmRetry, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c := testFCMClient(t, func(*http.Request) (*http.Response, error) {
				t.Fatal("request started after expiry or cancellation")
				return nil, nil
			})
			in := sampleInput()
			if tc.wantErr == errFCMExpired {
				in.ExpiresAt = sampleNow.Add(time.Millisecond)
			}
			reads := 0
			c.now = func() time.Time {
				reads++
				if reads == 1 {
					return sampleNow
				}
				if tc.wantErr == context.Canceled {
					cancel()
				}
				return sampleNow.Add(tc.elapsed)
			}
			leaseUntil := sampleNow.Add(time.Minute)
			if tc.wantErr == context.DeadlineExceeded {
				leaseUntil = sampleNow.Add(tc.elapsed)
			}
			if result, _, err := c.send(ctx, On, in, leaseUntil, confirmed); err != tc.wantErr || result != tc.outcome {
				t.Error("missed expiry, timeout or cancellation")
			}
		})
	}
}

func TestFCMClientDeadlineIncludesPreparation(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		ttl, parent, lease, want time.Duration
	}{
		{"delivery", 3 * time.Second, time.Minute, time.Minute, 3 * time.Second},
		{"client", time.Minute, time.Minute, time.Minute, 5 * time.Second},
		{"caller", time.Minute, 4 * time.Second, time.Minute, 4 * time.Second},
		{"lease", time.Minute, time.Minute, 2 * time.Second, 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				ctx, cancel := context.WithTimeout(t.Context(), tc.parent)
				defer cancel()
				in := sampleInput()
				in.ExpiresAt = start.Add(tc.ttl)
				c := testFCMClient(t, func(r *http.Request) (*http.Response, error) {
					got, ok := r.Context().Deadline()
					if !ok || !got.Equal(start.Add(tc.want)) || time.Since(start) != time.Second {
						t.Fatal("attempt did not share its deadline with preparation")
					}
					return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
				})
				reads := 0
				c.now = func() time.Time {
					reads++
					if reads == 2 {
						time.Sleep(time.Second) // virtual time spent preparing the request
					}
					return time.Now()
				}
				if result, _, err := c.send(ctx, On, in, start.Add(tc.lease), confirmed); result != fcmSent || err != nil {
					t.Fatal("unexpected result")
				}
			})
		})
	}
}

func TestFCMClientSingleAttempt(t *testing.T) {
	const unregistered = `{"error":{"details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`
	const apple = `{"error":{"details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"THIRD_PARTY_AUTH_ERROR"}]}}`
	for _, tc := range []struct {
		name     string
		mode     Mode
		status   int
		body     string
		after    string
		outcome  fcmOutcome
		minDelay time.Duration
	}{
		{"send", On, 200, "{}", "", fcmSent, 0},
		{"validate", Validate, 200, "{}", "", fcmValidated, 0},
		{"redirect", On, 307, "", "", fcmUnknown, 0},
		{"malformed", On, 400, unregistered, "", fcmFailed, 0},
		{"apple", On, 401, apple, "", fcmAppleAuth, 0},
		{"unauthorized", On, 401, "", "", fcmUnauthorized, 0},
		{"forbidden", On, 403, "", "", fcmForbidden, 0},
		{"project", On, 404, "UNREGISTERED", "", fcmUnknown, 0},
		{"device", On, 404, unregistered, "", fcmUnregistered, 0},
		{"short read", On, 404, unregistered, "", fcmUnknown, 0},
		{"too large", On, 404, unregistered + strings.Repeat(" ", maxFCMResponseBytes), "", fcmUnknown, 0},
		{"limited", On, 429, "", "30", fcmRetry, time.Minute},
		{"internal", On, 500, "", "120", fcmRetry, 2 * time.Minute},
		{"gateway", On, 502, "", "120", fcmRetry, 2 * time.Minute},
		{"gateway timeout", On, 504, "", "", fcmRetry, 0},
		{"unavailable", On, 503, "", sampleNow.Add(90 * time.Second).Format(http.TimeFormat), fcmRetry, 88 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := sampleMessage()
			in.Platform, in.Unseen, in.Body = "ios", new(int), "Önizleme 🎨"
			want, err := fcmPayload(tc.mode, in, sampleNow)
			if err != nil {
				t.Fatal(err)
			}
			raw := strings.NewReader(tc.body)
			body := &fcmReplyBody{Reader: raw}
			if tc.name == "short read" {
				body.Reader = io.MultiReader(raw, iotest.ErrReader(io.ErrUnexpectedEOF))
			}
			now, calls := sampleNow, 0
			c := testFCMClient(t, func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodPost || r.URL.String() != "https://fcm.googleapis.com/v1/projects/sample-project/messages:send" ||
					r.Header.Get("Content-Type") != "application/json" || len(r.Header) != 1 {
					t.Fatal("unexpected method, URL or headers")
				}
				got, err := io.ReadAll(r.Body)
				if err != nil || !bytes.Equal(got, want) {
					t.Fatal("unexpected request body")
				}
				now = now.Add(2 * time.Second)
				header := http.Header{"Location": {"https://example.invalid/redirect"}, "Retry-After": {tc.after}}
				return &http.Response{StatusCode: tc.status, Header: header, Body: body}, nil
			})
			c.now = func() time.Time { return now }
			outcome, wait, err := c.send(t.Context(), tc.mode, in, sampleNow.Add(time.Minute), confirmed)
			if calls != 1 || !body.closed || len(tc.body)-raw.Len() > maxFCMResponseBytes+1 {
				t.Error("expected a single request with a bounded, closed response")
			}
			if err != nil || outcome != tc.outcome || wait != tc.minDelay {
				t.Errorf("unexpected result %d, delay %v, error present %t", outcome, wait, err != nil)
			}
		})
	}
}

func TestFCMClientTransportFailure(t *testing.T) {
	c := testFCMClient(t, func(*http.Request) (*http.Response, error) {
		return nil, errors.New("private transport details")
	})
	if result, wait, err := c.send(t.Context(), On, sampleInput(), sampleNow.Add(time.Minute), confirmed); result != fcmRetry || wait != 0 || err != nil {
		t.Fatal("transport failure must return only a retry")
	}
}

func TestFCMClientInterruptedReply(t *testing.T) {
	for _, status := range []int{200, 404} {
		ctx, cancel := context.WithCancel(t.Context())
		c := testFCMClient(t, func(r *http.Request) (*http.Response, error) {
			cancel()
			return &http.Response{StatusCode: status, Body: io.NopCloser(iotest.ErrReader(r.Context().Err()))}, nil
		})
		result, _, err := c.send(ctx, On, sampleInput(), sampleNow.Add(time.Minute), confirmed)
		cancel()
		if status == 200 && (result != fcmSent || err != nil) {
			t.Error("lost acknowledgement during shutdown")
		}
		if status == 404 && (result != fcmUnknown || err != context.Canceled) {
			t.Error("interrupted error details must leave the attempt unfinished")
		}
	}
}

func TestFCMClientTimeoutAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c := testFCMClient(t, func(r *http.Request) (*http.Response, error) {
			deadline, ok := r.Context().Deadline()
			if !ok || time.Until(deadline) != 5*time.Second {
				t.Fatal("missing attempt deadline")
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		if result, _, err := c.send(ctx, On, sampleInput(), sampleNow.Add(time.Minute), confirmed); result != fcmRetry || err != nil {
			t.Fatal("attempt timeout must retry")
		}
		time.AfterFunc(time.Second, cancel)
		if result, _, err := c.send(ctx, On, sampleInput(), sampleNow.Add(time.Minute), confirmed); result != fcmUnknown || err != context.Canceled {
			t.Fatal("caller cancellation must leave the attempt unfinished")
		}
	})
}

func TestFCMClientTTLAfterFinalCheck(t *testing.T) {
	for _, tc := range []struct {
		name         string
		ttl, elapsed time.Duration
		want         string
	}{
		{"slow check", time.Minute, 17 * time.Second, "43s"},
		{"second left", 2 * time.Second, time.Second, "1s"},
		{"under one second", 2 * time.Second, time.Second + time.Nanosecond, "0s"},
		{"one nanosecond left", 2 * time.Second, 2*time.Second - time.Nanosecond, "0s"},
		{"expired", 2 * time.Second, 2 * time.Second, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := sampleNow
			in := sampleInput()
			in.ExpiresAt = now.Add(tc.ttl)
			calls := 0
			c := testFCMClient(t, func(req *http.Request) (*http.Response, error) {
				calls++
				body, err := io.ReadAll(req.Body)
				if err != nil || tc.want == "" || !bytes.Contains(body, []byte(`"ttl":"`+tc.want+`"`)) {
					t.Fatal("wrong TTL at dispatch")
				}
				return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
			})
			c.now = func() time.Time { return now }
			c.timeout = 30 * time.Second
			_, _, err := c.send(t.Context(), On, in, now.Add(time.Minute), func(context.Context) error { now = now.Add(tc.elapsed); return nil })
			if tc.want == "" && (err != errFCMExpired || calls != 0) || tc.want != "" && (err != nil || calls != 1) {
				t.Fatal("unexpected delivery after final check")
			}
		})
	}
}

func TestFCMClientRefreshPreservesPreview(t *testing.T) {
	in := sampleMessage()
	in.Title = `Örnek: "ttl":"10s"`
	in.ExpiresAt = sampleNow.Add(10 * time.Second)
	in.Body = strings.Repeat("🎨", 240)
	in, original := paddedRequest(t, in, 4096)
	now := sampleNow
	c := testFCMClient(t, func(req *http.Request) (*http.Response, error) {
		got, err := io.ReadAll(req.Body)
		want := bytes.Replace(original, []byte(`"ttl":"10s"`), []byte(`"ttl":"9s"`), 1)
		if err != nil || len(got) != 4095 || !bytes.Equal(got, want) || req.ContentLength != int64(len(got)) {
			t.Fatal("refresh changed more than the TTL")
		}
		replay, err := req.GetBody()
		if err != nil {
			t.Fatal("missing request body")
		}
		defer replay.Close()
		if copy, err := io.ReadAll(replay); err != nil || !bytes.Equal(copy, got) {
			t.Fatal("stale request body")
		}
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})
	c.now = func() time.Time { return now }
	out, _, err := c.send(t.Context(), Validate, in, now.Add(time.Minute), func(context.Context) error { now = now.Add(time.Second); return nil })
	if err != nil || out != fcmValidated {
		t.Fatal("unexpected dispatch result")
	}
}

func TestFCMClientChecksAfterTTLRefresh(t *testing.T) {
	for _, tc := range []struct {
		name    string
		elapsed time.Duration
		want    error
	}{
		{"cancelled", time.Second, context.Canceled},
		{"lease", 3 * time.Second, context.DeadlineExceeded},
		{"expired", 2 * time.Second, errFCMExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			in := sampleInput()
			in.ExpiresAt = sampleNow.Add(2 * time.Second)
			c := testFCMClient(t, func(*http.Request) (*http.Response, error) {
				t.Fatal("transport started after refreshed request expired")
				return nil, nil
			})
			reads := 0
			c.now = func() time.Time {
				reads++
				switch reads {
				case 1:
					return sampleNow
				case 2:
					return sampleNow.Add(time.Second)
				}
				if tc.want == context.Canceled {
					cancel()
				}
				return sampleNow.Add(tc.elapsed)
			}
			_, _, err := c.send(ctx, On, in, sampleNow.Add(3*time.Second), confirmed)
			if err != tc.want {
				t.Fatal("missed final dispatch check")
			}
		})
	}
}

func TestFCMClientPreservesAPNsExpiry(t *testing.T) {
	now := sampleNow
	in := sampleMessage()
	in.Platform, in.Unseen = "ios", new(int)
	in.ExpiresAt = now.Add(2 * time.Second)
	want, err := fcmPayload(On, in, now)
	if err != nil {
		t.Fatal(err)
	}
	c := testFCMClient(t, func(req *http.Request) (*http.Response, error) {
		got, err := io.ReadAll(req.Body)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatal("APNs absolute expiry changed")
		}
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})
	c.now = func() time.Time { return now }
	out, _, err := c.send(t.Context(), On, in, now.Add(time.Minute), func(context.Context) error { now = now.Add(1500 * time.Millisecond); return nil })
	if err != nil || out != fcmSent {
		t.Fatal("unexpected APNs result")
	}
}
