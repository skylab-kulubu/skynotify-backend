// Package coremembers asks core who a person is (POST /v1/members/resolve;
// core docs/club-members.md), with SkyNotify's service account token. The
// Erasure command asks it whether core is erasing the person when
// SkyNotify's own record does not say so yet (accessgate.ErasureCheck), as
// SkyMail asks. The permission is core's members:read on SkyNotify's service
// account (e-skylab-keycloak); without it core answers 403 and the command
// waits for core's event instead.
package coremembers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/skylab-kulubu/skykit-go/obs"
	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
)

// ResolvePath is core's member read.
const ResolvePath = "/v1/members/resolve"

const (
	// maxAnswer bounds what is read of an answer about one person.
	maxAnswer = 64 << 10
	// maxProblem bounds what is read of a refusal for its code.
	maxProblem = 4 << 10
)

// codePattern is the shape of core's problem codes: a refusal's code is kept
// only when it is one, never free text.
var codePattern = regexp.MustCompile(`^[a-z][a-z0-9_.]{0,79}$`)

// TokenSource is SkyNotify's service account token (KEYCLOAK_SERVICE_CLIENT_ID).
type TokenSource interface {
	ServiceToken(ctx context.Context) (string, error)
}

// Client asks core at its base address (CORE_URL).
type Client struct {
	base   string
	tokens TokenSource
	http   *http.Client
}

// NewClient asks core at coreURL; nil when coreURL is empty (no core to
// ask). A nil client is an http.Client with obs.Transport (the request's
// X-Request-Id and traceparent go on to core) and a 10 second timeout.
func NewClient(coreURL string, tokens TokenSource, client *http.Client) *Client {
	if strings.TrimSpace(coreURL) == "" || tokens == nil {
		return nil
	}
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second, Transport: obs.Transport(nil)}
	}
	return &Client{base: strings.TrimRight(coreURL, "/"), tokens: tokens, http: client}
}

// StatusError is core answering something other than 200: its status and
// problem code. Never a person.
type StatusError struct {
	Status int
	Code   string
}

func (e *StatusError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("members resolve: core answered %d %s", e.Status, e.Code)
	}
	return fmt.Sprintf("members resolve: core answered %d", e.Status)
}

// Member asks core about sub (a lower-case subject). Any error is no answer,
// and names nobody.
func (c *Client) Member(ctx context.Context, sub string) (accessgate.Member, error) {
	if c == nil {
		return accessgate.Member{}, errors.New("members resolve: no core")
	}
	token, err := c.tokens.ServiceToken(ctx)
	if err != nil {
		return accessgate.Member{}, errors.New("members resolve: no service token")
	}
	raw, err := json.Marshal(map[string][]string{"subs": {sub}})
	if err != nil {
		return accessgate.Member{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+ResolvePath, bytes.NewReader(raw))
	if err != nil {
		return accessgate.Member{}, errors.New("members resolve: the request could not be built")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		// The error names the URL, never the body: still, only its kind.
		return accessgate.Member{}, errors.New("members resolve: core did not answer")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		refused := &StatusError{Status: resp.StatusCode}
		var problem struct {
			Code string `json:"code"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, maxProblem)).Decode(&problem) == nil && codePattern.MatchString(problem.Code) {
			refused.Code = problem.Code
		}
		return accessgate.Member{}, refused
	}
	var answer struct {
		Results *[]struct {
			Sub     string `json:"sub"`
			Found   *bool  `json:"found"`
			Erasing bool   `json:"erasing"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(&answer); err != nil || answer.Results == nil {
		return accessgate.Member{}, errors.New("members resolve: core's answer is not the contract's JSON")
	}
	results := *answer.Results
	if len(results) != 1 || results[0].Sub != sub || results[0].Found == nil {
		return accessgate.Member{}, errors.New("members resolve: core did not answer about the person asked about")
	}
	return accessgate.Member{Found: *results[0].Found, Erasing: results[0].Erasing}, nil
}
