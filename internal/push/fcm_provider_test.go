package push

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

type providerTrip func(*http.Request) (*http.Response, error)

func (f providerTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	return f(r)
}

const providerProject = "example-project"
const providerTarget = "https://fcm.googleapis.com/v1/projects/example-project/messages:send"

// Every test uses a throwaway in-memory key, never environment credentials.
func providerAccount(t *testing.T) (map[string]string, *rsa.PublicKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal("generate synthetic key")
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal("encode synthetic key")
	}
	return map[string]string{
		"type": "service_account", "project_id": providerProject, "client_email": "sender@example-project.iam.gserviceaccount.com",
		"token_uri": fcmTokenURL, "private_key_id": strings.Repeat("a", 40),
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded})),
	}, &key.PublicKey
}

func providerJSON(t *testing.T, fields map[string]string) string {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal("encode synthetic account")
	}
	return string(raw)
}

func providerReply(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}
}

func TestFCMProviderConfig(t *testing.T) {
	fields, _ := providerAccount(t)
	raw := providerJSON(t, fields)
	for _, cfg := range []string{raw, base64.StdEncoding.EncodeToString([]byte(raw))} {
		if prepare, err := NewFCMProvider(providerProject, cfg); err != nil || prepare == nil {
			t.Fatal("valid local configuration rejected")
		}
	}
	for field, value := range map[string]string{
		"type": "external_account", "project_id": "other-project", "client_email": "sender@other-project.iam.gserviceaccount.com",
		"private_key_id": "invalid", "private_key": "private diagnostic", "token_uri": "https://example.org/redirect", "universe_domain": "example.org",
	} {
		original, present := fields[field]
		fields[field] = value
		if prepare, err := NewFCMProvider(providerProject, providerJSON(t, fields)); err != errFCMAccount || prepare != nil {
			t.Errorf("invalid %s accepted or exposed", field)
		}
		if present {
			fields[field] = original
		} else {
			delete(fields, field)
		}
	}
	if _, err := NewFCMProvider("bad/path", raw); err != errFCMAccount {
		t.Fatal("invalid project accepted")
	}
}

func TestFCMProviderGrantAndRefresh(t *testing.T) {
	fields, pub := providerAccount(t)
	raw := providerJSON(t, fields)
	synctest.Test(t, func(t *testing.T) {
		tokens, sends := 0, 0
		transport := providerTrip(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodPost {
				t.Fatal("wrong method")
			}
			switch r.URL.String() {
			case fcmTokenURL:
				tokens++
				if r.Header.Get("Authorization") != "" || r.ParseForm() != nil || len(r.PostForm) != 2 || r.PostForm.Get("grant_type") != fcmGrant {
					t.Fatal("wrong grant")
				}
				token, err := jwt.Parse(r.PostForm.Get("assertion"), func(*jwt.Token) (any, error) { return pub, nil }, jwt.WithValidMethods([]string{"RS256"}), jwt.WithAudience(fcmTokenURL), jwt.WithIssuer(fields["client_email"]), jwt.WithExpirationRequired())
				if err != nil || !token.Valid || token.Header["kid"] != fields["private_key_id"] {
					t.Fatal("invalid assertion")
				}
				claims := token.Claims.(jwt.MapClaims)
				if claims["scope"] != "https://www.googleapis.com/auth/firebase.messaging" || len(claims) != 5 {
					t.Fatal("wrong scope or delegated claims")
				}
				return providerReply(200, `{"access_token":"example","token_type":"Bearer","expires_in":3600}`), nil
			case providerTarget:
				sends++
				if r.Header.Get("Authorization") != "Bearer example" {
					t.Fatal("missing authorization")
				}
				if sends == 1 {
					return providerReply(401, ""), nil
				}
				return providerReply(200, ""), nil
			default:
				t.Fatal("request escaped allowed endpoints")
				return nil, nil
			}
		})
		p, err := newFCMProvider(providerProject, raw, transport)
		if err != nil || tokens != 0 {
			t.Fatal("unexpected initialization")
		}
		send := func() {
			tr, err := p.prepare(t.Context())
			if err != nil {
				t.Fatal("prepare failed")
			}
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, providerTarget, strings.NewReader("{}"))
			resp, err := tr.RoundTrip(req)
			if err != nil {
				t.Fatal("send failed")
			}
			resp.Body.Close()
			if req.Header.Get("Authorization") != "" || resp.Request.Header.Get("Authorization") != "" {
				t.Fatal("authorization escaped transport")
			}
		}
		send()
		send()
		time.Sleep(58 * time.Minute)
		send()
		if tokens != 2 {
			t.Fatal("cache or 401 invalidation failed")
		}
		time.Sleep(time.Minute)
		send()
		if tokens != 3 || sends != 4 {
			t.Fatal("early refresh failed")
		}
	})
}

