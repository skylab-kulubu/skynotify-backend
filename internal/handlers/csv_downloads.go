package handlers

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/csvfile"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/dsn"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// What a CSV file holds (csv_downloads.kind).
const (
	csvRecipients   = "recipients"
	csvSends        = "sends"
	csvSuppressions = "suppressions"
)

// csvPageRows is how many rows of a file are read, and held, at a time.
const csvPageRows = 500

// csvPageBudget bounds the reading of one page; the file as a whole takes as
// long as its reader does.
const csvPageBudget = 15 * time.Second

// csvDownload is a file about to be sent.
type csvDownload struct {
	kind   string
	taskID *uuid.UUID
	// What narrowed it, as csv_downloads.filters keeps it.
	filters map[string]any
	rows    int64
	// The file's name without its time and extension.
	name   string
	header []string
	page   func(ctx context.Context) ([][]csvfile.Cell, error)
}

// How many files are sent at once, by this process: one to a person and
// csvDownloadsAtOnce in all, so that long files leave the database's few
// connections to the rest. A file not read to its end in csvFileBudget is cut
// off and gives its place back.
const (
	csvDownloadsAtOnce = 2
	csvFileBudget      = 10 * time.Minute
)

var errCSVDownloadLimit = apperrors.New("csv.download_limit",
	"One CSV download at a time per person, and only a few at once in all: try again when it ends.", fiber.StatusTooManyRequests)

// csvPlaces are who downloads now.
var csvPlaces = struct {
	sync.Mutex
	taken map[string]bool
}{taken: map[string]bool{}}

// takeCSVPlace takes sub's place among the downloads, or says there is none.
// free gives it back; calling it again does nothing.
func takeCSVPlace(sub string) (free func(), ok bool) {
	csvPlaces.Lock()
	defer csvPlaces.Unlock()
	if csvPlaces.taken[sub] || len(csvPlaces.taken) >= csvDownloadsAtOnce {
		return nil, false
	}
	csvPlaces.taken[sub] = true
	return sync.OnceFunc(func() {
		csvPlaces.Lock()
		defer csvPlaces.Unlock()
		delete(csvPlaces.taken, sub)
	}), true
}

// csvStream is a file being sent. The server closes it once it is sent or the
// client is gone.
type csvStream struct {
	io.Reader
	close func()
}

func (s csvStream) Close() error {
	s.close()
	return nil
}

// sendCSV records the download and sends the file a page at a time. No file
// leaves without the record of who took it: a record that cannot be written
// is an error, and so is a first page that cannot be read. A later page that
// cannot be read cuts the connection off, so that the file never looks whole.
func sendCSV(c fiber.Ctx, db *database.Store, d csvDownload) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	// The panel calls from another origin, where a browser shows a script
	// these only when they are named; the edge names none.
	c.Set(fiber.HeaderAccessControlExposeHeaders, fiber.HeaderContentDisposition+", "+fiber.HeaderRetryAfter)
	actor := versionAuthor(c, database.TemplateAuthorKindOperator)
	free, ok := takeCSVPlace(textOf(actor.Sub))
	if !ok {
		c.Set(fiber.HeaderRetryAfter, "10")
		return errCSVDownloadLimit
	}
	sending := false
	defer func() {
		if !sending {
			free()
		}
	}()
	filters, err := json.Marshal(d.filters)
	if err != nil {
		return err
	}
	if d.filters == nil {
		filters = []byte("{}")
	}
	if err := db.RecordCSVDownload(c.Context(), database.RecordCSVDownloadParams{
		Kind: d.kind, TaskID: d.taskID, Filters: filters, RowCount: d.rows, ActorSub: actor.Sub, ActorName: actor.Name,
	}); err != nil {
		return err
	}
	// The pages are read while the answer is written, after this returns: what
	// they filter by outlives the request (newFiberConfig's Immutable).
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Context()), csvFileBudget)
	context.AfterFunc(ctx, free)
	opened := false
	file, err := csvfile.Open(d.header, func() ([][]csvfile.Cell, error) {
		ctx, cancel := context.WithTimeout(ctx, csvPageBudget)
		defer cancel()
		rows, err := d.page(ctx)
		if err != nil && opened {
			log.Error().Ctx(ctx).Err(err).Str("kind", d.kind).Msg("CSV download cut off: a page could not be read")
		}
		return rows, err
	})
	if err != nil {
		cancel()
		return err
	}
	opened, sending = true, true
	c.Set(fiber.HeaderContentType, csvfile.ContentType)
	c.Set(fiber.HeaderContentDisposition,
		`attachment; filename="`+d.name+"-"+time.Now().In(summaryLocation()).Format("20060102-1504")+`.csv"`)
	c.Set(fiber.HeaderXContentTypeOptions, "nosniff")
	return c.SendStream(csvStream{Reader: file, close: func() {
		free()
		cancel()
	}})
}

