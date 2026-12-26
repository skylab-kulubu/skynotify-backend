package news

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/skylab-kulubu/skykit-go/obs"
)

// ResolvePath is core's News audience (core docs/news-audience.md; role
// audience:read on SkyNotify's service account).
const ResolvePath = "/v1/audiences/resolve"

const (
	// pageSize is the most recipients core answers in one page.
	pageSize = 500
	// maxPages bounds one audience: 50 000 people, far past the club.
	maxPages = 100
	// maxPage bounds what is read of one page: 500 items, each an address,
	// a name, two labels and a link, fit many times over.
	maxPage = 4 << 20
)

// The audience a send asks for.
const (
	AudienceTypeMembers = "members"
	AudienceTypeTeams   = "teams"
	// AudienceTypeYearMembers are the members of one membership year, who
	// paid its fee (core docs/club-membership.md).
	AudienceTypeYearMembers = "year_members"
)

var (
	// ErrTeamUnknown: core says a named team is no team (400
	// audience_team_unknown).
	ErrTeamUnknown = errors.New("news audience: a named team is no team")
	// ErrVisibilityNotEnabled: core mails only public records yet (400
	// audience_visibility_not_enabled).
	ErrVisibilityNotEnabled = errors.New("news audience: core sends only public records yet")
	// ErrYearNotSet: today is in no membership year (409
	// audience_year_not_set).
	ErrYearNotSet = errors.New("news audience: there is no membership year now")
	// ErrYearChanged: the year asked for is not today's (409
	// audience_year_changed).
	ErrYearChanged = errors.New("news audience: the membership year is another one now")
)

// TokenSource is SkyNotify's service account token (KEYCLOAK_SERVICE_CLIENT_ID).
type TokenSource interface {
	ServiceToken(ctx context.Context) (string, error)
}

// AudienceRequest is what core is asked.
type AudienceRequest struct {
	Type  string   `json:"type"`
	Teams []string `json:"teams,omitempty"`
	// SeasonID is the year of year_members, named by its Season: core refuses
	// one that is not today's. Left out for the other types, which a core
	// from before it answers too.
	SeasonID string `json:"seasonId,omitempty"`
	NewsKind string `json:"newsKind"`
	// Visibility is the record's audience.
	Visibility string `json:"visibility"`
}

// Person is one recipient as core answers them. A member of the current
// membership year who has no account yet comes without UserID and without
// UnsubscribeURL: the way out of their mail is SkyNotify's own link.
type Person struct {
	UserID         string   `json:"userId"`
	Email          string   `json:"email"`
	Name           string   `json:"name"`
	Categories     []string `json:"categories"`
	Via            string   `json:"via"`
	Reason         string   `json:"reason"`
	CategoryLabel  string   `json:"categoryLabel"`
	UnsubscribeURL string   `json:"unsubscribeUrl"`
	// TurnedOnAt is when the person last turned the send's own category on
	// themselves in the Account Center; zero when they did not, and from a core
	// from before it. An address closed before then is open again to this send.
	TurnedOnAt time.Time `json:"turnedOnAt"`
}

// Counts are core's numbers for the audience.
type Counts struct {
	Members   int `json:"members"`
	Followers int `json:"followers"`
	// WithoutAccount are the current year's members who have no account yet,
	// in Total and not in Members; 0 from a core from before them.
	WithoutAccount int `json:"withoutAccount"`
	Total          int `json:"total"`
}

// Skipped are who core left out, by why.
type Skipped struct {
	NotMember      int `json:"notMember"`
	NotVisible     int `json:"notVisible"`
	Disabled       int `json:"disabled"`
	NoEmail        int `json:"noEmail"`
	Unverified     int `json:"unverified"`
	OptedOut       int `json:"optedOut"`
	DuplicateEmail int `json:"duplicateEmail"`
	// NoAccount are year members without an account yet whom core leaves out:
	// all of them, from a core from before Counts.WithoutAccount.
	NoAccount int `json:"noAccount"`
}

// Year is a membership year.
type Year struct {
	SeasonID string `json:"seasonId"`
	// Label is its name, "2026–2027".
	Label string `json:"label"`
}

// Audience is the whole audience, every page read. Count leaves People out.
type Audience struct {
	People  []Person
	Counts  Counts
	Skipped Skipped
	// Year is year_members' year; nil for the other types.
	Year *Year
}

// Core asks core with SkyNotify's service account token.
type Core struct {
	base   string
	tokens TokenSource
	http   *http.Client
}

// NewCore asks core at coreURL (CORE_URL). A nil client is an http.Client
// with obs.Transport (the request's X-Request-Id and traceparent go on to
// core) and a 10 second timeout; the caller's context bounds a call as well.
func NewCore(coreURL string, tokens TokenSource, client *http.Client) *Core {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second, Transport: obs.Transport(nil)}
	}
	return &Core{base: strings.TrimRight(coreURL, "/"), tokens: tokens, http: client}
}

