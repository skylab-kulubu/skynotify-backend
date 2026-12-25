package push

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	fcmTokenURL     = "https://oauth2.googleapis.com/token"
	fcmScope        = "https://www.googleapis.com/auth/firebase.messaging"
	fcmGrant        = "urn:ietf:params:oauth:grant-type:jwt-bearer"
	fcmRefreshEarly = time.Minute
	fcmTimeout      = 15 * time.Second // one request
)

var (
	errFCMAccount  = errors.New("invalid FCM service account")
	errFCMAuth     = errors.New("FCM authorization unavailable")
	fcmServiceName = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	fcmKeyID       = regexp.MustCompile(`^[0-9a-f]{40}$`)
	fcmBearer      = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)
)

type fcmProvider struct {
	email, keyID, endpoint string
	key                    *rsa.PrivateKey
	base                   http.RoundTripper
	gate                   chan struct{}
	cached                 *fcmAccess
}

type fcmAccess struct {
	value    string
	expires  time.Time
	rejected atomic.Bool
}

// NewFCMProvider validates a dedicated service account without accessing
// the network or ambient credentials. The worker prepares one transport
// before its final device lookup. RoundTrip cannot start a token refresh.
func NewFCMProvider(projectID, raw string) (func(context.Context) (http.RoundTripper, error), error) {
	p, err := newFCMProvider(projectID, raw, newFCMTransport())
	if err != nil {
		return nil, err
	}
	return p.prepare, nil
}

// newFCMTransport keeps one HTTP/2 connection between deliveries. A dead one
// (the network dropped it without a word) does not answer the ping and is
// closed, instead of timing every later request out.
func newFCMTransport() *http.Transport {
	return &http.Transport{
		ForceAttemptHTTP2: true, TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second,
		ResponseHeaderTimeout: fcmTimeout,
		HTTP2:                 &http.HTTP2Config{SendPingTimeout: 10 * time.Second, PingTimeout: 5 * time.Second, WriteByteTimeout: 10 * time.Second},
	}
}

func newFCMProvider(projectID, raw string, base http.RoundTripper) (*fcmProvider, error) {
	if base == nil || !fcmServiceName.MatchString(projectID) || len(raw) > 64<<10 {
		return nil, errFCMAccount
	}
	raw = strings.TrimSpace(raw)
	data := []byte(raw)
	if !strings.HasPrefix(raw, "{") {
		decoded, err := base64.StdEncoding.Strict().DecodeString(raw)
		if err != nil {
			return nil, errFCMAccount
		}
		data = decoded
	}
	// Project, token endpoint and account type must agree. No fields from
	// the JSON can select an issuer to impersonate, scope or network host.
	var fields map[string]string
	if json.Unmarshal(data, &fields) != nil || fields["type"] != "service_account" || fields["project_id"] != projectID ||
		fields["token_uri"] != fcmTokenURL || !fcmKeyID.MatchString(fields["private_key_id"]) {
		return nil, errFCMAccount
	}
	if domain, ok := fields["universe_domain"]; ok && domain != "googleapis.com" {
		return nil, errFCMAccount
	}
	account, ok := strings.CutSuffix(fields["client_email"], "@"+projectID+".iam.gserviceaccount.com")
	if !ok || !fcmServiceName.MatchString(account) {
		return nil, errFCMAccount
	}
	keyPEM := strings.TrimSpace(fields["private_key"])
	block, rest := pem.Decode([]byte(keyPEM))
	if block == nil || block.Type != "PRIVATE KEY" || len(block.Headers) != 0 || len(rest) != 0 ||
		!strings.HasPrefix(keyPEM, "-----BEGIN PRIVATE KEY-----") || strings.Count(keyPEM, "-----BEGIN ") != 1 {
		return nil, errFCMAccount
	}
	key, err := jwt.ParseRSAPrivateKeyFromPEM([]byte(keyPEM))
	if err != nil || key.N.BitLen() < 2048 || key.N.BitLen() > 4096 || key.Validate() != nil {
		return nil, errFCMAccount
	}
	return &fcmProvider{
		email: fields["client_email"], keyID: fields["private_key_id"], key: key,
		endpoint: "https://fcm.googleapis.com/v1/projects/" + projectID + "/messages:send",
		base:     base, gate: make(chan struct{}, 1),
	}, nil
}