// DownloadRecipients godoc
//
//	@Summary		Download a send's recipients as CSV
//	@Description	Every recipient of the send, or with status or filter only the ones GET /mail_tasks/{id}/queue and GET /mail_tasks/{id}/tracking/recipients keep by it (with both, the ones both keep), one a row: name, address, delivery, whether they likely opened it, whether they clicked one of the mail's own links, and a note (why it did not go out). The opening and click cells are empty for a mail that was not tracked or did not go out, and 90 days after it did. UTF-8 with a byte order mark, semicolons and Turkish headers, as Excel opens it on a Turkish system; a cell a spreadsheet would read as a formula starts with an apostrophe, and so does a text it would turn into a date or a number (5.1.10). Each download is recorded before it is sent: who, when, which send, how many rows and by which filter. The file's name says which filter narrowed it. Requires skynotify:mails:read. One download at a time per person and two at once in all (429 csv.download_limit, Retry-After). Never cached.
//	@Tags			Mail gönderimleri
//	@Produce		text/csv
//	@Param			id		path		string				true	"Mail task ID"
//	@Param			status	query		string				false	"Recipient queue status, skipped or not_reached"				Enums(pending,processing,sent,failed,skipped,not_reached)
//	@Param			filter	query		string				false	"By openings and clicks: not_opened is tracked and not opened"	Enums(opened,not_opened,clicked,automated_only)
//	@Success		200		{file}		file				"The CSV file"
//	@Header			200		{string}	Content-Disposition	"attachment; the file's name"
//	@Failure		400		{object}	apperrors.Problem	"request.malformed: the id is not a UUID; validation.error: status or filter"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden"
//	@Failure		404		{object}	apperrors.Problem	"Not Found"
//	@Failure		410		{object}	apperrors.Problem	"mail.tracking_expired: filter 90 days after the last mail went out"
//	@Failure		429		{object}	apperrors.Problem	"csv.download_limit"
//	@Failure		500		{object}	apperrors.Problem	"Internal Server Error"
//	@ID				downloadMailTaskRecipients
//	@Security		keycloak
//	@Router			/mail_tasks/{id}/recipients.csv [get]
func (h *mailHandlerImpl) DownloadRecipients(c fiber.Ctx) error {
	id, err := pathID(c, "id")
	if err != nil {
		return err
	}
	asked := strings.ToLower(strings.TrimSpace(c.Query("status")))
	status, err := parseRecipientListFilter(asked)
	if err != nil {
		return err
	}
	seen, err := parseTrackingFilter(c.Query("filter"))
	if err != nil {
		return err
	}
	// Not found is an answer, not an empty file.
	task, err := h.db.TrackingTaskAccess(c.Context(), id)
	if err != nil {
		return err
	}
	if seen != "" && h.trackingPeopleExpired(task) {
		return errTrackingExpired
	}
	ids, err := h.db.ListSendRecipientIDsCSV(c.Context(), database.ListSendRecipientIDsCSVParams{
		TaskID: id, Status: status.status, Skipped: status.skipped, NotReached: status.notReached, Filter: seen,
	})
	if err != nil {
		return err
	}
	name, filters := "gonderim-alicilari", map[string]any{}
	if asked != "" {
		filters["status"], name = asked, name+"-"+recipientFilterNames[asked]
	}
	if seen != "" {
		filters["filter"], name = seen, name+"-"+recipientFilterNames[seen]
	}
	return sendCSV(c, h.db, csvDownload{
		kind: csvRecipients, taskID: &id, filters: filters, rows: int64(len(ids)), name: name,
		header: []string{"Ad", "E-posta", "Teslim", "Açtı", "Tıkladı", "Not"},
		page: func(ctx context.Context) ([][]csvfile.Cell, error) {
			// A page none of whose people are left is not the end of the file.
			var rows []database.ListSendRecipientsCSVRow
			for len(rows) == 0 && len(ids) > 0 {
				next := ids[:min(csvPageRows, len(ids))]
				ids = ids[len(next):]
				var err error
				if rows, err = h.db.ListSendRecipientsCSV(ctx, next); err != nil {
					return nil, err
				}
			}
			page := make([][]csvfile.Cell, len(rows))
			for i, row := range rows {
				delivery, note := recipientOutcome(row)
				page[i] = []csvfile.Cell{csvfile.Text(row.RecipientFullName), csvfile.Text(row.RecipientEmail), csvfile.Text(delivery),
					csvfile.Text(yesNo(row.OpensKnown, row.Opened)), csvfile.Text(yesNo(row.ClicksKnown, row.Clicked)), csvfile.Text(note)}
			}
			return page, nil
		},
	})
}

