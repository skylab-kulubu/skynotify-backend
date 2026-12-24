package handlers

import (
	"errors"
	"strings"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
)

func TestManualInboxIsOffUnlessItSaysOn(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "off": false, " ON ": true, "on": true} {
		if got, err := ManualInboxFromEnv(func(string) string { return raw }); err != nil || got != want {
			t.Errorf("%q: %v, %v", raw, got, err)
		}
	}
	if _, err := ManualInboxFromEnv(func(string) string { return "yes" }); err == nil {
		t.Error("yes was taken")
	}
}

func TestNewsApprovalScheduleIsOffUnlessItSaysOn(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "off": false, " ON ": true} {
		if got, err := NewsApprovalScheduleFromEnv(func(string) string { return raw }); err != nil || got != want {
			t.Errorf("%q: %v, %v", raw, got, err)
		}
	}
	if _, err := NewsApprovalScheduleFromEnv(func(string) string { return "yes" }); err == nil {
		t.Error("yes was taken")
	}
}

// problemOf is an error's code, and the part and reason of a refused text.
func problemOf(err error) string {
	var app *apperrors.AppError
	if !errors.As(err, &app) {
		return ""
	}
	if app.Params == nil {
		return app.Code
	}
	part, _ := app.Params["part"].(string)
	reason, _ := app.Params["reason"].(string)
	return strings.TrimSpace(app.Code + " " + part + " " + reason)
}

func TestASendsChannels(t *testing.T) {
	text := &requests.InboxText{Title: "Kayıtlar açıldı"}
	for name, tc := range map[string]struct {
		on          bool
		channels    []string
		text        *requests.InboxText
		inbox, only bool
		code        string
	}{
		"off, unnamed":           {},
		"off, email":             {channels: []string{"email"}},
		"off, anything else":     {channels: []string{"sms"}},
		"off, inbox":             {channels: []string{"email", "inbox"}, text: text, code: "send.inbox_not_enabled"},
		"off, only a text":       {text: text, code: "send.inbox_not_enabled"},
		"unnamed":                {on: true},
		"email":                  {on: true, channels: []string{"email"}},
		"both":                   {on: true, channels: []string{"inbox", "email"}, text: text, inbox: true},
		"inbox alone":            {on: true, channels: []string{"inbox"}, text: text, inbox: true, only: true},
		"a text and no channel":  {on: true, text: text, code: "send.inbox_unused"},
		"a text for the mail":    {on: true, channels: []string{"email"}, text: text, code: "send.inbox_unused"},
		"none":                   {on: true, channels: []string{}, code: "send.channels_invalid"},
		"twice":                  {on: true, channels: []string{"inbox", "inbox"}, text: text, code: "send.channels_invalid"},
		"a channel there is not": {on: true, channels: []string{"email", "sms"}, code: "send.channels_invalid"},
	} {
		inbox, only, err := asksInbox(tc.on, requests.SendChannels{Channels: tc.channels, Inbox: tc.text})
		if inbox != tc.inbox || only != tc.only || problemOf(err) != tc.code {
			t.Errorf("%s: inbox %v, only %v, %q; want %v, %v, %q", name, inbox, only, problemOf(err), tc.inbox, tc.only, tc.code)
		}
	}
}

func TestAnInboxTextHoldsNobodysAddressAndOnlyClubLinks(t *testing.T) {
	long := strings.Repeat("ğ", 201)
	for _, tc := range []struct {
		title, summary, link string
		want                 string
	}{
		{title: "Kayıtlar 24/7 açık", summary: "10.12.2026 18.30, B Blok 1.05, No: 100200300"},
		{title: "Etkinlik", summary: "Ayrıntı: https://yildizskylab.com/etkinlikler.", link: "/events/1"},
		{title: "Etkinlik", summary: "www.yildizskylab.com ve forms.yildizskylab.com/a", link: "https://my.yildizskylab.com/x"},
		{title: " ", want: "title empty"},
		{title: long, want: "title too_long"},
		{title: "Merhaba {{.FullName}}", want: "title variable"},
		{title: "x", summary: "Yaz: birisi@example.com", want: "summary contact"},
		{title: "Ara 0555 123 45 67", want: "title contact"},
		{title: "x", summary: "+90 (555) 123-45-67", want: "summary contact"},
		{title: "x", summary: "5551234567", want: "summary contact"},
		{title: "x", summary: "https://example.com/a", want: "summary web_address"},
		{title: "x", summary: "http://yildizskylab.com", want: "summary web_address"},
		{title: "x", summary: "https://yildizskylab.com.example.com", want: "summary web_address"},
		{title: "x", summary: "https://yildizskylab.com@example.com/", want: "summary contact"},
		{title: "x", summary: "bit.ly/abc", want: "summary web_address"},
		{title: "x", summary: "www.example.com", want: "summary web_address"},
		{title: "x", link: "https://example.com", want: "link link_not_allowed"},
		{title: "x", link: "http://yildizskylab.com", want: "link link_not_allowed"},
		{title: "x", link: "javascript:alert(1)", want: "link link_not_allowed"},
		{title: "x", link: "//example.com", want: "link link_not_allowed"},
	} {
		_, err := inboxMessage(&requests.InboxText{Title: tc.title, Summary: tc.summary, Link: tc.link}, mailer.InboxMessage{})
		got := strings.TrimPrefix(problemOf(err), "send.inbox_invalid ")
		if got != tc.want {
			t.Errorf("%q, %q, %q: %q, want %q", tc.title, tc.summary, tc.link, got, tc.want)
		}
	}
}

// A News send takes from the record what its text leaves out.
func TestANewsSendsInboxTextIsTheRecords(t *testing.T) {
	record := news.Record{Slug: "bahar", Kind: news.KindNews, Title: strings.Repeat("a", 250), Summary: "Özet"}
	both := []string{"email", "inbox"}
	send, err := newsInbox(true, requests.SendChannels{Channels: both}, record, news.ReadMorePages)
	if err != nil {
		t.Fatal(err)
	}
	if send.Type != "news.sent" || send.Only || len([]rune(send.Message.Title)) != 200 || !strings.HasSuffix(send.Message.Title, "…") ||
		send.Message.Summary != "Özet" || send.Message.Link == nil || *send.Message.Link != news.ReadMoreURL(news.ReadMorePages, record) {
		t.Errorf("%+v", send)
	}
	send, err = newsInbox(true, requests.SendChannels{Channels: both, Inbox: &requests.InboxText{Title: "Kısa", Link: "/news/bahar"}}, record, news.ReadMorePages)
	if err != nil || send.Message.Title != "Kısa" || send.Message.Summary != "Özet" || *send.Message.Link != "/news/bahar" {
		t.Errorf("%+v, %v", send, err)
	}
}
