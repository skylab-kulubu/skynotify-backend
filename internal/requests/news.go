package requests

import "github.com/google/uuid"

// NewsSendAudience is who a News send goes to: everyone registered, the
// members of the membership year, or the members of some teams and their
// followers. core resolves it.
type NewsSendAudience struct {
	// members: everyone registered, whether they paid or not, and the current membership year's members who have no account yet (category club:<kind>). year_members: who paid the membership year's fee, with an account or without (the same category). teams: the named teams, their sub-teams and their followers (team:<id>:<kind>).
	Type string `json:"type" validate:"required,oneof=members teams year_members" enums:"members,teams,year_members"`
	// With teams, 1 to 32 teams, each a team's Keycloak Group path (/UYELER/<area>/<team>) or id; refused with the others.
	Teams []string `json:"teams" validate:"omitempty,max=32,dive,required,max=255"`
	// With year_members, the year, as counts.year of POST /news_sends/count named it: required to send, and refused (409 news_send.year_changed) once it is not the current one. Refused with the others.
	SeasonID *uuid.UUID `json:"season_id,omitempty" swaggertype:"string" format:"uuid"`
}

// SendNews mails a published News record (POST /v1/news_sends).
type SendNews struct {
	// The record's slug in inscribed's news collection.
	Slug     string           `json:"slug" validate:"required,max=200" example:"bahar-donemi-kayitlari"`
	Audience NewsSendAudience `json:"audience" validate:"required"`
	// full: the whole body in the mail. summary: the summary and a link to read on.
	Format string `json:"format" validate:"required,oneof=full summary" enums:"full,summary"`
	// The mail's subject; empty: the record's title, a duyuru's after "Duyuru: ".
	Subject string `json:"subject" validate:"max=200"`
	// The preview text mail clients show beside the subject; empty: the record's summary.
	Preheader string `json:"preheader" validate:"max=300"`
	// Required and true: the sender's statement that the mail's main purpose is not promotion: a short thanks to a sponsor or its logo is allowed.
	CommercialContentAbsent *bool `json:"commercial_content_absent"`
	// Open and click tracking, by the rules of every person's send (SKYNOTIFY_TRACKING, SKYNOTIFY_TRACKING_OPERATOR).
	Tracking bool `json:"tracking"`
	SendChannels
	NoAttachments
	NoSendTime
}

// ScheduleNews mails a published News record later (POST
// /v1/news_sends/scheduled): SendNews with its time.
type ScheduleNews struct {
	SendNews
	SendTime
}

// CountNewsSend asks how many a News send would reach (POST
// /v1/news_sends/count): the live count of the send form.
type CountNewsSend struct {
	Slug     string           `json:"slug" validate:"required,max=200"`
	Audience NewsSendAudience `json:"audience" validate:"required"`
	// The channels the send would go to, as POST /news_sends takes them; with inbox among them the answer carries inbox.
	Channels []string `json:"channels" enums:"email,inbox"`
}

// NewsAddressClosure asks since when News mail is closed to an account's own
// addresses (POST /v1/news_sends/address-closure).
type NewsAddressClosure struct {
	// The address the account's mail goes to.
	Email string `json:"email" validate:"required,max=320" example:"ayse@example.com"`
	// The account's other verified addresses, at most 5.
	OtherEmails []string `json:"other_emails" validate:"max=5,dive,required,max=320" example:"ayse@std.example.edu"`
}

// SendApprovedNews mails a published News record that was approved in core
// (POST /v1/news_sends/approved).
type SendApprovedNews struct {
	SendNews
	// The record's version in inscribed that core published: a record read older than it is not mailed (503, retry); a newer one is, and source.version says which.
	ExpectedVersion int `json:"expected_version" validate:"required,min=1" example:"3"`
	// Where the send was approved.
	ApprovedIn string `json:"approved_in" validate:"required,oneof=core" enums:"core"`
	// Who approved it: their Keycloak subject.
	ApprovedBy uuid.UUID `json:"approved_by" validate:"required" swaggertype:"string" format:"uuid"`
	// Who submitted it: their Keycloak subject; null when their account is gone.
	RequestedBy *uuid.UUID `json:"requested_by" swaggertype:"string" format:"uuid" extensions:"x-nullable"`
	// The approver approved their own submission.
	SelfApproved bool `json:"self_approved"`
}