// recipientFilterNames are what a file of a filter's recipients is named by,
// after the panel's words.
var recipientFilterNames = map[string]string{
	string(database.MailQueueStatusPending):    "sirada",
	string(database.MailQueueStatusProcessing): "gonderiliyor",
	string(database.MailQueueStatusSent):       "gonderilen",
	string(database.MailQueueStatusFailed):     "basarisiz",
	recipientStatusSkipped:                     "gonderilmeyen",
	recipientStatusNotReached:                  "ulasmayan",
	"opened":                                   "acilma-gorulen",
	"not_opened":                               "acmayan",
	"clicked":                                  "tiklayan",
	"automated_only":                           "yalniz-otomatik",
}

// failureNotes say why a recipient's mail did not go out, as the panel words
// it; the relay's reply, which can name the address, is not in the file.
var failureNotes = map[string]string{
	mailer.FailureTransient:  "Geçici hata",
	mailer.FailurePermanent:  "Kalıcı ret",
	mailer.FailureSuppressed: "Engellenen adres",
	mailer.FailurePreference: "Almak istemiyor",
	mailer.FailureSamePerson: "Aynı kişinin öteki adresi kullanıldı",
	mailer.FailureReserved:   "Örnek adres",
	mailer.FailureRender:     "Oluşturulamadı",
	mailer.FailureCancelled:  "İptal",
	mailer.FailureUncertain:  "Gitmiş olabilir",
}

// preferenceNotes are FailurePreference's notes where the person did not say
// no: no consent was given, or core cannot answer for the account.
var preferenceNotes = map[string]string{
	"suppressed: no_announcement_consent": "Duyuru izni yok",
	"suppressed: no_promotional_consent":  "Tanıtım izni yok",
	"preference: inactive":                "Hesabı kapalı",
	"preference: ambiguous":               "Adres birden çok hesapta",
}