// Apple refusing Firebase's APNs key says nothing about the access token: only
// a bare 401 asks for a new one. The caller still reads the whole reply.
func TestFCMProviderKeepsTheTokenOnAnAppleError(t *testing.T) {
	const apple = `{"error":{"details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"THIRD_PARTY_AUTH_ERROR"}]}}`
	fields, _ := providerAccount(t)
	tokens, reply := 0, ""
	p, err := newFCMProvider(providerProject, providerJSON(t, fields), providerTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() == fcmTokenURL {
			tokens++
			return providerReply(200, `{"access_token":"example","token_type":"Bearer","expires_in":3600}`), nil
		}
		return providerReply(401, reply), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		reply  string
		tokens int // asked for by the time this one is sent
	}{{apple, 1}, {apple, 1}, {`{"error":{"status":"UNAUTHENTICATED"}}`, 1}, {apple, 2}, {apple, 2}} {
		reply = tc.reply
		tr, err := p.prepare(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, providerTarget, nil)
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || string(body) != tc.reply || tokens != tc.tokens {
			t.Fatalf("read %q, error %v, after %d tokens, want %d", body, err, tokens, tc.tokens)
		}
	}
}

func TestFCMProviderBoundaries(t *testing.T) {
	fields, _ := providerAccount(t)
	calls := 0
	p, err := newFCMProvider(providerProject, providerJSON(t, fields), providerTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != fcmTokenURL {
			t.Fatal("unexpected send")
		}
		return providerReply(200, `{"access_token":"example","token_type":"Bearer","expires_in":3600}`), nil
	}))
	if err != nil {
		t.Fatal("prepare account")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tr, err := p.prepare(ctx)
	if err != nil {
		t.Fatal("token setup")
	}
	for _, target := range []string{"https://example.org/", providerTarget + "?other=1", strings.Replace(providerTarget, providerProject, "other-project", 1)} {
		r, _ := http.NewRequestWithContext(ctx, http.MethodPost, target, nil)
		if _, err := tr.RoundTrip(r); err != errFCMAuth {
			t.Fatal("request for another target")
		}
	}
	r, _ := http.NewRequestWithContext(ctx, http.MethodPost, providerTarget, nil)
	r.Host = "example.org"
	if _, err := tr.RoundTrip(r); err != errFCMAuth {
		t.Fatal("host override")
	}
	cancel()
	if _, err := p.prepare(ctx); err != context.Canceled {
		t.Fatal("cancelled setup")
	}
	r, _ = http.NewRequestWithContext(t.Context(), http.MethodPost, providerTarget, nil)
	if _, err := tr.RoundTrip(r); err != errFCMAuth || calls != 1 {
		t.Fatal("transport outlived worker")
	}
}

func TestFCMProviderTokenFailure(t *testing.T) {
	fields, _ := providerAccount(t)
	raw := providerJSON(t, fields)
	for _, tc := range []struct {
		code int
		body string
	}{
		{0, ""}, {307, "private"}, {400, "private"}, {200, strings.Repeat("x", 17000)},
		{200, `{"access_token":"example","token_type":"Bearer","expires_in":10}`},
		{200, `{"access_token":"example\nprivate","token_type":"Bearer","expires_in":3600}`},
		{200, `{"access_token":"example","token_type":"other","expires_in":3600}`},
	} {
		calls := 0
		p, err := newFCMProvider(providerProject, raw, providerTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			if tc.code == 0 {
				return nil, errors.New("private")
			}
			resp := providerReply(tc.code, tc.body)
			resp.Header = http.Header{"Location": {"https://example.org/"}}
			return resp, nil
		}))
		if err != nil {
			t.Fatal("invalid fixture")
		}
		if tr, err := p.prepare(t.Context()); err != errFCMAuth || tr != nil || calls != 1 {
			t.Fatal("token endpoint failure leaked or retried")
		}
	}
}

func TestFCMProviderCancelledExchange(t *testing.T) {
	fields, _ := providerAccount(t)
	raw := providerJSON(t, fields)
	synctest.Test(t, func(t *testing.T) {
		entered := make(chan struct{})
		calls := 0
		p, err := newFCMProvider(providerProject, raw, providerTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			close(entered)
			<-r.Context().Done()
			return nil, r.Context().Err()
		}))
		if err != nil {
			t.Fatal("invalid fixture")
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan error, 2)
		go func() { _, err := p.prepare(ctx); result <- err }()
		<-entered
		go func() { _, err := p.prepare(ctx); result <- err }()
		synctest.Wait()
		cancel()
		for range 2 {
			if <-result != context.Canceled {
				t.Fatal("setup ignored cancellation")
			}
		}
		if calls != 1 || p.cached != nil {
			t.Fatal("extra exchange or cache after shutdown")
		}
	})
}
