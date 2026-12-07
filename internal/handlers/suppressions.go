package handlers

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/bounce"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/dsn"
)

// SuppressionsManageRole lets an operator read the suppression list and
// remove an address from it (Keycloak client role on skynotify, given to a
// group: hub ticket skynotify-bounce-isleme 06).
const SuppressionsManageRole = "skynotify:suppressions:manage"

// UnsubscribesReactivateRole lets an operator reverse an address's own
// unsubscribe, only when the person asks or after a mistake, with a reason
// that is recorded (Keycloak client role on skynotify, given to a group: hub
// ticket abonelik-cikisi 10; ADR 0072 decision 7). It also reads the
// reversals.
const UnsubscribesReactivateRole = "skynotify:unsubscribes:reactivate"

// The reasons a row of the list has: a permanent failure (every stream) or
// the address's own unsubscribe (its stream).
const (
	SuppressionReasonBounce       = "bounce"
	SuppressionReasonUnsubscribed = "unsubscribed"
)

// The bounds of a reactivation's reason, in characters.
const (
	minReactivationReason = 10
	maxReactivationReason = 500
)

var (
	errUseReactivate = apperrors.New("suppression.use_reactivate",
		"The address unsubscribed itself: only POST /suppressions/{id}/reactivate, with its role and a reason, reverses it.", fiber.StatusConflict)
	errUseDelete = apperrors.New("suppression.use_delete",
		"The address is suppressed after a permanent failure: DELETE /suppressions/{id} removes it.", fiber.StatusConflict)
	errReasonRequired = apperrors.New("suppression.reason_required",
		"A reason of 10 to 500 printable characters is required.", fiber.StatusBadRequest)
	errReasonHasAddress = apperrors.New("suppression.reason_has_address",
		"The reason must not contain an address.", fiber.StatusBadRequest)
)

// maxSuppressionsPage bounds one page of the list.
const maxSuppressionsPage = 100

// maxSuppressionSearch bounds the search text: an address is at most 254.
const maxSuppressionSearch = 254

type SuppressionHandler interface {
	List(c fiber.Ctx) error
	Delete(c fiber.Ctx) error
	Reactivate(c fiber.Ctx) error
	Reactivations(c fiber.Ctx) error
	Bounces(c fiber.Ctx) error
	SoftBounces(c fiber.Ctx) error
}

type suppressionHandlerImpl struct {
	db *database.Store
}

func NewSuppressionHandler(db *database.Store) SuppressionHandler {
	return &suppressionHandlerImpl{db: db}
}

// Suppression is one row of the list as the API serves it: a suppressed
// address (reason bounce) or an address's own unsubscribe (reason
// unsubscribed).
type Suppression struct {
	// What DELETE /suppressions/{id} (bounce) or POST
	// /suppressions/{id}/reactivate (unsubscribed) names it by; ids of the
	// two never collide (random UUIDs).
	ID uuid.UUID `json:"id"`
	// Lower-case.
	Address string `json:"address"`
	// bounce: a permanent failure, mail of every stream is held (account
	// mail is sent, flagged); unsubscribed: the address left a stream
	// through SkyNotify's link, only that stream's mail is held.
	Reason string `json:"reason" enums:"bounce,unsubscribed"`
	// The stream held: all for a bounce, duyuru for an unsubscribe.
	Stream string `json:"stream" enums:"all,duyuru"`
	// The recipient's Keycloak subject, when the mail refused knew it; null
	// for an unsubscribe.
	RecipientSub *uuid.UUID `json:"recipient_sub"`
	// dsn: a delivery status notification said the address does not exist;
	// smtp: the relay refused it when the mail was sent; link: the address
	// unsubscribed through SkyNotify's link (the one-click POST or its page).
	Source string `json:"source" enums:"dsn,smtp,link"`
	// The codes of the last permanent failure, never its text: 5.1.10,
	// 5.4.1 AS(201806281), RCPT TO 550 5.1.1. Empty for an unsubscribe.
	ReasonCode string `json:"reason_code" example:"5.1.10"`
	// When it was first recorded; for an unsubscribe, when it was made.
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
	// How many permanent failures were recorded; 1 for an unsubscribe.
	Count int `json:"count"`
	// The queue row of the last one; null once that row is gone.
	LastQueueID *uuid.UUID `json:"last_queue_id"`
	// When account mail (a login code, a verification, a password reset) was
	// last sent to the address anyway; null if never.
	ExemptFlaggedAt *time.Time `json:"exempt_flagged_at"`
}

