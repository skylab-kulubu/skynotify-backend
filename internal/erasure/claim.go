package erasure

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/skylab-kulubu/skykit-go/obs"
	"github.com/skylab-kulubu/skynotify-backend/internal/coremembers"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// A response, token error or URL may name the person. Only these outcomes
// leave the client.
var (
	ErrNotLive     = errors.New("erasure claim is no longer live")
	ErrRejected    = errors.New("erasure claim rejected")
	ErrUnavailable = errors.New("erasure claim unavailable")
	// ErrUnknown is a rejection: core holds no such request (404).
	ErrUnknown = fmt.Errorf("%w: unknown request", ErrRejected)
)

// Client reads addresses from core for an unfinished step only. The caller
// holds the request lock and has checked for a receipt first.
type Client struct {
	base   string
	tokens coremembers.TokenSource
	http   *http.Client
}

func NewClient(base string, tokens coremembers.TokenSource, transport http.RoundTripper) *Client {
	if strings.TrimSpace(base) == "" || tokens == nil {
		return nil
	}
	if transport == nil {
		transport = obs.Transport(nil)
	}
	return &Client{base: strings.TrimRight(base, "/"), tokens: tokens, http: &http.Client{
		Timeout: 10 * time.Second, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Known is nil when core holds the request, open or finished. ErrUnknown is
// another environment's request, or none: nothing is erased for it here.
func (c *Client) Known(ctx context.Context, command database.AccountErasure) error {
	if _, err := c.Emails(ctx, command); err != nil && !errors.Is(err, ErrNotLive) {
		return err
	}
	return nil
}

func (c *Client) Emails(ctx context.Context, command database.AccountErasure) ([]string, error) {
	if c == nil {
		return nil, ErrUnavailable
	}
	token, err := c.tokens.ServiceToken(ctx)
	if err != nil || strings.TrimSpace(token) == "" {
		return nil, ErrUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/v1/account-erasures/"+command.RequestID.String(), nil)
	if err != nil {
		return nil, ErrUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusGone:
		return nil, ErrNotLive
	case resp.StatusCode == http.StatusNotFound:
		return nil, ErrUnknown
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusRequestTimeout, resp.StatusCode == http.StatusTooManyRequests, resp.StatusCode >= 500:
		return nil, ErrUnavailable
	case resp.StatusCode != http.StatusOK:
		return nil, ErrRejected
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	if err != nil {
		return nil, ErrUnavailable
	}
	answer, ok := ParseCommand(resp.Header.Get("Content-Type"), body)
	if !ok || command.RequestID != answer.RequestID || command.Subject != answer.Subject {
		return nil, ErrRejected
	}
	return answer.Emails, nil
}
