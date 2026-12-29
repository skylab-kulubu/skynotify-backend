// Package consent reads what core says about contact consents (core
// docs/contact-consents.md) and which
// of a send's addresses belong to an account (core docs/news-audience.md,
// "Recipients"). SkyNotify applies both as it takes rows to send (mailer,
// consent_gate.go).
package consent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// The purposes SkyNotify reads the audience of.
const (
	// PurposePromotional: mails whose main purpose is promoting a product or
	// a service.
	PurposePromotional = "promotional"
	// PurposeEventInvitations: the club's other events and announcements to
	// a person without an account, on davet-v2.
	PurposeEventInvitations = "event_invitations"
	// TextInvitationsOnly is the event_invitations text that named future
	// event invitations alone: a grant given on it does not cover
	// announcements.
	TextInvitationsOnly = "davet-v1"
)

const (
	// AudiencePath is core's consent audience (role consent:audience:read).
	AudiencePath = "/v1/consents/audience"
	// ResolvePath is core's recipients resolve (role audience:read, a
	// service account's token only), /internal/v1/audiences/recipients:resolve
	// until 2026-12.
	ResolvePath = "/v1/audiences/recipients/resolve"
	// ResolveBatch is the most recipients core takes in one call.
	ResolveBatch = 1000

	audiencePage = 1000
	// maxAudiencePages bounds one read: 100 000 grants, far past the club.
	maxAudiencePages = 100
	// maxAnswer bounds what is read of one answer: 1000 items, each an
	// address and two links, fit many times over.
	maxAnswer = 4 << 20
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

// Item is one open, confirmed grant of the audience.
type Item struct {
	// Email is the address the grant mails, trimmed and lower-cased.
	Email       string
	TextVersion string
	// WithdrawURL ends every open grant of the purpose that mails Email;
	// it goes into the mail's footer and List-Unsubscribe.
	WithdrawURL string
	// RenewalDue: the grant is due its renewal question
	// (event_invitations only).
	RenewalDue bool
	// Sub is the account whose own grant this is, as Match.Sub names it; empty
	// for a grant given for an address, which covers that address alone (and
	// from a core before the field).
	Sub string
}

// Client asks core with SkyNotify's service account token.
type Client struct {
	base   string
	tokens TokenSource
	http   *http.Client
}

// NewClient asks core at coreURL (CORE_URL). A nil client is an http.Client
// with obs.Transport (the request's X-Request-Id and traceparent go on to
// core) and a 10 second timeout; the caller's context bounds a call as well.
func NewClient(coreURL string, tokens TokenSource, client *http.Client) *Client {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second, Transport: obs.Transport(nil)}
	}
	return &Client{base: strings.TrimRight(coreURL, "/"), tokens: tokens, http: client}
}

// NormalizeAddress is an address as core compares it: trimmed, lower-case.
func NormalizeAddress(address string) string {
	return strings.ToLower(strings.TrimSpace(address))
}

type audienceAnswer struct {
	Items *[]struct {
		Email       string `json:"email"`
		TextVersion string `json:"textVersion"`
		WithdrawURL string `json:"withdrawUrl"`
		RenewalDue  bool   `json:"renewalDue"`
		Sub         string `json:"sub"`
	} `json:"items"`
	Next *string `json:"next"`
}