// undeliveredNotes are dsn.FailureReason's, in the panel's words.
var undeliveredNotes = map[string]string{
	dsn.ReasonNoAddress:       "Adres yok",
	dsn.ReasonMailboxFull:     "Posta kutusu dolu",
	dsn.ReasonMailboxDisabled: "Posta kutusu kapalı",
	dsn.ReasonUnreachable:     "Alıcının sunucusuna ulaşılamadı",
	dsn.ReasonRefused:         "Alıcının sunucusu reddetti",
}

func undeliveredNote(report string) string {
	if reason := undeliveredReason(report); reason != nil {
		return undeliveredNotes[*reason]
	}
	return ""
}

// recipientOutcome is a recipient's delivery and note cells.
func recipientOutcome(row database.ListSendRecipientsCSVRow) (delivery, note string) {
	switch row.Status {
	case string(database.MailQueueStatusPending):
		return "Sırada", ""
	case string(database.MailQueueStatusProcessing):
		return "Gönderiliyor", ""
	case string(database.MailQueueStatusSent):
		if row.SuppressedButSent {
			note = "Engellenen adrese hesap postası"
		}
		if row.Undelivered {
			return "Geri döndü", undeliveredNote(row.UndeliveredReason)
		}
		return "Gönderildi", note
	}
	switch row.FailureClass {
	case mailer.FailureSuppressed, mailer.FailurePreference, mailer.FailureSamePerson, mailer.FailureReserved, mailer.FailureCancelled:
		// Not sent on purpose: skipped, not failed.
		delivery = "Gönderilmedi"
	default:
		delivery = "Gönderilemedi"
	}
	if note, ok := preferenceNotes[row.PreferenceError]; ok {
		return delivery, note
	}
	return delivery, failureNotes[row.FailureClass]
}

// yesNo is a cell that is empty when the answer is not known.
func yesNo(known, yes bool) string {
	switch {
	case !known:
		return ""
	case yes:
		return "Evet"
	}
	return "Hayır"
}

// DownloadSends godoc
//
//	@Summary		Download the send list as CSV
//	@Description	The sends GET /mail_tasks lists with the same filters, every page, newest first, one a row with the totals GET /mail_tasks/report gives; a total SkyNotify no longer knows is an empty cell. _start, _end, _sort and _order are not read. UTF-8 with a byte order mark, semicolons and Turkish headers, as Excel opens it on a Turkish system; a cell a spreadsheet would read as a formula starts with an apostrophe, and so does a text it would turn into a date or a number (5.1.10). Each download is recorded before it is sent: who, when, how many rows, and the filters (of q and sent_by only that they were given). Requires skynotify:mails:read. One download at a time per person and two at once in all (429 csv.download_limit, Retry-After). Never cached.
//	@Tags			Mail gönderimleri
//	@Produce		text/csv
//	@Param			status		query		string				false	"Derived send status"	Enums(failed,skipped,sending,sent,scheduled,fire_failed,cancelled)
//	@Param			q			query		string				false	"Text to find (at most 200 characters)"
//	@Param			from		query		string				false	"Sends created on or after this date (YYYY-MM-DD, Europe/Istanbul) or RFC 3339 time"
//	@Param			to			query		string				false	"Sends created on or before this date (YYYY-MM-DD, Europe/Istanbul, the whole day) or RFC 3339 time"
//	@Param			kind		query		[]string			false	"Sends of any of these kinds"							Enums(bulk,single,system)	collectionFormat(csv)
//	@Param			template_id	query		string				false	"Sends of this template"								format(uuid)
//	@Param			list_id		query		string				false	"Sends to this list or Keycloak group (mail_list_id)"	format(uuid)
//	@Param			sent_by		query		string				false	"Sends by this sender"
//	@Param			source		query		string				false	"Sends of this News record: news:<slug>, as source.ref returns it"
//	@Success		200			{file}		file				"The CSV file"
//	@Header			200			{string}	Content-Disposition	"attachment; the file's name"
//	@Failure		400			{object}	apperrors.Problem	"Bad Request"
//	@Failure		403			{object}	apperrors.Problem	"Forbidden"
//	@Failure		429			{object}	apperrors.Problem	"csv.download_limit"
//	@Failure		500			{object}	apperrors.Problem	"Internal Server Error"
//	@ID				downloadMailTasks
//	@Security		keycloak
//	@Router			/mail_tasks.csv [get]
func (h *mailHandlerImpl) DownloadSends(c fiber.Ctx) error {
	query, err := parseSendListQuery(c)
	if err != nil {
		return err
	}
	query.sort, query.ascending = "", false
	count, err := h.db.CountMailTaskSends(c.Context(), query.filter)
	if err != nil {
		return err
	}
	zone := summaryLocation()
	pages := sendPages{query: query}
	groupNames := map[uuid.UUID]*string{}
	return sendCSV(c, h.db, csvDownload{
		kind: csvSends, filters: sendFiltersRecorded(query.filter), rows: count, name: "gonderimler",
		header: []string{"Tarih", "Şablon", "Kime", "Tür", "Durum", "Alıcı", "Gönderilen", "Gönderilmeyen", "Bekleyen", "Teslim", "Kalıcı ret",
			"Gönderimde ret", "Takip edilen", "Açan", "Tıklayan", "Çıkan"},
		page: func(ctx context.Context) ([][]csvfile.Cell, error) {
			sends, err := pages.next(ctx, h.db)
			if err != nil {
				return nil, err
			}
			h.addGroupNames(ctx, groupNames, sends)
			items, err := h.sendReport(ctx, sends, groupNames)
			if err != nil {
				return nil, err
			}
			page := make([][]csvfile.Cell, len(items))
			for i, item := range items {
				page[i] = sendCells(item, zone)
			}
			return page, nil
		},
	})
}

