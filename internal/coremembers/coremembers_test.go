package coremembers_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
	"github.com/skylab-kulubu/skynotify-backend/internal/coremembers"
)

const sub = "5f7c2a8e-0000-4000-8000-000000000001"

type tokens struct{ err error }

func (t tokens) ServiceToken(context.Context) (string, error) { return "service-token", t.err }

// One question about one person, with the service account's token; the
// answer is core's found and erasing. Anything off the contract, another
// status or a token that cannot be had is an error naming nobody.
func TestMember(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		tokens tokens
		want   accessgate.Member
		err    string
	}{
		"erasing":            {status: 200, body: `{"results":[{"sub":"` + sub + `","found":true,"erasing":true}]}`, want: accessgate.Member{Found: true, Erasing: true}},
		"live":               {status: 200, body: `{"results":[{"sub":"` + sub + `","found":true,"erasing":false,"member":true,"firstName":"Deniz"}]}`, want: accessgate.Member{Found: true}},
		"gone":               {status: 200, body: `{"results":[{"sub":"` + sub + `","found":false}]}`, want: accessgate.Member{}},
		"no found":           {status: 200, body: `{"results":[{"sub":"` + sub + `"}]}`, err: "did not answer about"},
		"someone else":       {status: 200, body: `{"results":[{"sub":"5f7c2a8e-0000-4000-8000-000000000002","found":true}]}`, err: "did not answer about"},
		"no results":         {status: 200, body: `{}`, err: "contract"},
		"role missing":       {status: 403, body: `{"code":"members_role_missing","detail":"` + sub + `"}`, err: "403 members_role_missing"},
		"free text code":     {status: 503, body: `{"code":"Deniz Yılmaz"}`, err: "core answered 503"},
		"no service token":   {tokens: tokens{err: errors.New("keycloak down")}, err: "no service token"},
		"not json at all":    {status: 200, body: `<html>`, err: "contract"},
		"two people for one": {status: 200, body: `{"results":[{"sub":"` + sub + `","found":true},{"sub":"` + sub + `","found":true}]}`, err: "did not answer about"},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				var asked struct {
					Subs []string `json:"subs"`
				}
				if r.Method != http.MethodPost || r.URL.Path != "/v1/members/resolve" || r.Header.Get("Authorization") != "Bearer service-token" ||
					json.Unmarshal(raw, &asked) != nil || len(asked.Subs) != 1 || asked.Subs[0] != sub {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(server.Close)
			client := coremembers.NewClient(server.URL+"/", tc.tokens, nil)
			got, err := client.Member(context.Background(), sub)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) || strings.Contains(err.Error(), sub) || strings.Contains(err.Error(), "Deniz") {
					t.Fatalf("err = %v, want one with %q naming nobody", err, tc.err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("member = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
	if coremembers.NewClient("", tokens{}, nil) != nil {
		t.Fatal("a client without CORE_URL")
	}
	var none *coremembers.Client
	if _, err := none.Member(context.Background(), sub); err == nil {
		t.Fatal("no client answered")
	}
}
