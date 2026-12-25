package handlers

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/Nerzal/gocloak/v13"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/keycloak"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
)

// scheduleFailedKey is the System template that tells a sender their scheduled
// send did not go out. While it is not there, the send's page tells it.
const scheduleFailedKey = "mail.schedule-failed"

// scheduleRecordTimeout bounds writing what became of an attempt, after the
// attempt's own time or the process's is over.
const scheduleRecordTimeout = 10 * time.Second

// ScheduleRunner fires the scheduled sends (docs/zamanlanmis-gonderim.md).
// Every process runs one; the database decides which of them takes a send.
type ScheduleRunner struct {
	db       *database.Store
	mailer   mailer.Transactional
	kc       keycloak.Client
	news     NewsSchedules
	clientID string
	uiURL    string
}

// NewScheduleRunner fires with mail. clientID is the Keycloak client whose
// roles say who may send, as the routes' tokens carry them; uiURL is the
// SkyNotify UI the failure notice links to, DefaultSkyNotifyUIURL when empty.
// newsSends fires the News sends; nil gives them up as not_enabled.
func NewScheduleRunner(db *database.Store, mail mailer.Transactional, kc keycloak.Client, newsSends NewsSchedules, clientID, uiURL string) *ScheduleRunner {
	uiURL = strings.TrimRight(strings.TrimSpace(uiURL), "/")
	if uiURL == "" {
		uiURL = DefaultSkyNotifyUIURL
	}
	return &ScheduleRunner{db: db, mailer: mail, kc: kc, news: newsSends, clientID: clientID, uiURL: uiURL}
}

// FireDue fires every scheduled send that is due, one after the other, and
// says how many it fired. It returns when none is left for this process, or
// with ctx: a send it was firing then goes back at once for another process.
// The error is the database's: what is due could not be asked.
func (r *ScheduleRunner) FireDue(ctx context.Context) (int, error) {
	fired := 0
	for ctx.Err() == nil {
		claim, err := r.mailer.ClaimSchedule(ctx)
		if err != nil {
			return fired, err
		}
		if claim == nil {
			break
		}
		if r.fire(ctx, claim) {
			fired++
		}
	}
	return fired, nil
}

// fire makes one attempt at a claimed send and records what became of it.
func (r *ScheduleRunner) fire(ctx context.Context, claim *mailer.ScheduleClaim) bool {
	logger := log.With().Str("component", "scheduled sends").Str("task_id", claim.ID.String()).Int("attempt", claim.Attempt).Logger()
	attempt, cancel := context.WithTimeout(ctx, mailer.ScheduleAttemptTimeout)
	sender, err := r.attempt(attempt, claim)
	cancel()
	if err == nil {
		logger.Info().Msg("a scheduled send fired")
		return true
	}

	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), scheduleRecordTimeout)
	defer cancel()
	var failure *mailer.ScheduleFailure
	if !errors.As(err, &failure) {
		// The claim was over: another process fires it, or has.
		logger.Warn().Err(err).Msg("a scheduled send was not this process's any more: nothing was written")
		return false
	}
	if ctx.Err() != nil && !failure.Final {
		if err := r.mailer.ReleaseSchedule(record, claim); err != nil && !errors.Is(err, mailer.ErrScheduleLost) {
			logger.Err(err).Msg("a scheduled send could not be given back at shutdown: another process takes it when the lease runs out")
		}
		return false
	}
	outcome, err := r.mailer.FailSchedule(record, claim, failure)
	switch {
	case errors.Is(err, mailer.ErrScheduleLost):
		logger.Warn().Str("reason", failure.Code).Msg("a failed attempt at a scheduled send was not this process's to record: another has it, or it fired")
	case err != nil:
		logger.Err(err).Str("reason", failure.Code).Msg("a scheduled send's failed attempt could not be recorded: it is tried again when the lease runs out")
	case outcome.GivenUp:
		logger.Error().Err(failure.Err).Str("reason", failure.Code).Msg("a scheduled send was given up: nothing went out")
		r.tell(record, claim, failure.Code, sender)
	default:
		logger.Warn().Err(failure.Err).Str("reason", failure.Code).Time("next_attempt_at", outcome.NextAttempt).Msg("a scheduled send did not fire: it is tried again")
	}
	return false
}