type audiencePage struct {
	Items   *[]Person `json:"items"`
	Next    *string   `json:"next"`
	Counts  *Counts   `json:"counts"`
	Skipped *Skipped  `json:"skipped"`
	Year    *Year     `json:"year"`
}

// answers refuses a page that is not what was asked: year_members answered
// without its year, or with another than the one asked for, may be somebody
// else's audience.
func (p audiencePage) answers(asked AudienceRequest) error {
	if asked.Type != AudienceTypeYearMembers {
		return nil
	}
	if p.Year == nil || p.Year.SeasonID == "" || p.Year.Label == "" || (asked.SeasonID != "" && p.Year.SeasonID != asked.SeasonID) {
		return errors.New("news audience: core's answer is not of the membership year asked for")
	}
	return nil
}

// withoutAccount asks core for the year's members who have no account too. In
// the query, not the body: a core from before them refuses a body field it
// does not know, and does not see a query's.
const withoutAccount = "withoutAccount"

// Count answers core's numbers only (?countOnly=true): the live count of
// SkyNotify's form. No address is read.
func (c *Core) Count(ctx context.Context, asked AudienceRequest) (Audience, error) {
	var page audiencePage
	if err := c.call(ctx, url.Values{"countOnly": {"true"}, withoutAccount: {"true"}}, asked, &page); err != nil {
		return Audience{}, err
	}
	if page.Counts == nil || page.Skipped == nil {
		return Audience{}, errors.New("news audience: core's answer has no counts")
	}
	if err := page.answers(asked); err != nil {
		return Audience{}, err
	}
	return Audience{Counts: *page.Counts, Skipped: *page.Skipped, Year: page.Year}, nil
}

// Resolve reads the whole audience, page by page. Any error other than the
// named ones (core unreachable, 503, a type core does not know, an answer off
// the contract) is no audience at all, never another one. Errors never name a
// person.
func (c *Core) Resolve(ctx context.Context, asked AudienceRequest) (Audience, error) {
	if asked.Type == AudienceTypeYearMembers && asked.SeasonID == "" {
		return Audience{}, errors.New("news audience: the send does not say which membership year")
	}
	var audience Audience
	after := ""
	for range maxPages {
		query := url.Values{"limit": {strconv.Itoa(pageSize)}, withoutAccount: {"true"}}
		if after != "" {
			query.Set("after", after)
		}
		var page audiencePage
		if err := c.call(ctx, query, asked, &page); err != nil {
			return Audience{}, err
		}
		if page.Items == nil || page.Counts == nil || page.Skipped == nil {
			return Audience{}, errors.New("news audience: core's answer has no items or counts")
		}
		if err := page.answers(asked); err != nil {
			return Audience{}, err
		}
		audience.People = append(audience.People, *page.Items...)
		// Every page counts the whole audience on its snapshot: the last
		// page's numbers are the send's.
		audience.Counts, audience.Skipped, audience.Year = *page.Counts, *page.Skipped, page.Year
		if page.Next == nil {
			return audience, nil
		}
		if *page.Next == "" || *page.Next == after {
			return Audience{}, errors.New("news audience: core's answer does not move to a next page")
		}
		after = *page.Next
	}
	return Audience{}, fmt.Errorf("news audience: more than %d pages", maxPages)
}

type problem struct {
	Code string `json:"code"`
}

func (c *Core) call(ctx context.Context, query url.Values, asked AudienceRequest, answer any) error {
	token, err := c.tokens.ServiceToken(ctx)
	if err != nil {
		return fmt.Errorf("news audience: service token: %w", err)
	}
	body, err := json.Marshal(asked)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+ResolvePath+"?"+query.Encode(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	response, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("news audience: %w", withoutURL(err))
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxPage+1))
	if err != nil {
		return fmt.Errorf("news audience: %w", err)
	}
	if len(raw) > maxPage {
		return errors.New("news audience: core's answer is too large")
	}
	if response.StatusCode != http.StatusOK {
		var refused problem
		_ = json.Unmarshal(raw, &refused)
		switch {
		case response.StatusCode == http.StatusBadRequest && refused.Code == "audience_team_unknown":
			return ErrTeamUnknown
		case response.StatusCode == http.StatusBadRequest && refused.Code == "audience_visibility_not_enabled":
			return ErrVisibilityNotEnabled
		case response.StatusCode == http.StatusConflict && refused.Code == "audience_year_not_set":
			return ErrYearNotSet
		case response.StatusCode == http.StatusConflict && refused.Code == "audience_year_changed":
			return ErrYearChanged
		}
		return fmt.Errorf("news audience: status %d %s", response.StatusCode, refused.Code)
	}
	if err := json.Unmarshal(raw, answer); err != nil {
		return errors.New("news audience: core's answer is off the contract")
	}
	return nil
}

// withoutURL is a request's error without the address it was sent to: a
// page's address carries the last person's id of the page before (?after=), a
// pseudonymous id, which logs never hold.
func withoutURL(err error) error {
	var failed *url.Error
	if errors.As(err, &failed) {
		return fmt.Errorf("%s: %w", failed.Op, failed.Err)
	}
	return err
}