// addGroupNames looks up the Keycloak groups of sends that names does not hold
// yet, each asked once for the whole file, found or not. One this page had no
// time left to ask (keycloakGroupNameBudget) is asked with the next page.
func (h *mailHandlerImpl) addGroupNames(ctx context.Context, names map[uuid.UUID]*string, sends []database.ListMailTaskSendsRow) {
	var unnamed []database.ListMailTaskSendsRow
	for _, send := range sends {
		if send.MailListID == nil || send.InternalMailList {
			continue
		}
		if _, looked := names[*send.MailListID]; !looked {
			unnamed = append(unnamed, send)
		}
	}
	for id, name := range h.keycloakGroupNames(ctx, unnamed) {
		names[id] = name
	}
}

// sendPages reads a send list newest first, a page at a time from where the
// last one ended, so that sends queued meanwhile repeat or skip none.
type sendPages struct {
	query sendListQuery
	// How many sends of the instant the last page ended at were read: a
	// request sent one by one queues all its sends at one instant.
	read int32
}

func (p *sendPages) next(ctx context.Context, db *database.Store) ([]database.ListMailTaskSendsRow, error) {
	sends, err := p.query.read(ctx, db, csvPageRows, p.read)
	if err != nil || len(sends) == 0 {
		return nil, err
	}
	last := sends[len(sends)-1].CreatedAt
	// PostgreSQL's precision: the first instant after last.
	before := last.Add(time.Microsecond)
	if p.query.filter.CreatedBefore == nil || !p.query.filter.CreatedBefore.Equal(before) {
		p.query.filter.CreatedBefore, p.read = &before, 0
	}
	for i := len(sends) - 1; i >= 0 && sends[i].CreatedAt.Equal(last); i-- {
		p.read++
	}
	return sends, nil
}