// attempt checks the send's sender, reads its audience and queues it. sender
// is their account as Keycloak answered, nil until it has.
func (r *ScheduleRunner) attempt(ctx context.Context, claim *mailer.ScheduleClaim) (sender *gocloak.User, err error) {
	// One send must not take the process down, and with it the next process
	// that tries it: its transaction is rolled back, and it is a failed
	// attempt like any other.
	defer func() {
		if p := recover(); p != nil {
			log.Error().Str("component", "scheduled sends").Str("task_id", claim.ID.String()).Bytes("stack", debug.Stack()).
				Msg("firing a scheduled send panicked")
			err = &mailer.ScheduleFailure{Code: mailer.FireInternalError, Err: fmt.Errorf("panic: %v", p)}
		}
	}()
	if claim.TooLate {
		return nil, &mailer.ScheduleFailure{Code: mailer.FireTooLate, Final: true}
	}
	if sender, err = r.checkSender(ctx, claim); err != nil {
		return sender, err
	}
	if claim.SourceRef != "" {
		if r.news == nil {
			return sender, &mailer.ScheduleFailure{Code: mailer.FireNotEnabled, Final: true}
		}
		return sender, r.news.Fire(ctx, claim)
	}
	internalList, members, err := r.audience(ctx, claim)
	if err != nil {
		return sender, err
	}
	return sender, r.mailer.FireSchedule(ctx, claim, internalList, members)
}

// checkSender asks Keycloak whether whoever scheduled the send may still send
// it: their account is there and enabled, and holds a role the route they used
// asks for. Without an answer nothing is sent.
func (r *ScheduleRunner) checkSender(ctx context.Context, claim *mailer.ScheduleClaim) (*gocloak.User, error) {
	notAllowed := &mailer.ScheduleFailure{Code: mailer.FireSenderNotAllowed, Final: true}
	if claim.SentBy == database.DeletedUserSubject {
		return nil, notAllowed
	}
	user, err := r.kc.GetUser(ctx, claim.SentBy)
	if err != nil {
		return nil, &mailer.ScheduleFailure{Code: mailer.FireKeycloakUnavailable, Err: err}
	}
	if user == nil || !gocloak.PBool(user.Enabled) {
		// No notice either: nobody reads it.
		return nil, notAllowed
	}
	roles, err := r.kc.ClientRolesOf(ctx, r.clientID, claim.SentBy)
	if err != nil {
		return user, &mailer.ScheduleFailure{Code: mailer.FireKeycloakUnavailable, Err: err}
	}
	rule := SendToLists
	if claim.Recipient != nil {
		rule = SendToPeople
	}
	if !rule.Allows(roles) || (claim.SourceRef != "" && !slices.Contains(roles, MailsSendRole)) {
		return user, notAllowed
	}
	return user, nil
}

// audience is who the send goes to now: an internal list (its people are read
// as they are queued), or a Keycloak group's members a send goes to.
func (r *ScheduleRunner) audience(ctx context.Context, claim *mailer.ScheduleClaim) (internalList bool, members []mailer.RecipientInfo, err error) {
	if claim.Recipient != nil {
		return false, nil, nil
	}
	unavailable := &mailer.ScheduleFailure{Code: mailer.FireAudienceUnavailable, Final: true}
	switch list, err := r.db.GetMailingListByIdIncludingArchived(ctx, *claim.MailListID); {
	case err == nil && list.ArchivedAt != nil:
		return true, nil, unavailable
	case err == nil:
		return true, nil, nil
	case !isNotFound(err):
		return false, nil, &mailer.ScheduleFailure{Code: mailer.FireInternalError, Err: err}
	}
	users, err := r.kc.GetGroupMembers(ctx, claim.MailListID.String())
	if errors.Is(err, keycloak.ErrGroupNotFound) {
		return false, nil, unavailable
	}
	if err != nil {
		return false, nil, &mailer.ScheduleFailure{Code: mailer.FireKeycloakUnavailable, Err: err}
	}
	recipients, skipped := groupAudience(users, slices.Contains(claim.Channels, mailer.ChannelInbox))
	// Nobody reads an answer when it fires: the log says how many are left out.
	if *skipped != (GroupSkipped{}) {
		log.Info().Ctx(ctx).Str("event", "group_skipped").Str("task_id", claim.ID.String()).Int("disabled", skipped.Disabled).
			Int("no_email", skipped.NoEmail).Int("unverified", skipped.Unverified).Msg("a scheduled group send leaves members out")
	}
	return false, recipients, nil
}

// scheduleFailureTexts say a send's fire_error to its sender.
var scheduleFailureTexts = map[string]string{
	mailer.FireSenderNotAllowed:      "Bu kitleye gönderim yetkin artık yok.",
	mailer.FireAudienceUnavailable:   "Alıcı listesi arşivlenmiş ya da grup silinmiş.",
	mailer.FireAudienceEmpty:         "Listede ya da grupta gönderilebilecek kimse yok.",
	mailer.FireTemplateUnavailable:   "Şablon arşivlenmiş.",
	mailer.FireContentInvalid:        "Posta bu içerikle oluşturulamadı.",
	mailer.FireContentGone:           "Gönderimin içeriği silinmiş.",
	mailer.FireCategoryUnknown:       "Seçilen kategorinin ekibi artık yok.",
	mailer.FireKeycloakUnavailable:   "Kimlik sunucusu iki saat boyunca yanıt vermedi.",
	mailer.FirePreferenceUnavailable: "Alıcıların tercihleri iki saat boyunca okunamadı.",
	mailer.FireInternalError:         "Gönderim iki saat boyunca başlatılamadı.",
	mailer.FireRecordArchived:        "Haber artık yayında değil.",
	mailer.FireMembershipYearOver:    "Seçilen üyelik yılı artık geçerli değil.",
	mailer.FireRecordUnavailable:     "Haberin kaydı iki saat boyunca okunamadı.",
	mailer.FireNotEnabled:            "Bu gönderim türü şu an kapalı.",
	mailer.FireApprovalMissing:       "Zamanı gelmeden onaylanmadı.",
	mailer.FireTemplateRepublished:   "Şablon onaydan sonra değişti; talebin yeniden sunulması gerekiyor.",
	mailer.FireLeadershipLost:        "Seçilen ekiplerin artık lideri değilsin.",
	mailer.FireLeadershipUnavailable: "Ekip liderliği iki saat boyunca doğrulanamadı.",
	mailer.FireTooLate:               "Gönderim zamanında başlatılamadı ve üzerinden iki saatten fazla geçti.",
}

