package handlers

import (
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
)

func TestNewsAudience(t *testing.T) {
	season := uuid.MustParse("2a000000-0000-4000-8000-000000002627")
	teams := []string{"/UYELER/ARGE/WEBLAB"}
	for name, test := range map[string]struct {
		asked   requests.NewsSendAudience
		sending bool
		want    error
	}{
		"members":                    {requests.NewsSendAudience{Type: "members"}, true, nil},
		"teams":                      {requests.NewsSendAudience{Type: "teams", Teams: teams}, true, nil},
		"a year's members":           {requests.NewsSendAudience{Type: "year_members", SeasonID: &season}, true, nil},
		"counted without the year":   {requests.NewsSendAudience{Type: "year_members"}, false, nil},
		"sent without the year":      {requests.NewsSendAudience{Type: "year_members"}, true, errNewsYear},
		"members with a year":        {requests.NewsSendAudience{Type: "members", SeasonID: &season}, false, errNewsYear},
		"teams with a year":          {requests.NewsSendAudience{Type: "teams", Teams: teams, SeasonID: &season}, false, errNewsYear},
		"members with teams":         {requests.NewsSendAudience{Type: "members", Teams: teams}, false, errNewsTeams},
		"teams without any":          {requests.NewsSendAudience{Type: "teams"}, false, errNewsTeams},
		"a year's members and teams": {requests.NewsSendAudience{Type: "year_members", Teams: teams, SeasonID: &season}, false, errNewsTeams},
	} {
		got, err := newsAudience(test.asked, test.sending)
		if err != test.want {
			t.Errorf("%s: %v, want %v", name, err, test.want)
		}
		if err == nil && (got.Type != test.asked.Type || (test.asked.SeasonID != nil) != (got.SeasonID == season.String())) {
			t.Errorf("%s: core would be asked %+v", name, got)
		}
	}
}

// The hash an approved send is known by does not move for the audiences there
// were: core's repeat of a send from before the year still finds it.
func TestAnApprovedSendsHashDoesNotKnowTheYear(t *testing.T) {
	by := uuid.MustParse("1a000000-0000-4000-8000-0000000000aa")
	params := requests.SendApprovedNews{SendNews: requests.SendNews{Slug: "kayitlar", Audience: requests.NewsSendAudience{Type: news.AudienceTypeMembers}, Format: "full"},
		ExpectedVersion: 3, ApprovedIn: "core", ApprovedBy: by}
	hash := func() string {
		t.Helper()
		sum, err := approvedNewsSHA256(params)
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	before := sha256.Sum256([]byte(`{"slug":"kayitlar","audience":{"type":"members","teams":null},"format":"full","subject":"","preheader":"","commercial_content_absent":null,"tracking":false,"channels":null,"inbox":null,` +
		`"expected_version":0,"approved_in":"core","approved_by":"00000000-0000-0000-0000-000000000000","requested_by":null,"self_approved":false}`))
	if got, want := hash(), hex.EncodeToString(before[:]); got != want {
		t.Errorf("hash = %s, want %s", got, want)
	}
	season := uuid.MustParse("2a000000-0000-4000-8000-000000002627")
	params.Audience = requests.NewsSendAudience{Type: news.AudienceTypeYearMembers, SeasonID: &season}
	one := hash()
	other := uuid.MustParse("2a000000-0000-4000-8000-000000002728")
	params.Audience.SeasonID = &other
	if one == hash() {
		t.Error("two years' sends have one hash")
	}
}

// A News send's report and a send's page name the same reasons.
func TestTheReportNamesTheSameFireErrors(t *testing.T) {
	report, _ := reflect.TypeFor[NewsSendReport]().FieldByName("FireError")
	page, _ := reflect.TypeFor[SendSchedule]().FieldByName("Error")
	if got, want := report.Tag.Get("enums"), page.Tag.Get("enums"); got != want || want == "" {
		t.Errorf("fire_error is one of %q, schedule.error one of %q", got, want)
	}
}