// sendFiltersRecorded is what csv_downloads keeps of a send list's filters: a
// search text or a sender can be a person, so only that it was given.
func sendFiltersRecorded(filter database.CountMailTaskSendsParams) map[string]any {
	kept := map[string]any{}
	if filter.Status != nil {
		kept["status"] = *filter.Status
	}
	if filter.CreatedFrom != nil {
		kept["from"] = *filter.CreatedFrom
	}
	if filter.CreatedBefore != nil {
		kept["before"] = *filter.CreatedBefore
	}
	if filter.Kinds != nil {
		kept["kind"] = filter.Kinds
	}
	if filter.TemplateID != nil {
		kept["template_id"] = *filter.TemplateID
	}
	if filter.ListID != nil {
		kept["list_id"] = *filter.ListID
	}
	if filter.SourceRef != nil {
		kept["source"] = *filter.SourceRef
	}
	if filter.Search != nil {
		kept["q"] = true
	}
	if filter.SentBy != nil {
		kept["sent_by"] = true
	}
	return kept
}

var (
	sendKindCells   = map[string]string{SendKindBulk: "Toplu", SendKindSingle: "Tekil", SendKindSystem: "Sistem"}
	sendStatusCells = map[SendStatus]string{"sent": "Gönderildi", "sending": "Gönderiliyor", "failed": "Sorunlu",
		"scheduled": "Zamanlandı", "fire_failed": "Gönderilemedi", "cancelled": "İptal edildi",
		sendListedSkipped: "Gönderilmedi", sendShownPaused: "Duraklatıldı", sendShownAutoPaused: "Otomatik duraklatıldı"}
)

// sendCells is a send's row, in DownloadSends' columns.
func sendCells(item SendReportItem, zone *time.Location) []csvfile.Cell {
	var tracked, opened, clicked csvfile.Cell
	if item.Tracking != nil {
		tracked = csvfile.Number(item.Tracking.TrackedRecipients)
		opened = csvfile.Number(item.Tracking.UniqueLikelyHumanOpens)
		clicked = countCell(item.Tracking.UniqueClickers)
	}
	return []csvfile.Cell{
		csvfile.Time(item.CreatedAt, zone), csvfile.Text(textOf(item.TemplateName)), csvfile.Text(audienceName(item)),
		csvfile.Text(sendKindCells[item.Kind]), csvfile.Text(sendStatusCells[shownStatus(item)]),
		csvfile.Number(item.Recipients), csvfile.Number(item.Sent), csvfile.Number(item.Skipped), csvfile.Number(item.Pending),
		countCell(item.Delivered), countCell(item.Undelivered), countCell(item.Refused), tracked, opened, clicked, countCell(item.Unsubscribed),
	}
}

// What a file names a send whose recipients wait until it is resumed: paused
// by a person, or by itself for its failures (bulk_guard.go). No SendStatus:
// the send list files it by its recipients.
const (
	sendShownPaused     = "paused"
	sendShownAutoPaused = "auto_paused"
)

// shownStatus is the status a file names. A send cancelled on the way has the
// status its recipients leave it, and so has a paused one; the file says what
// was done to it. One whose every recipient was skipped is named as the list
// files it (mail_task_list_status).
func shownStatus(item SendReportItem) SendStatus {
	switch {
	case item.CancelledAt != nil:
		return SendStatusCancelled
	case item.PausedAt != nil && item.Pending > 0:
		if item.PausedReason != nil && *item.PausedReason == "failure_rate" {
			return sendShownAutoPaused
		}
		return sendShownPaused
	case item.Recipients > 0 && item.Skipped == item.Recipients:
		if item.InboxWritten > 0 {
			return SendStatusSent
		}
		return sendListedSkipped
	}
	return item.Status
}

// audienceName is who a send went to: its list, group, form or News audience, or
// its one person. A group Keycloak did not name says so.
func audienceName(item SendReportItem) string {
	names := []*string{item.Audience.Name}
	if item.Recipients == 1 {
		names = append(names, item.Audience.RecipientFullName, item.Audience.RecipientEmail)
	}
	for _, name := range names {
		if name != nil && *name != "" {
			return *name
		}
	}
	if item.Audience.Kind == audienceMailingList {
		return "Adı alınamadı"
	}
	return ""
}