// List godoc
//
//	@Summary		Gönderilmeyen adresleri listele
//	@Description	İki tür kaydı tek listede, en yeni başta döndürür. reason bounce: bir kez kalıcı olarak teslim edilemeyen adres; hesap e-postaları dışında hiçbir e-posta gönderilmez, hesap e-postaları (keycloak.* ve account.* şablonları) işaretlenerek gider. reason unsubscribed: abonelikten çıkış bağlantısıyla duyurulardan çıkan adres; islem amaçlı e-postalar gitmeye devam eder. Kayıtlar kendiliğinden kalkmaz: bounce kaydını skynotify:suppressions:manage rolünü taşıyan kişi kaldırır; çıkışı kişinin kendisi ya da kişinin isteğiyle skynotify:unsubscribes:reactivate rolünü taşıyan kişi geri alır; hesap silme de kaydı kaldırır.
//	@Description	reason türü, q adres parçasını süzer (büyük-küçük harf gözetilmez); X-Total-Count toplamı verir.
//	@Description
//	@Description	Yetki: skynotify:suppressions:manage, skynotify:unsubscribes:reactivate ya da skynotify:mails:read rolü (yalnız okur).
//	@Tags			Gönderilmeyen adresler
//	@Produce		json
//	@Param			reason	query		string	false	"Yalnız bounce ya da yalnız unsubscribed kayıtlar"	Enums(bounce,unsubscribed)
//	@Param			q		query		string	false	"Adres parçası"
//	@Param			_start	query		int		false	"Başlangıç sırası"
//	@Param			_end	query		int		false	"Bitiş sırası; sayfada en çok 100 kayıt"
//	@Success		200		{array}		handlers.Suppression
//	@Header			200		{integer}	X-Total-Count		"reason ve q süzgecine uyan kayıt sayısı"
//	@Failure		400		{object}	apperrors.Problem	"Parametre geçersiz"
//	@Failure		403		{object}	apperrors.Problem	"Yetki yok"
//	@Failure		500		{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				listSuppressions
//	@Security		keycloak
//	@Router			/suppressions [get]
func (h *suppressionHandlerImpl) List(c fiber.Ctx) error {
	var search *string
	if q := strings.TrimSpace(c.Query("q")); q != "" {
		if len(q) > maxSuppressionSearch {
			return fiber.NewError(fiber.StatusBadRequest, "q is too long")
		}
		search = &q
	}
	var reason *string
	switch r := c.Query("reason"); r {
	case "":
	case SuppressionReasonBounce, SuppressionReasonUnsubscribed:
		reason = &r
	default:
		return fiber.NewError(fiber.StatusBadRequest, "reason must be bounce or unsubscribed")
	}
	limit, offset := getPaginationParams(c)
	if limit > maxSuppressionsPage {
		limit = maxSuppressionsPage
	}
	rows, err := h.db.ListSuppressionEntries(c.Context(), database.ListSuppressionEntriesParams{
		Reason: reason, Search: search, RowLimit: int(limit), RowOffset: int(offset),
	})
	if err != nil {
		return err
	}
	total, err := h.db.CountSuppressionEntries(c.Context(), database.CountSuppressionEntriesParams{Reason: reason, Search: search})
	if err != nil {
		return err
	}
	items := make([]Suppression, 0, len(rows))
	for _, row := range rows {
		items = append(items, Suppression{
			ID: row.ID, Address: row.Address, Reason: row.Reason, Stream: row.Stream, RecipientSub: row.RecipientSub,
			Source: row.Source, ReasonCode: row.ReasonCode, FirstSeen: row.FirstSeen, LastSeen: row.LastSeen,
			Count: row.Count, LastQueueID: row.LastQueueID, ExemptFlaggedAt: row.ExemptFlaggedAt,
		})
	}
	c.Response().Header.Set("X-Total-Count", strconv.FormatInt(total, 10))
	return c.JSON(items)
}

