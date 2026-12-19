package push

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"time"
)

const maxFCMResponseBytes = 64 << 10

var (
	errFCMClient = errors.New("invalid FCM client configuration")
	// Keep the project in one path segment. No caller supplies the host.
	fcmProject = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
)

type fcmClient struct {
	endpoint  string
	transport http.RoundTripper
	timeout   time.Duration
	now       func() time.Time
}

func newFCMClient(projectID string, transport http.RoundTripper, timeout time.Duration) (*fcmClient, error) {
	if !fcmProject.MatchString(projectID) || transport == nil || timeout <= 0 {
		return nil, errFCMClient
	}
	return &fcmClient{
		endpoint:  "https://fcm.googleapis.com/v1/projects/" + projectID + "/messages:send",
		transport: transport,
		timeout:   timeout,
		now:       time.Now,
	}, nil
}

// send makes one attempt. The caller owns retries and the lease. Only local
// errors and caller cancellation escape: a transport error can contain the
// request, and a server error can echo its contents.
func (c *fcmClient) send(ctx context.Context, mode Mode, in fcmInput, leaseUntil time.Time) (fcmOutcome, time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return fcmUnknown, 0, err
	}
	// Start the attempt budget before preparing the payload. In particular,
	// fitting a preview must not extend the delivery's lifetime.
	start := time.Now()
	now := c.now()
	deadline := start.Add(min(c.timeout, in.ExpiresAt.Sub(now), leaseUntil.Sub(now)))
	attempt, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	payload, err := fcmPayload(mode, in, now)
	if err != nil {
		return fcmUnknown, 0, err
	}
	req, err := http.NewRequestWithContext(attempt, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return fcmUnknown, 0, errFCMClient
	}
	req.Header.Set("Content-Type", "application/json")
	ready := c.now()
	if err := ctx.Err(); err != nil {
		return fcmUnknown, 0, err
	}
	// The lease may have ended while fitting the request, even if its
	// context timer has not fired yet. It never changes the device TTL.
	if !ready.Before(leaseUntil) {
		return fcmUnknown, 0, context.DeadlineExceeded
	}
	if !ready.Before(in.ExpiresAt) {
		return fcmUnknown, 0, errFCMExpired
	}
	if attempt.Err() != nil || ready.Sub(now) >= c.timeout {
		return fcmRetry, 0, nil
	}
	// RoundTrip has no default transport and does not follow redirects.
	resp, err := c.transport.RoundTrip(req)
	if resp != nil && resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil || resp == nil {
		if err := ctx.Err(); err != nil {
			return fcmUnknown, 0, err
		}
		outcome, wait := classifyFCM(mode, in.Platform, 0, nil, "", c.now())
		return outcome, wait, nil
	}

	// A status and Retry-After stand on their own. Never infer a device
	// deletion or an Apple error from a partial or oversized body.
	var body []byte
	if resp.Body != nil {
		body, err = io.ReadAll(io.LimitReader(resp.Body, maxFCMResponseBytes+1))
		if err != nil || len(body) > maxFCMResponseBytes {
			body = nil
		}
	}
	outcome, wait := classifyFCM(mode, in.Platform, resp.StatusCode, body, resp.Header.Get("Retry-After"), c.now())
	// A 200 already acknowledges the request. If shutdown instead cut off
	// details needed to classify the reply, leave it to the lease.
	if outcome == fcmUnknown && err != nil && ctx.Err() != nil {
		return fcmUnknown, 0, ctx.Err()
	}
	return outcome, wait, nil
}
