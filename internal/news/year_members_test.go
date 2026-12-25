package news

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const season = "2a000000-0000-4000-8000-000000002627"

// yearAnswer is a page of a year's members as core writes it.
func yearAnswer(seasonID, label string) string {
	return `{"items":[{"userId":"u1","email":"a@example.org","name":"A","categories":["club:duyuru"],"via":"member","reason":"` + label + ` yılı üyesi olduğun için","categoryLabel":"Kulüp geneli · Duyurular","unsubscribeUrl":"https://core.example/u?t=1"}],
		"next":null,"counts":{"members":1,"followers":0,"total":1},"skipped":{"noAccount":5},"year":{"seasonId":"` + seasonID + `","label":"` + label + `"}}`
}

// coreAnswering is a core that answers every question with one answer, and
// the bodies it was asked with.
func coreAnswering(t *testing.T, status int, answer string) (*Core, *[]string) {
	t.Helper()
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(server.Close)
	return NewCore(server.URL, token("servis"), nil), &bodies
}

// A year's members are asked for by the year, and the answer names it; core's
// number of those without an account comes through.
func TestCoreReadsAYearsMembers(t *testing.T) {
	core, bodies := coreAnswering(t, http.StatusOK, yearAnswer(season, "2026–2027"))
	asked := AudienceRequest{Type: AudienceTypeYearMembers, SeasonID: season, NewsKind: KindAnnouncement, Visibility: AudiencePublic}
	audience, err := core.Resolve(context.Background(), asked)
	if err != nil {
		t.Fatal(err)
	}
	if len(audience.People) != 1 || audience.Skipped.NoAccount != 5 || audience.Year == nil || *audience.Year != (Year{SeasonID: season, Label: "2026–2027"}) {
		t.Fatalf("audience = %+v", audience)
	}
	if want := `{"type":"year_members","seasonId":"` + season + `","newsKind":"duyuru","visibility":"herkes"}`; (*bodies)[0] != want {
		t.Errorf("core was asked %s, want %s", (*bodies)[0], want)
	}
	asked.SeasonID = ""
	counted, err := core.Count(context.Background(), asked)
	if err != nil || counted.Year == nil || counted.Year.SeasonID != season || counted.People != nil {
		t.Fatalf("count without a year = %+v %v", counted, err)
	}
}