// Audience reads every open, confirmed grant of purpose, page by page. Any
// error (core unreachable, 503 while CONTACT_CONSENT_KEY is unset, an answer
// off the contract) is no audience at all. Errors never name a person.
func (c *Client) Audience(ctx context.Context, purpose string) ([]Item, error) {
	var items []Item
	after := ""
	for page := 0; page < maxAudiencePages; page++ {
		query := url.Values{"purpose": {purpose}, "limit": {fmt.Sprint(audiencePage)}}
		if after != "" {
			query.Set("after", after)
		}
		var answer audienceAnswer
		if err := c.call(ctx, http.MethodGet, AudiencePath+"?"+query.Encode(), nil, &answer); err != nil {
			return nil, fmt.Errorf("consent audience: %w", err)
		}
		if answer.Items == nil {
			return nil, errors.New("consent audience: core's answer has no items")
		}
		for _, item := range *answer.Items {
			email := NormalizeAddress(item.Email)
			if email == "" {
				return nil, errors.New("consent audience: core's answer has an item without an address")
			}
			items = append(items, Item{Email: email, TextVersion: item.TextVersion, WithdrawURL: item.WithdrawURL, RenewalDue: item.RenewalDue, Sub: item.Sub})
		}
		if answer.Next == nil {
			return items, nil
		}
		if *answer.Next == "" || *answer.Next == after {
			return nil, errors.New("consent audience: core's answer does not move to a next page")
		}
		after = *answer.Next
	}
	return nil, fmt.Errorf("consent audience: more than %d pages", maxAudiencePages)
}

// The reasons core gives for allowed false (core docs/news-audience.md,
// "Decision").
const (
	ReasonOptedOut  = "opted_out"
	ReasonInactive  = "inactive"
	ReasonAmbiguous = "ambiguous"
)

// ErrCategoryUnknown is core's 400 recipients_resolve_category_unknown: the
// send's team category names a Group that is no team's own.
var ErrCategoryUnknown = errors.New("recipients resolve: the category names no team")

// ErrPushRefused is core's 400 to a question about the push channel: this core
// is older than its push preferences.
var ErrPushRefused = errors.New("recipients resolve: core does not take the push channel")

// ErrPushCategoryRefused is the ErrPushRefused core itself gave with its code
// for a question it does not take. Any other 400 may be anybody's on the way,
// and says nothing lasting of the category.
var ErrPushCategoryRefused = fmt.Errorf("%w: the category is not one it has", ErrPushRefused)

// Recipient is one recipient asked about: by Keycloak subject when the send
// knows it, else by address. Exactly one is set.
type Recipient struct {
	Email string `json:"email,omitempty"`
	Sub   string `json:"sub,omitempty"`
}

// Result is core's answer about one recipient (ADR 0072).
type Result struct {
	// Matched: the recipient is an account's (by sub, or a verified address).
	// Not matched, SkyNotify's own record and link apply.
	Matched bool
	// Sub is the account's subject; empty for ambiguous.
	Sub string
	// Allowed: the mail may go, with UnsubscribeURL, the person's one-click
	// link for exactly the category asked.
	Allowed        bool
	Reason         string
	UnsubscribeURL string
	// TurnedOnAt is when the person last turned the category asked on
	// themselves in the Account Center: an address closed before then is open
	// to it again (unsubscribe.Closed). Zero when they never did, or core does
	// not say.
	TurnedOnAt time.Time
}

type resolveRequest struct {
	Channel    string      `json:"channel"`
	Category   string      `json:"category"`
	Recipients []Recipient `json:"recipients"`
}

type resolvedItem struct {
	Matched bool   `json:"matched"`
	Sub     string `json:"sub"`
	// Member is core's word on whether Sub is a Member; nil when core does
	// not say (an ambiguous address, or a core from before the field).
	Member *bool `json:"member"`
	// YearMember is core's word on whether the recipient is a member of the
	// current membership year: of an account, or of an address none has. False
	// when core does not say (a core from before the field).
	YearMember     bool    `json:"yearMember"`
	Allowed        bool    `json:"allowed"`
	Reason         *string `json:"reason"`
	UnsubscribeURL string  `json:"unsubscribeUrl"`
	// TurnedOnAt: Result.TurnedOnAt; absent when there is none.
	TurnedOnAt time.Time `json:"turnedOnAt"`
}

// refused is why an account's recipient may not get the category; any reason
// but core's other two reads as the person's own no.
func (r resolvedItem) refused() string {
	switch {
	case !r.Matched || r.Allowed:
		return ""
	case r.Reason != nil && (*r.Reason == ReasonInactive || *r.Reason == ReasonAmbiguous):
		return *r.Reason
	}
	return ReasonOptedOut
}

