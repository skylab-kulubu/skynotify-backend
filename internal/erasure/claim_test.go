package erasure

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

type tokenSource string

func (t tokenSource) ServiceToken(context.Context) (string, error) { return string(t), nil }

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestClaim(t *testing.T) {
	const subject = "5f7c2a8e-0000-4000-8000-000000000001"
	const address = "claim@example.invalid"
	id := uuid.New()
	cmd := database.AccountErasure{RequestID: id, Subject: subject}
	good := `{"request_id":"` + id.String() + `","subject_id":"` + subject + `","emails":["` + address + `"]}`
	for name, tc := range map[string]struct {
		status int
		body   string
		want   error
	}{
		"ok":                {200, good, nil},
		"not live":          {410, good, ErrNotLive},
		"missing":           {404, good, ErrUnknown},
		"missing, refused":  {404, good, ErrRejected},
		"forbidden":         {403, good, ErrRejected},
		"retry":             {503, good, ErrUnavailable},
		"budget":            {429, good, ErrUnavailable},
		"network":           {0, good, ErrUnavailable},
		"redirect":          {302, good, ErrRejected},
		"different request": {200, strings.Replace(good, id.String(), uuid.NewString(), 1), ErrRejected},
		"different subject": {200, strings.Replace(good, subject, uuid.NewString(), 1), ErrRejected},
		"unknown key":       {200, strings.Replace(good, `"emails"`, `"x":1,"emails"`, 1), ErrRejected},
		"duplicate":         {200, strings.Replace(good, `"emails"`, `"emails":[],"emails"`, 1), ErrRejected},
		"too many":          {200, strings.Replace(good, `"`+address+`"`, `"a@b","c@d","e@f","g@h"`, 1), ErrRejected},
		"not an address":    {200, strings.Replace(good, address, "bad", 1), ErrRejected},
		"oversized":         {200, good + strings.Repeat(" ", MaxBody), ErrRejected},
		"trailing data":     {200, good + good, ErrRejected},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			transport := roundTrip(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.Method != "GET" || req.URL.String() != "https://core.invalid/v1/account-erasures/"+id.String() || req.Header.Get("Authorization") != "Bearer synthetic" || req.Body != nil {
					t.Fatal("unexpected claim request")
				}
				if tc.status == 0 {
					return nil, errors.New(good)
				}
				h := make(http.Header)
				h.Set("Content-Type", "application/json")
				h.Set("Location", "https://elsewhere.invalid/")
				return &http.Response{StatusCode: tc.status, Header: h, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			client := NewClient("https://core.invalid/", tokenSource("synthetic"), transport)
			got, err := client.Emails(t.Context(), cmd)
			if calls != 1 || !errors.Is(err, tc.want) {
				t.Fatal("claim result or call count")
			}
			if err != nil {
				if len(got) != 0 || strings.Contains(err.Error(), address) || strings.Contains(err.Error(), subject) {
					t.Fatal("private claim response escaped")
				}
			} else if len(got) != 1 || got[0] != address {
				t.Fatal("addresses did not match")
			}
		})
	}
	for _, client := range []*Client{nil, NewClient("", tokenSource("synthetic"), nil), NewClient("https://core.invalid", nil, nil), NewClient("https://core.invalid", tokenSource(""), nil)} {
		if _, err := client.Emails(t.Context(), cmd); !errors.Is(err, ErrUnavailable) {
			t.Fatal("no claim without service credentials")
		}
	}
}

// A finished request is core's as much as an open one; one core does not
// hold, or does not answer for, is not taken for it.
func TestKnownRequest(t *testing.T) {
	cmd := database.AccountErasure{RequestID: uuid.New(), Subject: "5f7c2a8e-0000-4000-8000-000000000001"}
	open := `{"request_id":"` + cmd.RequestID.String() + `","subject_id":"` + cmd.Subject + `","emails":[]}`
	for status, want := range map[int]error{200: nil, 410: nil, 404: ErrUnknown, 403: ErrRejected, 429: ErrUnavailable, 503: ErrUnavailable} {
		client := NewClient("https://core.invalid", tokenSource("synthetic"), roundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(open))}, nil
		}))
		if err := client.Known(t.Context(), cmd); !errors.Is(err, want) || (err == nil) != (want == nil) {
			t.Errorf("%d: %v, want %v", status, err, want)
		}
		if err := client.Known(t.Context(), cmd); status != 404 && errors.Is(err, ErrUnknown) {
			t.Errorf("%d is taken for an unknown request", status)
		}
	}
	var none *Client
	if err := none.Known(t.Context(), cmd); !errors.Is(err, ErrUnavailable) {
		t.Errorf("no client: %v", err)
	}
}

func TestHTTPCommandKeepsRequestSpelling(t *testing.T) {
	const input = `{"request_id":"0193A1B2-0000-7000-8000-000000000008","subject_id":"5f7c2a8e-0000-4000-8000-000000000001","emails":[]}`
	cmd, ok := ParseCommand("application/json", []byte(input))
	if !ok || cmd.RequestID.String() != "0193a1b2-0000-7000-8000-000000000008" {
		t.Fatal("legacy HTTP request ID was not normalized")
	}
}