// Members of the year without an account come without a user id and without
// core's link, counted beside the members. They are asked for in the query, by
// a count too: a core from before them refuses a body field it does not know.
// Such a core says nothing of them, and none is made up.
func TestCoreNamesTheMembersWithoutAnAccount(t *testing.T) {
	var queries []string
	answer := `{"items":[{"email":"elif@example.org","name":"Elif","categories":["club:duyuru"],"via":"member","reason":"2026–2027 yılı üyesi olduğun için","categoryLabel":"Kulüp geneli · Duyurular"}],
		"next":null,"counts":{"members":0,"followers":0,"withoutAccount":1,"total":1},"skipped":{"noAccount":0}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query().Get("withoutAccount"))
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(server.Close)
	core := NewCore(server.URL, token("servis"), nil)
	asked := AudienceRequest{Type: AudienceTypeMembers, NewsKind: KindAnnouncement, Visibility: AudiencePublic}
	audience, err := core.Resolve(context.Background(), asked)
	if err != nil {
		t.Fatal(err)
	}
	if len(audience.People) != 1 || audience.People[0].UserID != "" || audience.People[0].UnsubscribeURL != "" || audience.People[0].Email != "elif@example.org" ||
		audience.Counts != (Counts{WithoutAccount: 1, Total: 1}) {
		t.Fatalf("audience = %+v", audience)
	}
	if counted, err := core.Count(context.Background(), asked); err != nil || counted.Counts.WithoutAccount != 1 {
		t.Fatalf("count = %+v %v", counted, err)
	}
	if len(queries) != 2 || queries[0] != "true" || queries[1] != "true" {
		t.Errorf("core was asked with withoutAccount %q, want true both times", queries)
	}
	answer = `{"items":[],"next":null,"counts":{"members":0,"followers":0,"total":0},"skipped":{"noAccount":5}}`
	if audience, err := core.Resolve(context.Background(), asked); err != nil || len(audience.People) != 0 || audience.Counts.WithoutAccount != 0 || audience.Skipped.NoAccount != 5 {
		t.Errorf("a core from before them: %+v %v", audience, err)
	}
}

// The other audiences are asked for in the body exactly as before the year
// existed: a core from before it refuses a field it does not know.
func TestCoreIsAskedForTheOtherAudiencesAsBefore(t *testing.T) {
	core, bodies := coreAnswering(t, http.StatusOK, `{"items":[],"next":null,"counts":{},"skipped":{}}`)
	for _, asked := range []AudienceRequest{
		{Type: AudienceTypeMembers, NewsKind: KindNews, Visibility: AudiencePublic},
		{Type: AudienceTypeTeams, Teams: []string{"/UYELER/ARGE/WEBLAB"}, NewsKind: KindNews, Visibility: AudiencePublic},
	} {
		if _, err := core.Resolve(context.Background(), asked); err != nil {
			t.Fatal(err)
		}
	}
	for i, want := range []string{
		`{"type":"members","newsKind":"haber","visibility":"herkes"}`,
		`{"type":"teams","teams":["/UYELER/ARGE/WEBLAB"],"newsKind":"haber","visibility":"herkes"}`,
	} {
		if (*bodies)[i] != want {
			t.Errorf("asked %s, want %s", (*bodies)[i], want)
		}
	}
}

// No answer of core about a year's members becomes another audience: no year,
// another year, the club memberships off, a core that does not know the type,
// or one that answers without saying whose members they are.
func TestAYearsMembersAreNeverAnotherAudience(t *testing.T) {
	everyone := `{"items":[{"userId":"u1","email":"a@example.org"}],"next":null,"counts":{"members":900,"total":900},"skipped":{}}`
	for name, test := range map[string]struct {
		status int
		answer string
		want   error
	}{
		"no year now":              {http.StatusConflict, `{"code":"audience_year_not_set"}`, ErrYearNotSet},
		"another year now":         {http.StatusConflict, `{"code":"audience_year_changed"}`, ErrYearChanged},
		"memberships off":          {http.StatusServiceUnavailable, `{"code":"audience_year_members_off"}`, nil},
		"the records unread now":   {http.StatusServiceUnavailable, `{"code":"audience_year_members_unavailable"}`, nil},
		"a core from before them":  {http.StatusBadRequest, `{"code":"audience_invalid"}`, nil},
		"everyone, without a year": {http.StatusOK, everyone, nil},
		"the next year's members":  {http.StatusOK, yearAnswer("2a000000-0000-4000-8000-000000002728", "2027–2028"), nil},
		"a year without its name":  {http.StatusOK, yearAnswer(season, ""), nil},
	} {
		t.Run(name, func(t *testing.T) {
			core, bodies := coreAnswering(t, test.status, test.answer)
			asked := AudienceRequest{Type: AudienceTypeYearMembers, SeasonID: season, NewsKind: KindNews, Visibility: AudiencePublic}
			for doing, ask := range map[string]func(context.Context, AudienceRequest) (Audience, error){"resolve": core.Resolve, "count": core.Count} {
				audience, err := ask(context.Background(), asked)
				if err == nil || len(audience.People) != 0 || audience.Counts.Total != 0 {
					t.Errorf("%s = %+v %v, want no audience", doing, audience, err)
				}
				if named := errors.Is(err, ErrYearNotSet) || errors.Is(err, ErrYearChanged); named != (test.want != nil) || (test.want != nil && !errors.Is(err, test.want)) {
					t.Errorf("%s: %v, want %v", doing, err, test.want)
				}
			}
			for _, body := range *bodies {
				var sent AudienceRequest
				if err := json.Unmarshal([]byte(body), &sent); err != nil || sent.Type != AudienceTypeYearMembers {
					t.Errorf("core was then asked %s", body)
				}
			}
		})
	}
}

// Without its year a send's audience is not asked for at all: core would have
// to pick the one of the moment.
func TestAYearsMembersNeedTheirYear(t *testing.T) {
	core, bodies := coreAnswering(t, http.StatusOK, yearAnswer(season, "2026–2027"))
	_, err := core.Resolve(context.Background(), AudienceRequest{Type: AudienceTypeYearMembers, NewsKind: KindNews, Visibility: AudiencePublic})
	if err == nil || !strings.Contains(err.Error(), "which membership year") || len(*bodies) != 0 {
		t.Fatalf("%v, core asked %d times", err, len(*bodies))
	}
}