func (p *fcmProvider) prepare(ctx context.Context) (http.RoundTripper, error) {
	select {
	case p.gate <- struct{}{}:
		defer func() { <-p.gate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	token := p.cached
	if token == nil || token.rejected.Load() || !time.Now().Add(fcmRefreshEarly).Before(token.expires) {
		refreshed, err := p.exchange(ctx)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, errFCMAuth
		}
		token = refreshed
		p.cached = token
	}
	return &fcmAuthorized{lifetime: ctx, endpoint: p.endpoint, base: p.base, token: token}, nil
}

// Only the FCM service-account grant. Post directly through the transport
// so redirects cannot forward an assertion. Never return response text.
func (p *fcmProvider) exchange(ctx context.Context) (*fcmAccess, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	now := time.Now()
	assertion := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": p.email, "aud": fcmTokenURL, "scope": fcmScope, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
	})
	assertion.Header["kid"] = p.keyID
	signed, err := assertion.SignedString(p.key)
	if err != nil {
		return nil, errFCMAuth
	}
	form := url.Values{"grant_type": {fcmGrant}, "assertion": {signed}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fcmTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, errFCMAuth
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if ctx.Err() != nil {
		return nil, errFCMAuth
	}
	resp, err := p.base.RoundTrip(req)
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close()
	}
	if err != nil || resp == nil || resp.Body == nil || resp.StatusCode != http.StatusOK {
		return nil, errFCMAuth
	}
	const limit = 16 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var result struct {
		Access  string `json:"access_token"`
		Type    string `json:"token_type"`
		Seconds int    `json:"expires_in"`
	}
	if err != nil || len(body) > limit || json.Unmarshal(body, &result) != nil ||
		!strings.EqualFold(result.Type, "Bearer") || !fcmBearer.MatchString(result.Access) || result.Seconds <= 0 || result.Seconds > 3600 {
		return nil, errFCMAuth
	}
	expiry := now.Add(time.Duration(result.Seconds) * time.Second)
	if !time.Now().Add(fcmRefreshEarly).Before(expiry) {
		return nil, errFCMAuth
	}
	return &fcmAccess{value: result.Access, expires: expiry}, nil
}

type fcmAuthorized struct {
	lifetime context.Context
	endpoint string
	base     http.RoundTripper
	token    *fcmAccess
}

func (a *fcmAuthorized) RoundTrip(r *http.Request) (*http.Response, error) {
	if r == nil || r.URL == nil || r.Method != http.MethodPost || r.URL.String() != a.endpoint ||
		r.Host != "fcm.googleapis.com" || r.RequestURI != "" || r.URL.Opaque != "" ||
		r.Context().Err() != nil || a.lifetime.Err() != nil || a.token.rejected.Load() ||
		!time.Now().Before(a.token.expires) {
		if r != nil && r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, errFCMAuth
	}
	req := r.Clone(r.Context())
	req.Header.Set("Authorization", "Bearer "+a.token.value)
	resp, err := a.base.RoundTrip(req)
	if err != nil || resp == nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, errFCMAuth
	}
	if resp.StatusCode == http.StatusUnauthorized && resp.Body != nil {
		// Apple refusing Firebase's APNs key is a 401 too, but a new token
		// would not change it. What is read here is given back to the caller.
		head, _ := io.ReadAll(io.LimitReader(resp.Body, maxFCMResponseBytes+1))
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(head), resp.Body), resp.Body}
		if fcmErrorCode(head) != "THIRD_PARTY_AUTH_ERROR" {
			a.token.rejected.Store(true)
		}
	}
	resp.Request = r
	return resp, nil
}