// Delete godoc
//
//	@Summary		Adresi gönderilmeyen adreslerden kaldır
//	@Description	Yalnız bounce kaydını kaldırır; adrese yeniden e-posta gönderilir. Kaldırma, adres olmadan kaydedilir (kim, ne zaman, kaydın kaynağı, kodu, sayısı ve ilk hata). Adres kayıt kimliğiyle belirtilir, URL'de hiç yer almaz. unsubscribed kaydı bu uçla kaldırılamaz; çıkışı geri almak için reactivate kullanılır.
//	@Description
//	@Description	Yetki: skynotify:suppressions:manage rolü.
//	@Tags			Gönderilmeyen adresler
//	@Param			id	path	string	true	"Kayıt kimliği"
//	@Success		204	"Kaldırıldı"
//	@Failure		400	{object}	apperrors.Problem	"Kimlik geçersiz"
//	@Failure		403	{object}	apperrors.Problem	"Yetki yok"
//	@Failure		404	{object}	apperrors.Problem	"Kayıt yok"
//	@Failure		409	{object}	apperrors.Problem	"Kayıt bir abonelikten çıkış, geri dönen e-posta değil (suppression.use_reactivate)"
//	@Failure		500	{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				deleteSuppression
//	@Security		keycloak
//	@Router			/suppressions/{id} [delete]
func (h *suppressionHandlerImpl) Delete(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return fiber.NewError(fiber.StatusBadRequest, "id is not a suppression id")
	}
	actor, _ := c.Locals("user_id").(string)
	if actor == "" {
		return apperrors.ErrForbidden
	}
	var removed database.DeleteSuppressionRow
	if err := h.db.InTx(c.Context(), func(q *database.Queries) error {
		removed, err = q.DeleteSuppression(c.Context(), id)
		if errors.Is(err, pgx.ErrNoRows) {
			unsubscribed, existsErr := q.UnsubscribeExists(c.Context(), id)
			if existsErr != nil {
				return existsErr
			}
			if unsubscribed {
				return errUseReactivate
			}
		}
		if err != nil {
			return err
		}
		return q.InsertSuppressionRemoval(c.Context(), database.InsertSuppressionRemovalParams{
			ActorSub: actor, Source: removed.Source, ReasonCode: removed.ReasonCode,
			Count: removed.Count, FirstSeen: removed.FirstSeen,
		})
	}); err != nil {
		return err
	}
	log.Info().Str("suppression_id", id.String()).Str("source", removed.Source).Str("reason", removed.ReasonCode).
		Msg("Suppression removed: the address is mailed again")
	return c.SendStatus(fiber.StatusNoContent)
}

// ReactivateRequest is why an operator reverses an unsubscribe.
type ReactivateRequest struct {
	// 10 to 500 printable characters, without an address (no @): what the
	// person asked, or what went wrong. Recorded with who and when.
	Reason string `json:"reason" example:"Kişi bilgi kutusuna yazıp yeniden abone olmak istedi."`
}