func textOf(text *string) string {
	if text == nil {
		return ""
	}
	return *text
}

// countCell is empty when the count is not known.
func countCell(count *int64) csvfile.Cell {
	if count == nil {
		return csvfile.Cell{}
	}
	return csvfile.Number(*count)
}

// Download godoc
//
//	@Summary		Download the suppression list as CSV
//	@Description	The rows GET /suppressions lists with the same reason and q, every page, one a row: address, why, where it was learnt, the code, first and last seen, count. UTF-8 with a byte order mark, semicolons and Turkish headers, as Excel opens it on a Turkish system; a cell a spreadsheet would read as a formula starts with an apostrophe, and so does a text it would turn into a date or a number (5.1.10). Each download is recorded before it is sent: who, when, how many rows, and the filters (of q only that it was given). Needs a role that reads the list: skynotify:suppressions:manage, skynotify:unsubscribes:reactivate or skynotify:mails:read. One download at a time per person and two at once in all (429 csv.download_limit, Retry-After). Never cached.
//	@Tags			Bastırma listesi
//	@Produce		text/csv
//	@Param			reason	query		string				false	"Only bounce or only unsubscribed rows"	Enums(bounce,unsubscribed)
//	@Param			q		query		string				false	"Part of an address"
//	@Success		200		{file}		file				"The CSV file"
//	@Header			200		{string}	Content-Disposition	"attachment; the file's name"
//	@Failure		400		{object}	apperrors.Problem	"suppression.query_too_long (q past 254 bytes) or suppression.reason_invalid"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden"
//	@Failure		429		{object}	apperrors.Problem	"csv.download_limit"
//	@Failure		500		{object}	apperrors.Problem	"Internal Server Error"
//	@ID				downloadSuppressions
//	@Security		keycloak
//	@Router			/suppressions.csv [get]
func (h *suppressionHandlerImpl) Download(c fiber.Ctx) error {
	reason, search, err := suppressionFilter(c)
	if err != nil {
		return err
	}
	count, err := h.db.CountSuppressionEntries(c.Context(), database.CountSuppressionEntriesParams{Reason: reason, Search: search})
	if err != nil {
		return err
	}
	filters := map[string]any{}
	if reason != nil {
		filters["reason"] = *reason
	}
	if search != nil {
		filters["q"] = true
	}
	zone := summaryLocation()
	var after uuid.UUID
	return sendCSV(c, h.db, csvDownload{
		kind: csvSuppressions, filters: filters, rows: count, name: "engellenen-adresler",
		header: []string{"E-posta", "Neden", "Kaynak", "Kod", "İlk kayıt", "Son kayıt", "Sayı"},
		page: func(ctx context.Context) ([][]csvfile.Cell, error) {
			rows, err := h.db.ListSuppressionEntriesCSV(ctx, database.ListSuppressionEntriesCSVParams{
				Reason: reason, Search: search, After: after, RowLimit: csvPageRows,
			})
			if err != nil {
				return nil, err
			}
			page := make([][]csvfile.Cell, len(rows))
			for i, row := range rows {
				page[i] = []csvfile.Cell{csvfile.Text(row.Address), csvfile.Text(suppressionReasonCells[row.Reason]),
					csvfile.Text(suppressionSourceCells[row.Source]), csvfile.Text(row.ReasonCode),
					csvfile.Time(row.FirstSeen, zone), csvfile.Time(row.LastSeen, zone), csvfile.Number(int64(row.Count))}
				after = row.ID
			}
			return page, nil
		},
	})
}

var (
	suppressionReasonCells = map[string]string{SuppressionReasonBounce: "Ulaşmadı", SuppressionReasonUnsubscribed: "Abonelikten çıktı"}
	suppressionSourceCells = map[string]string{"dsn": "Teslim raporu", "smtp": "Gönderimde ret", "link": "Çıkış bağlantısı"}
)