type resolveAnswer struct {
	Results *[]resolvedItem `json:"results"`
}

// Resolve asks core, in one call, about at most ResolveBatch recipients for
// category (core docs/news-audience.md, "Recipients"): one result per
// recipient, in the order asked. Every error is no answer for anyone, and
// names no person: ErrCategoryUnknown for a team category core does not
// know; any other refusal, core not answering, or an answer off the contract
// (a short list, a reason core does not give, an allowed result without its
// link) is not knowing.
func (c *Client) Resolve(ctx context.Context, category string, recipients []Recipient) ([]Result, error) {
	items, err := c.resolve(ctx, "email", category, recipients)
	if err != nil {
		return nil, err
	}
	results := make([]Result, len(items))
	for i, got := range items {
		if !got.Matched {
			continue
		}
		result := Result{Matched: true, Sub: got.Sub, Allowed: got.Allowed}
		if got.Reason != nil {
			result.Reason = *got.Reason
		}
		switch {
		case result.Allowed && (got.UnsubscribeURL == "" || result.Reason != ""):
			return nil, errors.New("recipients resolve: an allowed result without its link")
		case result.Allowed:
			result.UnsubscribeURL, result.TurnedOnAt = got.UnsubscribeURL, got.TurnedOnAt
		case result.Reason != ReasonOptedOut && result.Reason != ReasonInactive && result.Reason != ReasonAmbiguous:
			return nil, errors.New("recipients resolve: a reason core does not give")
		}
		results[i] = result
	}
	return results, nil
}

// PushAllowed asks core, in one call, which of at most ResolveBatch people let
// a push of category (event:updates, event:reminders, event:messages; while
// core's phone preferences are on also account:membership, account:security,
// team:<groupId>:calisma) reach them now. A person core does not know (yet: its directory may be minutes
// old) is left out of the answer. Any error is no answer for anyone, and names
// no person: ErrPushRefused for a core that does not take the push channel,
// or not this category.
func (c *Client) PushAllowed(ctx context.Context, category string, people []uuid.UUID) (map[uuid.UUID]bool, error) {
	asked := make([]Recipient, len(people))
	for i, person := range people {
		asked[i] = Recipient{Sub: person.String()}
	}
	items, err := c.resolve(ctx, "push", category, asked)
	var refused *StatusError
	if errors.As(err, &refused) && refused.Status == http.StatusBadRequest {
		if refused.Code == "recipients_resolve_invalid" {
			return nil, ErrPushCategoryRefused
		}
		return nil, ErrPushRefused
	}
	if err != nil {
		return nil, err
	}
	allowed := make(map[uuid.UUID]bool, len(items))
	for i, got := range items {
		if got.Matched {
			allowed[people[i]] = got.Allowed
		}
	}
	return allowed, nil
}

// resolve is one recipients:resolve call: core's answer about each
// recipient, in the order asked.
func (c *Client) resolve(ctx context.Context, channel, category string, recipients []Recipient) ([]resolvedItem, error) {
	if len(recipients) == 0 || len(recipients) > ResolveBatch {
		return nil, fmt.Errorf("recipients resolve: %d recipients, want 1 to %d", len(recipients), ResolveBatch)
	}
	var answer resolveAnswer
	err := c.call(ctx, http.MethodPost, ResolvePath, resolveRequest{Channel: channel, Category: category, Recipients: recipients}, &answer)
	var refused *StatusError
	if errors.As(err, &refused) && refused.Status == http.StatusBadRequest && refused.Code == "recipients_resolve_category_unknown" {
		return nil, ErrCategoryUnknown
	}
	if err != nil {
		return nil, fmt.Errorf("recipients resolve: %w", err)
	}
	if answer.Results == nil || len(*answer.Results) != len(recipients) {
		return nil, errors.New("recipients resolve: core did not answer about every recipient asked about")
	}
	return *answer.Results, nil
}