// tell mails the sender that their send did not go out. Best effort: the send
// is given up whatever happens here, and its page says so.
func (r *ScheduleRunner) tell(ctx context.Context, claim *mailer.ScheduleClaim, reason string, sender *gocloak.User) {
	logger := log.With().Str("component", "scheduled sends").Str("task_id", claim.ID.String()).Str("reason", reason).Logger()
	if sender == nil && reason == mailer.FireTooLate && claim.SentBy != database.DeletedUserSubject {
		sender, _ = r.kc.GetUser(ctx, claim.SentBy)
	}
	if !mailable(sender) {
		logger.Warn().Msg("a scheduled send's sender is not told that it was given up: no account or address to mail")
		return
	}
	sends, err := r.db.ListMailTaskSends(ctx, database.ListMailTaskSendsParams{TaskID: &claim.ID, Limit: 1})
	if err != nil || len(sends) == 0 {
		logger.Err(err).Msg("a scheduled send's sender is not told that it was given up: the send could not be read")
		return
	}
	tellScheduleFailed(ctx, r.db, r.mailer, sender, scheduleFailedNotice{
		template: deref(sends[0].TemplateName), audience: r.audienceName(ctx, claim, sends[0]), at: claim.ScheduledAt,
		reason: reason, url: r.uiURL + "/mail-tasks/show/" + claim.ID.String(),
	})
}

// scheduleFailedNotice is what the mail about a send that did not go out says.
type scheduleFailedNotice struct {
	template, audience string
	at                 time.Time
	reason             string
	// The page of the send, or of the request it was to come from.
	url string
}

func tellScheduleFailed(ctx context.Context, db *database.Store, mail mailer.Transactional, sender *gocloak.User, notice scheduleFailedNotice) {
	to := []mailer.RecipientInfo{{FullName: userFullName(sender), Email: gocloak.PString(sender.Email)}}
	queueNotice(ctx, db, mail, scheduleFailedKey, skynotifySender, to, map[string]interface{}{
		"TemplateName": notice.template,
		"AudienceName": notice.audience,
		"ScheduledAt":  mailTime(notice.at),
		"Reason":       notice.reason,
		"ReasonText":   scheduleFailureTexts[notice.reason],
		"SendUrl":      notice.url,
	})
}

// mailable is an account a notice can go to.
func mailable(user *gocloak.User) bool {
	return user != nil && gocloak.PBool(user.Enabled) && gocloak.PBool(user.EmailVerified) && gocloak.PString(user.Email) != ""
}

// newsAudienceName is a News send's audience as the notice names it: key its
// source_audience, and sourceCounts, which name the year of a year's members.
func newsAudienceName(key string, sourceCounts []byte) string {
	audience, _ := news.ParseAudienceKey(key)
	switch audience.Type {
	case news.AudienceTypeYearMembers:
		if year := yearOf(sourceCounts); year != nil && year.Label != "" {
			return year.Label + " yılı üyeleri"
		}
		return "Yılın üyeleri"
	case news.AudienceTypeTeams:
	default:
		return "Bütün üyeler"
	}
	names := make([]string, len(audience.Teams))
	for i, team := range audience.Teams {
		names[i] = team[strings.LastIndex(team, "/")+1:]
	}
	return strings.Join(names, ", ")
}

// audienceName is who the send was for, as the notice names it.
func (r *ScheduleRunner) audienceName(ctx context.Context, claim *mailer.ScheduleClaim, send database.ListMailTaskSendsRow) string {
	switch {
	case claim.SourceRef != "":
		return newsAudienceName(claim.SourceAudience, send.SourceCounts)
	case claim.Recipient != nil && claim.Recipient.FullName != "":
		return claim.Recipient.FullName
	case claim.Recipient != nil:
		return claim.Recipient.Email
	case send.MailListName != nil:
		return *send.MailListName
	}
	if group, err := r.kc.GetGroup(ctx, claim.MailListID.String()); err == nil && group != nil {
		return gocloak.PString(group.Name)
	}
	return "Keycloak grubu"
}