// Reactivate godoc
//
//	@Summary		Adresin abonelikten çıkışını geri al
//	@Description	Yalnız kişi isterse ya da bir hata düzeltilirken kullanılır: adrese yeniden duyuru e-postası gider. Gerekçe zorunludur (10–500 yazdırılabilir karakter) ve adres içeremez. Geri alma, adres olmadan kaydedilir (kim, ne zaman, gerekçe, kaydın akışı, kaynağı ve tarihi).
//	@Description
//	@Description	Yetki: skynotify:unsubscribes:reactivate rolü.
//	@Tags			Gönderilmeyen adresler
//	@Accept			json
//	@Param			id		path	string						true	"Kayıt kimliği (unsubscribed kaydı)"
//	@Param			body	body	handlers.ReactivateRequest	true	"Gerekçe"
//	@Success		204		"Geri alındı"
//	@Failure		400		{object}	apperrors.Problem	"Gerekçe yok (suppression.reason_required), gerekçe adres içeriyor (suppression.reason_has_address) ya da kimlik geçersiz"
//	@Failure		403		{object}	apperrors.Problem	"Yetki yok"
//	@Failure		404		{object}	apperrors.Problem	"Kayıt yok"
//	@Failure		409		{object}	apperrors.Problem	"Kayıt geri dönen e-posta, abonelikten çıkış değil (suppression.use_delete)"
//	@Failure		500		{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				reactivateSuppression
//	@Security		keycloak
//	@Router			/suppressions/{id}/reactivate [post]
func (h *suppressionHandlerImpl) Reactivate(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return fiber.NewError(fiber.StatusBadRequest, "id is not a suppression id")
	}
	actor, _ := c.Locals("user_id").(string)
	if actor == "" {
		return apperrors.ErrForbidden
	}
	var body ReactivateRequest
	if err := json.Unmarshal(c.Body(), &body); err != nil {
		return errReasonRequired
	}
	reason := strings.TrimSpace(body.Reason)
	if !validReactivationReason(reason) {
		return errReasonRequired
	}
	if strings.Contains(reason, "@") {
		return errReasonHasAddress
	}
	var reactivated database.LockUnsubscribeRow
	if err := h.db.InTx(c.Context(), func(q *database.Queries) error {
		reactivated, err = q.LockUnsubscribe(c.Context(), id)
		if errors.Is(err, pgx.ErrNoRows) {
			if _, bounceErr := q.GetSuppressionID(c.Context(), id); bounceErr == nil {
				return errUseDelete
			}
		}
		if err != nil {
			return err
		}
		if strings.Contains(strings.ToLower(reason), reactivated.Address) {
			return errReasonHasAddress
		}
		if _, err := q.DeleteUnsubscribe(c.Context(), id); err != nil {
			return err
		}
		return q.InsertUnsubscribeReactivation(c.Context(), database.InsertUnsubscribeReactivationParams{
			Actor: database.ReactivatedByOperator, ActorSub: &actor, Reason: &reason,
			Stream: reactivated.Stream, Source: reactivated.Source, UnsubscribedAt: reactivated.CreatedAt,
		})
	}); err != nil {
		return err
	}
	log.Info().Str("suppression_id", id.String()).Str("stream", reactivated.Stream).Str("source", reactivated.Source).
		Msg("Unsubscribe reversed by an operator: the address is mailed again")
	return c.SendStatus(fiber.StatusNoContent)
}