// Match is whose an address is, as core's address directory has it.
type Match struct {
	// Matched: a verified address of an account (the primary e-mail, a
	// YTÜ-linked school address, a verified personal one), or of two.
	Matched bool
	// Sub is the one account core names; empty when it names none.
	Sub string
	// Member: core names one account and says, in so many words, that it is
	// a Member's. Who is a Member is core's to define (core
	// docs/news-audience.md, "Recipients"); SkyNotify infers it from nothing
	// else, an account or a Group least of all.
	Member bool
	// YearMember: core says, in so many words, that the current membership
	// year's fee is recorded for the address: for the one account it names,
	// which may get the category, or for an address no account has (then not
	// Matched).
	YearMember bool
	// MemberUnsaid: core names one account and does not say whether it is a
	// Member's (a core from before the field). Not known, so not a Member.
	MemberUnsaid bool
	// Refused is why the address, an account's, may not get the category
	// (ReasonOptedOut, ReasonInactive, ReasonAmbiguous); empty when it may, or
	// when it is no account's.
	Refused string
	// TurnedOnAt is Result.TurnedOnAt.
	TurnedOnAt time.Time
}

// Matched says, for each of addresses (normalized; each asked once), whose it
// is. category is the send's core category (club:duyuru when the send names
// none). Any error is no answer for anyone.
func (c *Client) Matched(ctx context.Context, category string, addresses []string) (map[string]Match, error) {
	unique := make([]string, 0, len(addresses))
	matched := make(map[string]Match, len(addresses))
	seen := make(map[string]bool, len(addresses))
	for _, address := range addresses {
		address = NormalizeAddress(address)
		if address != "" && !seen[address] {
			seen[address] = true
			unique = append(unique, address)
		}
	}
	for start := 0; start < len(unique); start += ResolveBatch {
		batch := unique[start:min(start+ResolveBatch, len(unique))]
		asked := make([]Recipient, len(batch))
		for i, address := range batch {
			asked[i] = Recipient{Email: address}
		}
		results, err := c.resolve(ctx, "email", category, asked)
		if err != nil {
			return nil, err
		}
		for i, result := range results {
			named := result.Matched && result.Sub != ""
			matched[batch[i]] = Match{
				Matched: result.Matched,
				Sub:     result.Sub,
				Member:  named && result.Member != nil && *result.Member,
				// An address of two accounts is nobody's, and an account that
				// turned the announcements off is not exempt by its fee.
				YearMember:   result.YearMember && (!result.Matched || (named && result.Allowed)),
				MemberUnsaid: named && result.Member == nil,
				Refused:      result.refused(),
				TurnedOnAt:   result.TurnedOnAt,
			}
		}
	}
	return matched, nil
}

// StatusError is core answering something other than 200: its status and,
// when its body is a problem document, its code. Never a person.
type StatusError struct {
	Status int
	Code   string
}

func (e *StatusError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("core answered %d %s", e.Status, e.Code)
	}
	return fmt.Sprintf("core answered %d", e.Status)
}

// call sends one request to core and decodes a 200 answer into answer.
func (c *Client) call(ctx context.Context, method, path string, body, answer any) error {
	token, err := c.tokens.ServiceToken(ctx)
	if err != nil {
		return fmt.Errorf("service token: %w", err)
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("core did not answer: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		refused := &StatusError{Status: response.StatusCode}
		var problem struct {
			Code string `json:"code"`
		}
		if json.NewDecoder(io.LimitReader(response.Body, maxProblem)).Decode(&problem) == nil && codePattern.MatchString(problem.Code) {
			refused.Code = problem.Code
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxAnswer))
		return refused
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, maxAnswer)).Decode(answer); err != nil {
		return errors.New("core's answer is not the contract's JSON")
	}
	return nil
}