// validReactivationReason says reason is 10 to 500 characters of printable
// text: letters, marks, numbers, punctuation, symbols and spaces, no control
// character or line break.
func validReactivationReason(reason string) bool {
	n := utf8.RuneCountInString(reason)
	if !utf8.ValidString(reason) || n < minReactivationReason || n > maxReactivationReason {
		return false
	}
	for _, r := range reason {
		if r != ' ' && !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// Reactivation is one reversal of an unsubscribe as the API serves it.
type Reactivation struct {
	ID            int64     `json:"id"`
	ReactivatedAt time.Time `json:"reactivated_at"`
	// recipient: the person, on their link's page; operator: a person with skynotify:unsubscribes:reactivate.
	Actor string `json:"actor" enums:"recipient,operator"`
	// The operator's Keycloak subject (Silinmiş kullanıcı's after Account
	// erasure); null for the person.
	ActorSub *string `json:"actor_sub"`
	// The operator's reason; null for the person.
	Reason *string `json:"reason"`
	Stream string  `json:"stream" enums:"duyuru"`
	Source string  `json:"source" enums:"link"`
	// When the unsubscribe reversed had been made.
	UnsubscribedAt time.Time `json:"unsubscribed_at"`
}

// Reactivations godoc
//
//	@Summary		Abonelikten çıkış geri almalarını listele
//	@Description	Çıkışı kimin ve ne zaman geri aldığını en yeni başta, adres olmadan döndürür: kişinin kendisi ya da gerekçesiyle birlikte skynotify:unsubscribes:reactivate rolünü taşıyan kişi. X-Total-Count toplamı verir.
//	@Description
//	@Description	Yetki: skynotify:unsubscribes:reactivate ya da skynotify:mails:read rolü (yalnız okur).
//	@Tags			Gönderilmeyen adresler
//	@Produce		json
//	@Param			_start	query		int	false	"Başlangıç sırası"
//	@Param			_end	query		int	false	"Bitiş sırası; sayfada en çok 100 kayıt"
//	@Success		200		{array}		handlers.Reactivation
//	@Header			200		{integer}	X-Total-Count		"Geri alma sayısı"
//	@Failure		403		{object}	apperrors.Problem	"Yetki yok"
//	@Failure		500		{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				listSuppressionReactivations
//	@Security		keycloak
//	@Router			/suppressions/reactivations [get]
func (h *suppressionHandlerImpl) Reactivations(c fiber.Ctx) error {
	limit, offset := getPaginationParams(c)
	if limit > maxSuppressionsPage {
		limit = maxSuppressionsPage
	}
	rows, err := h.db.ListUnsubscribeReactivations(c.Context(), database.ListUnsubscribeReactivationsParams{
		RowLimit: int(limit), RowOffset: int(offset),
	})
	if err != nil {
		return err
	}
	total, err := h.db.CountUnsubscribeReactivations(c.Context())
	if err != nil {
		return err
	}
	items := make([]Reactivation, 0, len(rows))
	for _, row := range rows {
		items = append(items, Reactivation{
			ID: row.ID, ReactivatedAt: row.ReactivatedAt, Actor: row.Actor, ActorSub: row.ActorSub, Reason: row.Reason,
			Stream: row.Stream, Source: row.Source, UnsubscribedAt: row.UnsubscribedAt,
		})
	}
	c.Response().Header.Set("X-Total-Count", strconv.FormatInt(total, 10))
	return c.JSON(items)
}

// The window of GET /suppressions/bounces, in days.
const (
	defaultBounceDays = 7
	maxBounceDays     = 90
)

// BounceSummary is the bounce rate of the e-mails sent in the last days and
// the NDR reader's state.
type BounceSummary struct {
	Days int `json:"days" example:"7"`
	// E-mails sent in the window (a relay's refusal is not sent).
	Sent int64 `json:"sent" example:"1200"`
	// Of them, how many a report said did not reach their address
	// (permanent), failed otherwise (soft) or were delayed.
	Hard  int64 `json:"hard" example:"6"`
	Soft  int64 `json:"soft" example:"2"`
	Delay int64 `json:"delay" example:"1"`
	// hard / sent; 0 when nothing was sent.
	HardRate float64 `json:"hard_rate" example:"0.005"`
	// Each sender mailbox the reader has polled, in each mode.
	Reader []BounceReaderState `json:"reader"`
}

// BounceReaderState is one sender mailbox's last poll and what its reports
// came to since the reader started in that mode (SKYNOTIFY_BOUNCE_READER).
type BounceReaderState struct {
	// The club's sender mailbox.
	Mailbox string `json:"mailbox" example:"hesap@bildirim.yildizskylab.com"`
	Mode    string `json:"mode" enums:"dry-run,on"`
	// null before the first poll that reached Graph.
	LastPolledAt *time.Time `json:"last_polled_at"`
	// The last poll's failure, Graph's status and code (graph: 403
	// ErrorAccessDenied); null when it read the mailbox to the end.
	LastError      *string `json:"last_error"`
	Reports        int64   `json:"reports"`
	NotDSN         int64   `json:"not_dsn"`
	Unmatched      int64   `json:"unmatched"`
	Hard           int64   `json:"hard"`
	Soft           int64   `json:"soft"`
	Delay          int64   `json:"delay"`
	OtherRecipient int64   `json:"other_recipient"`
	Duplicate      int64   `json:"duplicate"`
	NoFailure      int64   `json:"no_failure"`
	Unreadable     int64   `json:"unreadable"`
}

// Bounces godoc
//
//	@Summary		Geri dönme oranını ve geri dönen e-posta okuyucusunun durumunu getir
//	@Description	Son days gün içinde gönderilen e-postalardan kaçının teslim raporuna göre adrese ulaşmadığını (hard), başka nedenle ulaşmadığını (soft) ya da geciktiğini ve hard_rate = hard / sent oranını verir. reader, her gönderen posta kutusunun son okunma zamanı ve sayılarıdır. Yanıtta kişi adresi yoktur.
//	@Description
//	@Description	Yetki: skynotify:suppressions:manage ya da skynotify:mails:read rolü (yalnız okur).
//	@Tags			Gönderilmeyen adresler
//	@Produce		json
//	@Param			days	query		int	false	"Gün sayısı, 1–90; varsayılan 7"
//	@Success		200		{object}	handlers.BounceSummary
//	@Failure		400		{object}	apperrors.Problem	"Parametre geçersiz"
//	@Failure		403		{object}	apperrors.Problem	"Yetki yok"
//	@Failure		500		{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				listBounces
//	@Security		keycloak
//	@Router			/suppressions/bounces [get]
func (h *suppressionHandlerImpl) Bounces(c fiber.Ctx) error {
	days := defaultBounceDays
	if raw := c.Query("days"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxBounceDays {
			return fiber.NewError(fiber.StatusBadRequest, "days must be 1 to 90")
		}
		days = n
	}
	rate, err := h.db.BounceRate(c.Context(), days)
	if err != nil {
		return err
	}
	states, err := h.db.ListBounceReaderStates(c.Context())
	if err != nil {
		return err
	}
	summary := BounceSummary{Days: days, Sent: rate.Sent, Hard: rate.Hard, Soft: rate.Soft, Delay: rate.Delay, Reader: make([]BounceReaderState, 0, len(states))}
	if rate.Sent > 0 {
		summary.HardRate = float64(rate.Hard) / float64(rate.Sent)
	}
	for _, s := range states {
		summary.Reader = append(summary.Reader, BounceReaderState{
			Mailbox: s.Mailbox, Mode: s.Mode, LastPolledAt: s.LastPolledAt, LastError: s.LastError,
			Reports: s.Reports, NotDSN: s.NotDsn, Unmatched: s.Unmatched, Hard: s.Hard, Soft: s.Soft, Delay: s.Delay,
			OtherRecipient: s.OtherRecipient, Duplicate: s.Duplicate, NoFailure: s.NoFailure, Unreadable: s.Unreadable,
		})
	}
	return c.JSON(summary)
}

// The rule of GET /suppressions/soft-bounces (ADR 0073 decision 5: "son 30
// günde 3 ya da daha çok yumuşak ret"), fixed.
const (
	SoftBounceWindowDays = 30
	SoftBounceThreshold  = 3
)

// SoftBounceAddress is an address that had SoftBounceThreshold or more soft
// bounces in the last SoftBounceWindowDays days. It is not suppressed: the
// panel marks it.
type SoftBounceAddress struct {
	// Lower-case.
	Address string `json:"address" example:"ad.soyad@example.com"`
	// The mails to it a report (or the relay) refused softly in the window:
	// a full mailbox, a policy, a time-out. A mail counts once.
	Count int `json:"count" example:"3"`
	// When the last of them was recorded.
	LastBouncedAt time.Time `json:"last_bounced_at"`
	// The last one's codes, never its text: 5.2.2, 5.7.1, 5.4.1 AS(…); the
	// relay's reply code when the report gave none.
	LastCode string `json:"last_code" example:"5.2.2"`
}

// SoftBounces godoc
//
//	@Summary		Tekrar tekrar geçici hata alan adresleri listele
//	@Description	Son 30 günde 3 ya da daha çok geçici hata (dolu posta kutusu, politika reddi, zaman aşımı gibi) alan adresleri en yeni başta döndürür: kaç e-posta, sonuncusunun zamanı ve kodları; hata metni dönmez. Geçici hata adresi gönderilmeyen adreslere eklemez, bu adreslere e-posta gitmeye devam eder; zaten gönderilmeyen adreslerdeki adres listelenmez. Bir e-posta, kaç rapor alırsa alsın bir kez sayılır. Süre ve eşik sabittir.
//	@Description	q adres parçasını süzer (büyük-küçük harf gözetilmez); X-Total-Count toplamı verir.
//	@Description
//	@Description	Yetki: skynotify:suppressions:manage ya da skynotify:mails:read rolü (yalnız okur).
//	@Tags			Gönderilmeyen adresler
//	@Produce		json
//	@Param			q		query		string	false	"Adres parçası"
//	@Param			_start	query		int		false	"Başlangıç sırası"
//	@Param			_end	query		int		false	"Bitiş sırası; sayfada en çok 100 kayıt"
//	@Success		200		{array}		handlers.SoftBounceAddress
//	@Header			200		{integer}	X-Total-Count		"q süzgecine uyan adres sayısı"
//	@Failure		400		{object}	apperrors.Problem	"Parametre geçersiz"
//	@Failure		403		{object}	apperrors.Problem	"Yetki yok"
//	@Failure		500		{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				listSoftBounces
//	@Security		keycloak
//	@Router			/suppressions/soft-bounces [get]
func (h *suppressionHandlerImpl) SoftBounces(c fiber.Ctx) error {
	var search *string
	if q := strings.TrimSpace(c.Query("q")); q != "" {
		if len(q) > maxSuppressionSearch {
			return fiber.NewError(fiber.StatusBadRequest, "q is too long")
		}
		search = &q
	}
	limit, offset := getPaginationParams(c)
	if limit > maxSuppressionsPage {
		limit = maxSuppressionsPage
	}
	rows, err := h.db.ListSoftBounceAddresses(c.Context(), database.ListSoftBounceAddressesParams{
		Days: SoftBounceWindowDays, Threshold: SoftBounceThreshold, Search: search,
		RowLimit: int(limit), RowOffset: int(offset),
	})
	if err != nil {
		return err
	}
	total, err := h.db.CountSoftBounceAddresses(c.Context(), database.CountSoftBounceAddressesParams{
		Days: SoftBounceWindowDays, Threshold: SoftBounceThreshold, Search: search,
	})
	if err != nil {
		return err
	}
	items := make([]SoftBounceAddress, 0, len(rows))
	for _, row := range rows {
		last := dsn.Recipient{SMTPCode: int(row.LastSmtpCode.Int16)}
		if row.LastStatus != nil {
			last.Status = *row.LastStatus
		}
		if row.LastExoAsCode != nil {
			last.ASCode = *row.LastExoAsCode
		}
		items = append(items, SoftBounceAddress{
			Address: row.Address, Count: row.Mails, LastBouncedAt: row.LastBouncedAt, LastCode: bounce.ReasonCode(last),
		})
	}
	c.Response().Header.Set("X-Total-Count", strconv.FormatInt(total, 10))
	return c.JSON(items)
}
