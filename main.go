package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bytedance/sonic"
	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skykit-go/obs"
	"github.com/skylab-kulubu/skynotify-backend/docs"
	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
	"github.com/skylab-kulubu/skynotify-backend/internal/apidoc/realm"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/bounce"
	"github.com/skylab-kulubu/skynotify-backend/internal/bouncereader"
	"github.com/skylab-kulubu/skynotify-backend/internal/config"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/coremembers"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/erasuretoken"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/health"
	"github.com/skylab-kulubu/skynotify-backend/internal/keycloak"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/migrations"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
	"github.com/skylab-kulubu/skynotify-backend/internal/push"
	"github.com/skylab-kulubu/skynotify-backend/internal/teams"
	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
	"github.com/skylab-kulubu/skynotify-backend/internal/unsubscribe"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
	"github.com/yokeTH/gofiber-scalar/scalar/v3"
)

// swaggerDocument is the document /docs/openapi.json serves (ADR-0102): built
// by `make docs` (internal/apidoc), with this deployment's realm in the OAuth
// addresses once (internal/apidoc/realm).
var swaggerDocument = sync.OnceValue(func() string {
	return realm.Document(docs.OpenAPI, config.Value("KEYCLOAK_REALM_URL"))
})

//	@title			SkyNotify
//	@version		1.0
//	@description	This is the API documentation for SkyNotify.

//	@tag.name			Yetkilerim
//	@tag.description	Kişinin Notify'da ne yapabildiği: hangi bölümlerin ve düğmelerin gösterileceği.

//	@tag.name			Şablonlar
//	@tag.description	Mail şablonları: taslak, sürüm, yayın ve değişkenler.

//	@tag.name			Listeler
//	@tag.description	Mail listeleri ve alıcıları.

//	@tag.name			Mail gönderimleri
//	@tag.description	Toplu ve tek mail gönderimleri: oluşturma, durdurma, sürdürme, kuyruk, olaylar, takip sayıları; Forms'un hazırladığı kitle.

//	@tag.name			Mail onayı
//	@tag.description	Gönderme izni olmayan üyenin gönderimi, onaylayan karar verene kadar bekler.

//	@tag.name			Ekip postası
//	@tag.description	Lider'in core'un söylediği ekiplerine duyurusu; Mail onayından geçer (SKYNOTIFY_TEAM_SEND).

//	@tag.name			Haber gönderimleri
//	@tag.description	Yayımlanmış Haber kaydının bir kitleye maille gönderimi: sayım, önizleme, deneme.

//	@tag.name			Bildirimler
//	@tag.description	Bildirim türleri ve kişilere bildirim gönderimi.

//	@tag.name			Gelen kutusu
//	@tag.description	Kişinin kendi bildirimleri: liste, sayılar, okundu, görüldü, arşiv; mailin ulaşmadığı adresleri.

//	@tag.name			Cihazlar
//	@tag.description	Kişinin anlık bildirim için kaydolan telefonları: kayıt, liste, silme.

//	@tag.name			Bastırma listesi
//	@tag.description	Mail gönderilmeyen adresler: abonelikten çıkış, geri dönen mail, yeniden açma.

//	@tag.name			Servisler arası
//	@tag.description	Uygulama izni: başka bir SKY LAB servisinin kendi servis hesabı token'ı (client credentials) ve SkyNotify rolüyle çağırdığı uçlar; kişinin token'ı rolü ne olursa olsun reddedilir.

//	@securityDefinitions.oauth2.accessCode	keycloak
//	@authorizationUrl						https://e.yildizskylab.com/realms/e-skylab/protocol/openid-connect/auth
//	@tokenUrl								https://e.yildizskylab.com/realms/e-skylab/protocol/openid-connect/token
//	@in
//	@name
//	@description	Kişi girişi: Keycloak authorization code (PKCE). The person's own token; a route still checks its skynotify client role (resource_access.skynotify.roles). The realm's addresses are this deployment's KEYCLOAK_REALM_URL.

//	@securityDefinitions.oauth2.application	keycloakApp
//	@tokenUrl								https://e.yildizskylab.com/realms/e-skylab/protocol/openid-connect/token
//	@in
//	@name
//	@scope.skynotify:account:erase		Hesap silme komutu (core-erasure)
//	@scope.skynotify:tracking:withdraw	Takibin geri alınması (core)
//	@scope.skynotify:news:send			Onaylı haberin gönderilmesi (core)
//	@scope.skynotify:mails:send			Forms kitlesinin hazırlanması (forms)
//	@description						Uygulama izni (yalnız servis hesabı): Keycloak client credentials. The "scopes" are client roles of skynotify (resource_access.skynotify.roles), not OAuth scopes: skynotify:account:erase is core-erasure's, skynotify:tracking:withdraw and skynotify:news:send core's, skynotify:mails:send Forms' (preparing a Forms audience). The token must be a service account's (client_id = azp); a person's token is refused (ADR-0101).

//	@contact.name	Enes Genç
//	@contact.url	https://enesgenc.dev
//	@contact.email	hello@enesgenc.dev

// @BasePath	/api/skynotify/v1
func main() {
	// A maintenance command, the migration job or the container's health
	// check instead of the server: they need none of the server's startup.
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case queueCloseRestoredCommandName:
			os.Exit(runQueueCloseRestoredFromEnv(os.Args[2:], os.Stdout))
		case healthcheckCommandName:
			os.Exit(runHealthcheck(os.Args[2:], healthcheckEnv(), os.Stderr))
		case migrateCommandName:
			// The migration job (docs/database-migrations.md, "Göç işi"):
			// the migrations, then exit; no port, no worker.
			setupLogging(os.Stdout)
			os.Exit(runMigrate(os.Args[2:], healthcheckEnv(), os.Stdout))
		}
	}

	// JSON lines on stdout with the request's and the trace's ids (the
	// internal observability contract), and the tracer provider from
	// OTEL_*: without OTEL_EXPORTER_OTLP_ENDPOINT no span leaves the process
	// and nothing connects anywhere (README, "Gözlemlenebilirlik").
	logger := setupLogging(os.Stdout)
	shutdownTracing, err := obs.Setup(context.Background(), obs.Config{ServiceName: serviceName, Logger: logger})
	if err != nil {
		log.Fatal().Err(err).Msg("invalid OpenTelemetry configuration (OTEL_*)")
	}

	// SIGTERM (Docker's stop) or SIGINT ends stop; serve then shuts down in
	// order (docs/health-and-shutdown.md). A second signal kills at once.
	stop, releaseSignals := stopSignals()
	defer releaseSignals()
	go func() {
		<-stop.Done()
		releaseSignals()
	}()

	vld := validator.NewStructValidator()

	cfg, err := config.LoadConfig(vld)
	if err != nil {
		panic(err)
	}
	migrationConfig, err := migrations.ConfigFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid database migration configuration")
	}
	// Read before anything runs: a value that is neither on nor paused stops
	// startup rather than sending a restored queue.
	mailSender, err := mailer.SenderFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid mail sender configuration")
	}
	// How long a queue row this process takes stays its own: past it, another
	// process may put the row back and send it.
	queueLease, err := mailer.QueueLeaseFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid mail queue lease configuration")
	}
	// The relay's limits, shared by every process (README, send budget).
	rateBudget, err := mailer.RateBudgetFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid mail send budget configuration")
	}
	// The bulk lane's guards: a throttling reply holds it, a send failing
	// past the threshold pauses itself (README, throttling and task controls).
	bulkGuard, err := mailer.BulkGuardFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid bulk lane guard configuration")
	}
	// Which mailbox each kind of mail goes out from and how: every lane off
	// (SMTP_FROM over SMTP AUTH, as always) unless SKYNOTIFY_SEND_<LANE> says
	// graph or xoauth2 (README, sender lanes).
	sendLanes, err := mailer.SendLanesFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid sender lane configuration")
	}
	// The NDR reader: off unless SKYNOTIFY_BOUNCE_READER says dry-run or on,
	// and then with the sender mailboxes and the application's GRAPH_*
	// (README, "Geri dönen posta ve bastırma listesi").
	bounceReaderConfig, err := bouncereader.ConfigFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid bounce reader configuration")
	}
	keycloakAdminURL, err := keycloak.ParseAdminURL(cfg.KeycloakAdminURL)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid Keycloak configuration")
	}
	audienceMode, err := middlewares.AudienceModeFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid v1 token audience configuration")
	}
	formsSourceConfig, err := middlewares.FormsSourceConfigFromEnv(config.Value, cfg.KeycloakRealmURL, cfg.KeycloakClientID)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid Forms source configuration")
	}
	// How long a send's content is kept and shown (docs/data-lifecycle.md).
	contentRetentionDays, err := handlers.ContentRetentionDaysFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid mail content retention configuration")
	}
	// How long the record of who opened a sensitive mail is kept.
	viewRetentionDays, err := handlers.ViewRetentionDaysFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid sent content views retention configuration")
	}
	// Open and click tracking: off unless SKYNOTIFY_TRACKING=on, and then only
	// with the public /t/ address and core to ask (README, tracking).
	trackingConfig, err := trackingConfigFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid open and click tracking configuration")
	}
	// Its retention run: off unless SKYNOTIFY_TRACKING_RETENTION says
	// dry-run, apply or purge (README, tracking retention).
	trackingRetention, err := tracking.RetentionModeFromEnv(config.Value, trackingConfig)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid open and click tracking retention configuration")
	}
	trackingRetentionMaxRows, err := tracking.RetentionMaxRowsFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid open and click tracking retention configuration")
	}
	// The retention of recipients without an account: dry-run unless
	// SKYNOTIFY_RECIPIENT_RETENTION says off or apply (README, "Hesapsız
	// alıcıların saklaması").
	recipientRetention, err := database.RecipientRetentionModeFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid recipient retention configuration")
	}
	recipientRetentionMaxRows, err := database.RecipientRetentionMaxRowsFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid recipient retention configuration")
	}
	// SkyNotify's own one-click unsubscribe link: off unless
	// SKYNOTIFY_UNSUBSCRIBE_LINK=on; its key ring (README, "Tek tık çıkış ucu").
	unsubscribeConfig, err := unsubscribe.ConfigFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid unsubscribe link configuration")
	}
	// The contact consents (README, "Tanıtım postası ve hesapsız liste
	// alıcısı"): SKYNOTIFY_PROMOTIONAL and SKYNOTIFY_LIST_CONSENT, off unless on;
	// either on needs CORE_URL.
	consentGate, err := mailer.ConsentGateFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid contact consent configuration")
	}
	if err := consentGate.CheckWith(sendLanes); err != nil {
		log.Fatal().Err(err).Msg("invalid contact consent configuration")
	}
	newsSends, err := newsSendConfigFromEnv(config.Value, trackingConfig.CoreURL, sendLanes)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid News send configuration")
	}
	if (consentGate.Promotional || consentGate.ListConsent) && trackingConfig.CoreURL == "" {
		log.Fatal().Msg("SKYNOTIFY_PROMOTIONAL=on and SKYNOTIFY_LIST_CONSENT=on need CORE_URL, core's address on the Docker network (e.g. http://core-backend:8080)")
	}
	// The bulk preference check (README, "Toplu postada tercih"):
	// SKYNOTIFY_BULK_PREFERENCE, off unless on; on needs purposes, the one-click
	// header, SkyNotify's own link with a key, and CORE_URL.
	preferenceGate, err := mailer.PreferenceGateFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid bulk preference configuration")
	}
	preferenceGate.Links = unsubscribeConfig
	if err := preferenceGate.CheckWith(sendLanes); err != nil {
		log.Fatal().Err(err).Msg("invalid bulk preference configuration")
	}
	if preferenceGate.On && trackingConfig.CoreURL == "" {
		log.Fatal().Msg("SKYNOTIFY_BULK_PREFERENCE=on needs CORE_URL, core's address on the Docker network (e.g. http://core-backend:8080)")
	}
	// Team mail (README, "Ekip postası"): SKYNOTIFY_TEAM_SEND, off unless on.
	teamSend, err := teams.SwitchFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid Team mail configuration")
	}
	if err := checkTeamSend(teamSend, trackingConfig.CoreURL, sendLanes, preferenceGate); err != nil {
		log.Fatal().Err(err).Msg("invalid Team mail configuration")
	}
	// Mail onayı's notifications in the inbox too (docs/inbox.md).
	approvalInbox, err := handlers.ApprovalInboxFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid Mail onayı inbox configuration")
	}
	// The inbox among the channels of a send made by hand (docs/inbox.md).
	manualInbox, err := handlers.ManualInboxFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid inbox channel configuration")
	}
	// A time for a News send and for a Mail onayı request
	// (docs/zamanlanmis-gonderim.md).
	newsApprovalSchedule, err := handlers.NewsApprovalScheduleFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid schedule configuration")
	}
	newsSends.Options.Schedule = newsApprovalSchedule
	inboxMetrics := &handlers.InboxMetrics{}
	newsSends.Options.Inbox, newsSends.Options.InboxMetrics = manualInbox, inboxMetrics
	newsSends.Options.AddressLink = unsubscribeConfig.Link
	// The push channel (docs/push.md): SKYNOTIFY_PUSH, off unless set.
	pushConfig, err := push.ConfigFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid push configuration")
	}
	pushMode := pushConfig.Mode()
	if pushMode.Writes() && trackingConfig.CoreURL == "" {
		log.Fatal().Msg("SKYNOTIFY_PUSH=validate and on need CORE_URL, core's address on the Docker network (e.g. http://core-backend:8080)")
	}
	// A stop signal ends a wait for another process's migrations, never a
	// migration under way. Off, the migration job (`skynotify-backend
	// migrate`) owns the schema and the server touches none of it.
	version, ran, migrationErr := migrations.OnStartup(stop, migrationConfig, cfg.DatabaseURL)
	switch {
	case migrationErr != nil && stop.Err() != nil:
		log.Info().Err(migrationErr).Msg("stop signal while waiting for another process's migrations: exiting")
		return
	case migrationErr != nil:
		log.Fatal().Err(migrationErr).Msg("database migration failed")
	case ran:
		log.Info().Uint("version", version).Msg("database migrations applied")
	default:
		log.Warn().Msg("database migrations disabled: DATABASE_MIGRATIONS_MODE is not apply")
	}

	conn, err := pgxpool.New(context.Background(), cfg.DatabaseURL)
	if err != nil {
		log.Fatal().Err(err).Msg("error connecting to database")
	}
	// /ready pings on a connection of its own (docs/health-and-shutdown.md).
	readinessDatabase, err := openReadinessDatabase(cfg.DatabaseURL)
	if err != nil {
		log.Fatal().Err(err).Msg("error configuring readiness")
	}
	readiness := health.NewReadiness(readinessDatabase, health.Options{
		Logf: func(format string, args ...any) { log.Warn().Msgf(format, args...) },
		// KEYCLOAK_REALM_URL must be the realm's issuer (/v1 checks every
		// token's iss against it): a mismatch keeps the task not ready, the
		// container's health check included.
		Gate: middlewares.StartIssuerCheck(context.Background(), cfg.KeycloakRealmURL),
	})
	// Closed in this order once shutdown has stopped everything else.
	var closers []closing

	if keycloakAdminURL != "" {
		log.Info().Str("admin_url", keycloakAdminURL).Msg("keycloak admin REST: KEYCLOAK_ADMIN_URL (tokens are still checked against KEYCLOAK_REALM_URL)")
	}
	kcClient := keycloak.NewClient(cfg.KeycloakRealmURL, keycloakAdminURL, cfg.KeycloakServiceClientID, cfg.KeycloakServiceClientSecret)

	log.Info().Str("mode", string(trackingConfig.Mode)).Str("base_url", trackingConfig.BaseURL).Str("core_url", trackingConfig.CoreURL).
		Msg("open and click tracking (SKYNOTIFY_TRACKING)")
	logSystemTracking(trackingConfig)
	logOperatorTracking(trackingConfig)
	log.Info().Str("mode", string(trackingRetention)).Int("event_retention_days", tracking.EventRetentionDays).Int64("max_rows", trackingRetentionMaxRows).
		Msg("open and click tracking retention (SKYNOTIFY_TRACKING_RETENTION)")
	log.Info().Str("mode", string(recipientRetention)).Int("content_retention_days", contentRetentionDays).Int64("max_rows", recipientRetentionMaxRows).
		Msg("recipient retention (SKYNOTIFY_RECIPIENT_RETENTION)")
	logSendLanes(sendLanes)
	logBounceReader(bounceReaderConfig)
	logUnsubscribeLink(unsubscribeConfig)
	logNewsSend(newsSends)
	var pushPreferences push.PreferenceReader
	if trackingConfig.CoreURL != "" {
		coreClient := consent.NewClient(trackingConfig.CoreURL, kcClient, nil)
		consentGate.Core = coreClient
		preferenceGate.Core = coreClient
		newsSends.Options.Owners = coreClient
		pushPreferences = coreClient
	}
	log.Info().Bool("promotional", consentGate.Promotional).Bool("list_consent", consentGate.ListConsent).Bool("core", consentGate.Core != nil).
		Msg("contact consents (SKYNOTIFY_PROMOTIONAL, SKYNOTIFY_LIST_CONSENT)")
	log.Info().Bool("bulk_preference", preferenceGate.On).Bool("core", preferenceGate.Core != nil).
		Msg("bulk preference check (SKYNOTIFY_BULK_PREFERENCE)")
	// Which Teams a person leads is core's to say; nil while Team mail is off.
	var teamLeaders teams.Reader
	if teamSend {
		teamLeaders = teams.NewCore(trackingConfig.CoreURL, kcClient, nil)
	}
	log.Info().Bool("team_send", teamSend).Msg("Team mail (SKYNOTIFY_TEAM_SEND)")
	log.Info().Bool("approval_inbox", approvalInbox).Msg("Mail onayı notifications in the inbox (SKYNOTIFY_APPROVAL_INBOX)")
	log.Info().Str("mode", string(pushMode)).Msg("push deliveries (SKYNOTIFY_PUSH)")
	db := database.NewStore(conn)
	mailerService := mailer.NewMailer(db, mailer.SMTPConfig{
		FromEmail: cfg.SMTPFrom,
		Host:      cfg.SMTPHost,
		Port:      cfg.SMTPPort,
		User:      cfg.SMTPUser,
		Password:  cfg.SMTPPass,
		FQDN:      cfg.SMTPFQDN,
		Plain:     cfg.SMTPPlain,
	}, mailSender, mailer.WithQueueLease(queueLease), mailer.WithRateBudget(rateBudget),
		mailer.WithBulkGuard(bulkGuard),
		mailer.WithReservedDomainsRefused(),
		mailer.WithSendLanes(sendLanes),
		// With the reader, a relay that offers DSN is asked for failure
		// reports with the headers only (RET=HDRS NOTIFY=FAILURE).
		mailer.WithDSNRequest(bounceReaderConfig.Mode != bouncereader.ModeOff),
		mailer.WithConsentGate(consentGate),
		mailer.WithPreferenceGate(preferenceGate),
		mailer.WithInboxWritten(inboxMetrics.WroteSend),
		mailer.WithTracking(mailer.Tracking{
			Config:      trackingConfig,
			Preferences: tracking.NewCoreClient(trackingConfig.CoreURL, kcClient, nil),
			Accounts:    kcClient,
		}))

	log.Info().Str("mode", string(audienceMode)).Str("audience", cfg.KeycloakClientID).Msg("v1 token audience check (V1_TOKEN_AUDIENCE_MODE)")
	authMiddleware := middlewares.NewAuthMiddleware(cfg.KeycloakClientID, cfg.KeycloakRealmURL, audienceMode)
	// core's events on skynotify.core (README "Olaylar"):
	// EVENTS_ENABLED (off by default) and the broker's RABBITMQ_*.
	eventsConf, err := eventsConfigFromEnv(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid events configuration")
	}
	gateConfig, err := accessgate.ConfigFromEnv(config.Value, cfg.KeycloakRealmURL)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid account access gate configuration")
	}
	// The gate on /v1 (docs/account-access-gate.md): its mode, and the source
	// it reads, core's markers in the shared Redis, SkyNotify's own record
	// (account_blocks) or both compared.
	gateMetrics := accessgate.NewMetrics(gateConfig.Mode, gateConfig.Source)
	ownRecord := accessgate.NewPostgresGate(accessgate.NewStore(conn))
	var gateSource, erasureMarker accessgate.Reader
	if gateConfig.NeedsRedis() {
		redisClient, redisErr := accessgate.NewRedisClient(gateConfig)
		if redisErr != nil {
			log.Fatal().Err(redisErr).Msg("error configuring account access gate")
		}
		closers = append(closers, closing{name: "the account access gate's Redis client", close: func() { _ = redisClient.Close() }})
		gateSource = accessgate.NewRedisGate(redisClient, gateConfig.Issuer, gateConfig.OperationTimeout)
		if gateConfig.Source == accessgate.SourceCompare {
			gateSource = accessgate.NewCompareGate(gateSource, ownRecord, gateMetrics, log.Logger)
		}
		// While the gate reads Redis, core's marker says whether core is
		// erasing a person (the Erasure command), as before.
		erasureMarker = gateSource
	} else if gateConfig.Mode != accessgate.ModeOff {
		gateSource = ownRecord
	}
	var accountAccessGate accessgate.Reader
	if gateSource != nil {
		accountAccessGate = accessgate.NewGate(gateConfig.Mode, gateSource, gateMetrics, log.Logger)
	}
	// The Erasure command: core's marker while the gate reads Redis;
	// otherwise the own record, then core's member read (CORE_URL).
	var coreMembers accessgate.Members
	if client := coremembers.NewClient(trackingConfig.CoreURL, kcClient, nil); client != nil {
		coreMembers = client
	}
	erasureCheck := accessgate.NewErasureCheck(erasureMarker, conn, coreMembers)
	log.Info().Str("mode", string(gateConfig.Mode)).Str("source", string(gateConfig.Source)).Bool("core_members", coreMembers != nil).
		Msg("account access gate (ACCOUNT_ACCESS_GATE_MODE, ACCOUNT_ACCESS_GATE_SOURCE)")
	if gateConfig.Source != accessgate.SourceRedis && !eventsConf.Enabled {
		log.Warn().Str("source", string(gateConfig.Source)).
			Msg("account access gate: the own record is read but EVENTS_ENABLED is off: only core's Erasure command writes it")
	}

	trustedProxies, err := trustedProxyRanges(config.Value)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid trusted proxy configuration")
	}
	log.Info().Str("ranges", strings.Join(trustedProxies, ",")).Msg("trusted proxy ranges")

	templateHandler := handlers.NewTemplateHandler(db)
	listHandler := handlers.NewListHandler(db, kcClient)
	var newsCMS handlers.NewsSources
	if newsSends.CMSURL != "" {
		newsCMS = news.NewCMS(newsSends.CMSURL, nil)
	}
	newsHandler := handlers.NewNewsSendHandler(db, mailerService,
		news.NewCMS(newsSends.CMSURL, nil), news.NewCore(trackingConfig.CoreURL, kcClient, nil), newsSends.Options)
	mailHandler := handlers.NewMailHandler(db, mailerService, kcClient, handlers.WithContentRetentionDays(contentRetentionDays), handlers.WithFormSourceLimit(formsSourceConfig.MaxRecipients), handlers.WithMessageIDDomain(cfg.SMTPFQDN), handlers.WithBounceMailboxes(bounceReaderConfig.Mailboxes), handlers.WithNewsSources(newsCMS), handlers.WithNewsSchedules(newsHandler), handlers.WithManualInbox(manualInbox), handlers.WithSendInboxMetrics(inboxMetrics), handlers.WithNewsApprovalSchedule(newsApprovalSchedule))
	approvalHandler := handlers.NewMailApprovalHandler(db, mailerService, kcClient, handlers.MailApprovalOptions{
		ClientID:     cfg.KeycloakClientID,
		UIURL:        config.Value("SKYNOTIFY_UI_URL"),
		Teams:        teamLeaders,
		Inbox:        approvalInbox,
		ManualInbox:  manualInbox,
		Schedule:     newsApprovalSchedule,
		InboxMetrics: inboxMetrics,
		NDRMailboxes: bounceReaderConfig.Mailboxes,
	})
	erasureHandler := handlers.NewAccountErasureHandler(db, erasuretoken.NewVerifier(erasureTokenConfig(cfg)), accountAccessGate, erasureCheck)
	withdrawalHandler := handlers.NewTrackingWithdrawalHandler(erasuretoken.NewVerifier(withdrawalTokenConfig(cfg)), accountAccessGate)

	// The background work's context: shutdown cancels it only after the
	// mailer has stopped (or its time ran out), which cuts off a send still
	// in progress and leaves its row to the lease.
	workers, stopWorkers := context.WithCancel(context.Background())
	defer stopWorkers()
	// core's events (README "Olaylar"): the consumer of
	// skynotify.core with EVENTS_ENABLED=true, the cleanup of consumed_events
	// always. They stop with the background work.
	coreEvents, err := startCoreEvents(workers, eventsConf, conn, logger)
	if err != nil {
		log.Fatal().Err(err).Msg("core's events")
	}
	log.Info().Str("events", eventsConf.String()).Str("queue", "skynotify.core").Msg("core's events (EVENTS_ENABLED)")

	httpObs := obs.NewHTTP(obs.HTTPOptions{Logger: logger})
	app := newApp(vld, trustedProxies, httpObs)

	handlers.NewTrackingPublicHandler(db, trackingConfig).Register(app)
	handlers.NewUnsubscribePublicHandler(db, unsubscribeConfig).Register(app)
	registerPublicRoutes(app, accountAccessGate, readiness)
	var pushResults *push.ResultMetrics
	if pushMode.Writes() {
		pushResults = &push.ResultMetrics{}
	}
	registerMetricsRoute(app, gateMetrics, coreEvents, mailerService, inboxMetrics, httpObs, runtimeMetrics{}, push.NewQueueMetrics(db, pushMode), pushResults)
	// Before registerPersonAndAPIRoutes: /v1's skynotify:access chain must
	// never run for core's service calls (their tokens have no such role).
	registerServiceRoutes(app, erasureHandler, withdrawalHandler)
	registerPersonAndAPIRoutes(app, authMiddleware, accountAccessGate, teamLeaders, apiHandlers{
		inbox:         handlers.NewInboxHandler(db),
		device:        handlers.NewDeviceHandler(db),
		emailDelivery: handlers.NewEmailDeliveryHandler(db),
		team:          handlers.NewTeamMailHandler(teamLeaders, kcClient),
		template:      templateHandler,
		list:          listHandler,
		mail:          mailHandler,
		formsSource:   formsSourceConfig,
		approval:      approvalHandler,
		notification:  handlers.NewNotificationHandler(db, mailerService, kcClient, handlers.WithInboxMetrics(inboxMetrics), handlers.WithPush(pushMode), handlers.WithAddressLink(unsubscribeConfig.Link)),
		suppression:   handlers.NewSuppressionHandler(db),
		newsSend:      newsHandler,
		newsResults:   handlers.NewNewsResultsHandler(db, bounceReaderConfig.Mailboxes),
		newsClosure:   handlers.NewNewsAddressClosureHandler(db),
	})

	// Paused (MAIL_SENDER=paused), this only puts back the processing rows
	// whose lease ran out: the API, /ready and the erase endpoint serve as
	// ever, and nothing is sent.
	mailerService.Start(workers, 3)
	// The scheduled sends (docs/zamanlanmis-gonderim.md). MAIL_SENDER=paused
	// does not hold them: a send that fires is queued, as one sent now is.
	schedulesStopped := make(chan struct{})
	go func() {
		defer close(schedulesStopped)
		schedules := handlers.NewScheduleRunner(db, mailerService, kcClient, newsHandler, cfg.KeycloakClientID, config.Value("SKYNOTIFY_UI_URL"))
		fireScheduledSends(workers, scheduleInterval, schedules.FireDue, approvalHandler.FireScheduled)
	}()
	approvalsStopped := make(chan struct{})
	go func() {
		defer close(approvalsStopped)
		expireMailApprovals(workers, approvalHandler, time.Minute)
	}()
	contentSweepStopped := make(chan struct{})
	go func() {
		defer close(contentSweepStopped)
		clearMailContent(workers, db, contentRetentionDays, viewRetentionDays, contentSweepInterval)
	}()
	inboxSweepStopped := make(chan struct{})
	go func() {
		defer close(inboxSweepStopped)
		sweepInbox(workers, db, inboxSweepInterval)
	}()
	bounceReaderStopped := make(chan struct{})
	go func() {
		defer close(bounceReaderStopped)
		bouncereader.New(db, cfg.SMTPFQDN, bounceReaderConfig, bouncereader.WithLogger(log.Logger)).Run(workers)
	}()
	trackingRetentionStopped := make(chan struct{})
	go func() {
		defer close(trackingRetentionStopped)
		runTrackingRetention(workers, db, database.TrackingRetentionOptions{Mode: trackingRetention, BrakeMaxRows: trackingRetentionMaxRows, OnlyIfDue: true}, trackingRetentionCheckInterval)
	}()
	recipientRetentionStopped := make(chan struct{})
	go func() {
		defer close(recipientRetentionStopped)
		accounts, _ := kcClient.(keycloak.AccountFinder)
		runRecipientRetention(workers, db, database.RecipientRetentionOptions{
			Mode: recipientRetention, ContentRetentionDays: contentRetentionDays, Accounts: accounts,
			BrakeMaxRows: recipientRetentionMaxRows, OnlyIfDue: true,
		}, recipientRetentionCheckInterval)
	}()

	addr := fmt.Sprintf(":%d", 3000)
	if cfg.AppPort != 0 {
		addr = fmt.Sprintf(":%d", cfg.AppPort)
	}
	// Fiber's Listen network, opened here so that shutdown can close it.
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		log.Fatal().Err(err).Msg("error starting server")
	}

	pushStopped := startPush(stop, pushMode, mailSender, func(ctx context.Context) {
		pushConfig.Run(ctx, db, kcClient, pushPreferences, pushResults)
	})
	closers = append(closers,
		closing{name: "the readiness database pool", close: readinessDatabase.Close},
		closing{name: "the database pool", close: conn.Close},
		tracingClosing(shutdownTracing),
	)
	err = serve(stop, app, ln, shutdownPlan{
		Readiness:    readiness,
		HTTPDrain:    httpDrainTimeout,
		Total:        shutdownTimeout,
		StopMailer:   mailerService.Stop,
		SendCutGrace: sendCutGrace,
		StopWorkers:  stopWorkers,
		Wait: append([]stopping{
			{name: "the scheduled sends", done: schedulesStopped},
			{name: "the mail approval expiry sweep", done: approvalsStopped},
			{name: "the mail content sweep", done: contentSweepStopped},
			{name: "the inbox sweep", done: inboxSweepStopped},
			{name: "the bounce reader", done: bounceReaderStopped},
			{name: "the tracking retention run", done: trackingRetentionStopped},
			{name: "the recipient retention run", done: recipientRetentionStopped},
			{name: "the mailer's sends", done: mailerService.Stopped()},
			pushStopped,
		}, coreEvents.stopped...),
		Close: closers,
		Logf:  func(format string, args ...any) { log.Info().Msgf(format, args...) },
	})
	if err != nil {
		log.Fatal().Err(err).Msg("error starting server")
	}
}

// logBounceReader writes the NDR reader's mode and mailboxes, and the
// certificate's thumbprint and expiry when it reads. Nothing secret.
func logBounceReader(config bouncereader.Config) {
	line := log.Info().Str("mode", string(config.Mode))
	if config.Mode != bouncereader.ModeOff {
		line = line.Strs("mailboxes", config.Mailboxes).Dur("interval", bouncereader.PollInterval)
		if creds := config.Credentials; creds != nil {
			line = line.Str("certificate_x5t_s256", creds.Thumbprint()).Time("certificate_not_after", creds.NotAfter())
			if time.Until(creds.NotAfter()) <= 0 {
				log.Warn().Time("certificate_not_after", creds.NotAfter()).
					Msg("bounce reader: the skynotify-posta certificate has expired: Entra refuses its tokens, the reader cannot read the mailboxes; renew it (ops/wizards/skynotify-posta-app-kaydi.sh)")
			}
		}
	}
	line.Msg("bounce reader (SKYNOTIFY_BOUNCE_READER, SKYNOTIFY_BOUNCE_MAILBOXES)")
}

// logSendLanes writes how each sender lane sends: its transport and From,
// the Reply-To, and the certificate's thumbprint and expiry. Nothing secret.
func logSendLanes(lanes mailer.SendLanes) {
	line := log.Info()
	for _, lane := range mailer.Lanes {
		config := lanes.Lane(lane)
		line = line.Str(string(lane), string(config.Transport))
		if config.From != nil {
			line = line.Str(string(lane)+"_from", config.From.Address)
		}
	}
	if lanes.ReplyTo != nil {
		line = line.Str("reply_to", lanes.ReplyTo.Address)
	}
	line = line.Bool("list_unsubscribe", lanes.ListUnsubscribe)
	line = line.Bool("mail_purpose", lanes.Purpose)
	if lanes.ListUnsubscribe && lanes.Lane(mailer.LaneDuyuru).Transport == mailer.TransportOff {
		log.Warn().Msg("sender lanes: SKYNOTIFY_LIST_UNSUBSCRIBE is on but the duyuru lane is off: no mail carries List-Unsubscribe until SKYNOTIFY_SEND_DUYURU is graph or xoauth2")
	}
	if creds := lanes.Credentials; creds != nil {
		line = line.Str("graph_client_id", creds.ClientID).Str("certificate_x5t_s256", creds.Thumbprint()).
			Time("certificate_not_after", creds.NotAfter())
		switch left := time.Until(creds.NotAfter()); {
		case left <= 0:
			log.Warn().Time("certificate_not_after", creds.NotAfter()).
				Msg("sender lanes: the skynotify-posta certificate has expired: Entra refuses its tokens, the lanes that are on cannot send; renew it (ops/wizards/skynotify-posta-app-kaydi.sh)")
		case left < 30*24*time.Hour:
			log.Warn().Time("certificate_not_after", creds.NotAfter()).
				Msg("sender lanes: the skynotify-posta certificate expires within 30 days; renew it (ops/wizards/skynotify-posta-app-kaydi.sh)")
		}
	}
	line.Msg("sender lanes (SKYNOTIFY_SEND_HESAP, SKYNOTIFY_SEND_BILGI, SKYNOTIFY_SEND_DUYURU, SKYNOTIFY_LIST_UNSUBSCRIBE, SKYNOTIFY_MAIL_PURPOSE)")
}

// logSystemTracking says at startup whether the mail services send is
// tracked (SKYNOTIFY_TRACKING_SYSTEM): mode is what applies, on only with
// SKYNOTIFY_TRACKING on. Asked for with tracking off, it warns: nothing is
// tracked, and SkyNotify starts all the same.
func logSystemTracking(cfg tracking.Config) {
	mode := tracking.ModeOff
	if cfg.SystemOn() {
		mode = tracking.ModeOn
	}
	event := log.Info()
	if cfg.System == tracking.ModeOn && !cfg.On() {
		event = log.Warn()
	}
	event.Str("mode", string(mode)).Str("requested", string(cfg.System)).
		Msg("open and click tracking of system mail (SKYNOTIFY_TRACKING_SYSTEM; on only with SKYNOTIFY_TRACKING=on)")
}

// logOperatorTracking says at startup whether every send a person queues is
// tracked (SKYNOTIFY_TRACKING_OPERATOR), as logSystemTracking does for the
// mail services send: mode is what applies, on only with SKYNOTIFY_TRACKING on.
func logOperatorTracking(cfg tracking.Config) {
	mode := tracking.ModeOff
	if cfg.OperatorOn() {
		mode = tracking.ModeOn
	}
	event := log.Info()
	if cfg.Operator == tracking.ModeOn && !cfg.On() {
		event = log.Warn()
	}
	event.Str("mode", string(mode)).Str("requested", string(cfg.Operator)).
		Msg("open and click tracking of every operator send (SKYNOTIFY_TRACKING_OPERATOR; on only with SKYNOTIFY_TRACKING=on)")
}

// trackingConfigFromEnv validates tracking before any service starts. Routes
// now exist, but production enablement still waits for the rollout gates.
func trackingConfigFromEnv(getenv func(string) string) (tracking.Config, error) {
	return tracking.ConfigFromEnv(getenv)
}

// erasureTokenConfig is how the erase route checks core's token: the exact
// issuer KEYCLOAK_REALM_URL and that realm's keys. KEYCLOAK_ADMIN_URL plays
// no part.
func erasureTokenConfig(cfg config.Config) erasuretoken.Config {
	return erasuretoken.Config{
		Issuer:         cfg.KeycloakRealmURL,
		JWKSURL:        cfg.KeycloakRealmURL + "/protocol/openid-connect/certs",
		ResourceClient: cfg.KeycloakClientID,
	}
}

// withdrawalTokenConfig is how the tracking withdrawal route checks core's
// token: as the erase route's, but core's own client with SkyNotify's
// withdraw role, never core-erasure's.
func withdrawalTokenConfig(cfg config.Config) erasuretoken.Config {
	tokens := erasureTokenConfig(cfg)
	tokens.CallerClientID = erasuretoken.WithdrawCallerClientID
	tokens.Role = erasuretoken.WithdrawRole
	return tokens
}

// apiHandlers are the handlers of a person's own routes and of /v1.
type apiHandlers struct {
	inbox         handlers.InboxHandler
	device        handlers.DeviceHandler
	emailDelivery handlers.EmailDeliveryHandler
	team          handlers.TeamMailHandler
	template      handlers.TemplateHandler
	list          handlers.ListHandler
	mail          handlers.MailHandler
	formsSource   middlewares.FormsSourceConfig
	approval      handlers.MailApprovalHandler
	notification  handlers.NotificationHandler
	suppression   handlers.SuppressionHandler
	newsSend      handlers.NewsSendHandler
	newsResults   *handlers.NewsResultsHandler
	newsClosure   *handlers.NewsAddressClosureHandler
}

// registerPersonAndAPIRoutes serves a person's own routes and Team mail's,
// each in its own chain, then /v1 behind skynotify:access. Order matters:
// a route of the earlier chains ends its chain, so /v1's never runs for it.
func registerPersonAndAPIRoutes(app *fiber.App, auth middlewares.AuthMiddleware, gate accessgate.Reader, leaders teams.Reader, h apiHandlers) {
	app.Use("/v1", exposeHeaders)

	// Before protectedAPI: /v1/me is a person's own, with no role, and must
	// not go through /v1's skynotify:access chain.
	registerInboxRoutes(app, auth, gate, h.inbox)
	registerDeviceRoutes(app, auth, gate, h.device)
	registerEmailDeliveryRoutes(app, auth, gate, h.emailDelivery)
	registerAccessRoutes(app, auth, gate, handlers.NewAccessHandler(leaders))
	// Before protectedAPI too: a Leader without skynotify:access reaches
	// these, and only these.
	registerTeamMailRoutes(app, auth, gate, leaders, h.team, h.approval, h.template)

	api := protectedAPI(app, auth, gate)

	registerTemplateRoutes(api, auth, h.template)

	registerListRoutes(api, auth, h.list)

	registerFormMailSourceRoutes(api, auth, h.mail, h.formsSource)
	registerMailTaskRoutes(api, auth, h.mail)
	registerMailApprovalRoutes(api, auth, h.approval)
	registerNotificationRoutes(api, auth, h.notification)
	registerSuppressionRoutes(api, auth, h.suppression)
	registerNewsSendRoutes(api, auth, h.newsSend)
	registerApprovedNewsRoutes(api, auth, h.newsSend, h.mail)
	registerNewsResultsRoutes(api, auth, h.newsResults)
	registerNewsAddressClosureRoute(api, auth, h.newsClosure)
}

// registerListRoutes serves the mailing lists: written with
// skynotify:lists:write, read with skynotify:lists:read or
// skynotify:mails:read (DK reads them and writes nothing; see
// registerTemplateRoutes).
func registerListRoutes(api fiber.Router, auth middlewares.AuthMiddleware, list handlers.ListHandler) {
	lists := api.Group("/mailing_lists")
	lists.Post("/", auth.RequireAnyPermission(handlers.WriteLists...), list.CreateList)
	lists.Get("/", auth.RequireAnyPermission(handlers.ReadLists...), list.GetLists)
	lists.Get("/:id", auth.RequireAnyPermission(handlers.ReadLists...), list.GetList)
	lists.Patch("/:id", auth.RequireAnyPermission(handlers.WriteLists...), list.UpdateList)
	lists.Delete("/:id", auth.RequireAnyPermission(handlers.WriteLists...), list.DeleteList)
	lists.Post("/:id/restore", auth.RequireAnyPermission(handlers.WriteLists...), list.RestoreList)
	lists.Post("/:id/recipients", auth.RequireAnyPermission(handlers.WriteLists...), list.AddRecipient)
	lists.Get("/:id/recipients", auth.RequireAnyPermission(handlers.ReadLists...), list.GetRecipients)
	lists.Delete("/:id/recipients/:recipientId", auth.RequireAnyPermission(handlers.WriteLists...), list.RemoveRecipient)
}

// registerTemplateRoutes serves the Mail templates: written with
// skynotify:templates:write, read with skynotify:templates:read or
// skynotify:mails:read. Who reads the sends reads what they are made of —
// the templates, the notification types, the lists and their recipients and
// the suppression list — and writes none of it: that is how DK reads
// everything in SkyNotify and writes nothing (e-skylab ADR-0077).
// DK holds skynotify:mails:read and none of templates:read,
// lists:read or the suppression roles, which open the send form or a write
// (e-skylab-keycloak config/reconcile-account-center.sh, dk-read-only.sh).
func registerTemplateRoutes(api fiber.Router, auth middlewares.AuthMiddleware, template handlers.TemplateHandler) {
	templates := api.Group("/templates")
	templates.Post("/", auth.RequireAnyPermission(handlers.WriteTemplates...), template.CreateTemplate)
	templates.Get("/", auth.RequireAnyPermission(handlers.ReadTemplates...), template.GetTemplates)
	templates.Get("/:id", auth.RequireAnyPermission(handlers.ReadTemplates...), template.GetTemplate)
	templates.Patch("/:id", auth.RequireAnyPermission(handlers.WriteTemplates...), template.UpdateTemplate)
	templates.Delete("/:id", auth.RequireAnyPermission(handlers.WriteTemplates...), template.DeleteTemplate)
	templates.Get("/by-key/:key", auth.RequireAnyPermission(handlers.ReadTemplates...), template.GetTemplateByKey)
	templates.Put("/by-key/:key", auth.RequireAnyPermission(handlers.WriteTemplates...), template.UpsertTemplateByKey)
	templates.Post("/:id/restore", auth.RequireAnyPermission(handlers.WriteTemplates...), template.RestoreTemplate)
	templates.Get("/:id/versions", auth.RequireAnyPermission(handlers.ReadTemplates...), template.ListTemplateVersions)
	templates.Get("/:id/versions/:versionId", auth.RequireAnyPermission(handlers.ReadTemplates...), template.GetTemplateVersion)
	templates.Post("/:id/required-variables", auth.RequireAnyPermission(handlers.WriteTemplates...), template.AddRequiredVariable)
	templates.Delete("/:id/required-variables/:name", auth.RequireAnyPermission(handlers.WriteTemplates...), template.RemoveRequiredVariable)
	templates.Put("/:id/variable-labels/:name", auth.RequireAnyPermission(handlers.WriteTemplates...), template.SetVariableLabel)
	templates.Delete("/:id/variable-labels/:name", auth.RequireAnyPermission(handlers.WriteTemplates...), template.RemoveVariableLabel)
	templates.Post("/:id/drafts", auth.RequireAnyPermission(handlers.WriteTemplates...), template.SaveTemplateDraft)
	templates.Post("/:id/versions/:versionId/publish", auth.RequireAnyPermission(handlers.WriteTemplates...), template.PublishTemplateVersion)
	templates.Post("/:id/versions/:versionId/restore", auth.RequireAnyPermission(handlers.WriteTemplates...), template.RestoreTemplateVersion)
	templates.Post("/:id/versions/:versionId/discard", auth.RequireAnyPermission(handlers.WriteTemplates...), template.DiscardTemplateVersion)
	templates.Put("/:id/content-sensitive", auth.RequireAnyPermission(handlers.WriteTemplates...), template.SetContentSensitive)
	templates.Get("/:id/content-sensitive/events", auth.RequireAnyPermission(handlers.ReadTemplates...), template.ListContentSensitiveEvents)
}

func registerFormMailSourceRoutes(api fiber.Router, auth middlewares.AuthMiddleware, mail handlers.MailHandler, cfg middlewares.FormsSourceConfig) {
	sources := api.Group("/form_mail_sources")
	sources.Post("/", auth.RequireAnyPermission("skynotify:mails:send", "skynotify:mails:write"), middlewares.RequireFormsSourceService(cfg), mail.CreateFormSource)
	sources.Get("/:id", mail.GetFormSource)
}

func registerMailTaskRoutes(api fiber.Router, auth middlewares.AuthMiddleware, mail handlers.MailHandler) {
	tasks := api.Group("/mail_tasks")
	tasks.Post("/", auth.RequireAnyPermission(handlers.SendToLists...), mail.CreateTask)
	tasks.Post("/single", auth.RequireAnyPermission(handlers.SendToPeople...), mail.SendSingle)
	// The mail of a send not made yet, to a few addresses its sender names.
	tasks.Post("/test", auth.RequireAnyPermission(handlers.SendToPeople...), mail.SendTest)
	// The same two for later, at paths of their own: an image from before
	// scheduling answers 404 instead of sending at once what it was asked to
	// send later (docs/zamanlanmis-gonderim.md).
	tasks.Post("/scheduled/list", auth.RequireAnyPermission(handlers.SendToLists...), mail.ScheduleTask)
	tasks.Post("/scheduled/single", auth.RequireAnyPermission(handlers.SendToPeople...), mail.ScheduleSingle)
	// Forms respondents are a bulk audience like a list: a direct send takes
	// skynotify:mails:write. skynotify:mails:send opens single mails only; its
	// holder submits the source for approval (POST /mail_approvals).
	tasks.Post("/form-source", auth.RequireAnyPermission(handlers.SendToLists...), mail.SendFormSource)
	// Who a send would not reach, before it goes: whoever may send it, or
	// submit it for approval (the handler checks the audience's roles).
	tasks.Post("/skip-count", auth.RequireAnyPermission("skynotify:mails:write", "skynotify:mails:send", "skynotify:templates:read"), mail.CountSkips)
	tasks.Get("/", auth.RequireAnyPermission(handlers.ReadSends...), mail.GetTasks)
	// Before /:id, which would otherwise take "summary" or "report" for a task
	// id.
	tasks.Get("/summary", auth.RequireAnyPermission(handlers.ReadSends...), mail.GetSummary)
	tasks.Get("/report", auth.RequireAnyPermission(handlers.ReadSends...), mail.GetSendReport)
	// CSV files, for who reads the same rows; each download is recorded.
	api.Get("/mail_tasks.csv", auth.RequireAnyPermission(handlers.ReadSends...), mail.DownloadSends)
	tasks.Get("/:id/recipients.csv", auth.RequireAnyPermission(handlers.ReadSends...), mail.DownloadRecipients)
	// A setting, not a send: anyone who may use SkyNotify (skynotify:access).
	tasks.Get("/tracking-mode", mail.GetTrackingMode)
	tasks.Get("/:id", auth.RequireAnyPermission(handlers.ReadSends...), mail.GetTask)
	tasks.Get("/:id/tracking", auth.RequireAnyPermission(handlers.ReadSends...), mail.GetTracking)
	// Its people: skynotify:mails:read, or the send's own sender without it
	// (the handler, handlers.MailsReadRole).
	tasks.Get("/:id/tracking/recipients", mail.GetTrackingRecipients)
	tasks.Get("/:id/queue", auth.RequireAnyPermission(handlers.ReadSends...), mail.GetTaskQueueItems)
	tasks.Get("/:id/events", auth.RequireAnyPermission(handlers.ReadSends...), mail.ListTaskEvents)
	// A send's controls: the handler lets a
	// skynotify:mails:write caller control only their own sends.
	control := auth.RequireAnyPermission(handlers.ControlOwnSends...)
	tasks.Post("/:id/pause", control, mail.PauseTask)
	tasks.Post("/:id/resume", control, mail.ResumeTask)
	tasks.Post("/:id/cancel", control, mail.CancelTask)
	// A send not gone yet: its time, variables and tracking, by the same rule.
	tasks.Patch("/:id/schedule", control, mail.EditSchedule)
	// Retrying a send's failures: who controls every send is
	// skynotify:mails:approve as well; the handler lets a skynotify:mails:write
	// caller retry only their own sends, and puts the uncertain recipients
	// back for skynotify:mails:approve alone.
	tasks.Post("/:id/retry-failed", auth.RequireAnyPermission(handlers.RetryOwnSends...), mail.RetryFailed)
	// Every send's content, as sent, to whoever reads the send: nothing is
	// masked.
	tasks.Get("/:id/queue/:itemId/content", auth.RequireAnyPermission(handlers.ReadSends...), mail.GetQueueItemContent)
	// One recipient's mail and its events (Posta takibi), and the send a
	// Message-ID's row belongs to: skynotify:mails:read, as the queue and the
	// content are (ADR-0074 addendum 2026-11-24). Each read of a mail is
	// recorded, as a read of a person's history is.
	tasks.Get("/:id/queue/:itemId", auth.RequireAnyPermission(handlers.ReadSends...), mail.GetQueueItem)
	api.Get("/mail_queue/:itemId", auth.RequireAnyPermission(handlers.ReadSends...), mail.FindQueueItem)
	// Who opened a sensitive mail: the audit role alone (handlers.AuditReadRole),
	// not the role that opens the content, mails:read.
	tasks.Get("/:id/content-views", auth.RequireAnyPermission(handlers.ReadContentViews...), mail.ListContentViews)
	// Who downloaded a CSV file: the audit role alone too.
	api.Get("/csv_downloads", auth.RequireAnyPermission(handlers.ReadCSVDownloads...), mail.ListCSVDownloads)
	// And who sent a test mail.
	api.Get("/mail_test_sends", auth.RequireAnyPermission(handlers.ReadTestMails...), mail.ListTestMails)

	// A person's own drafts of sends: the handler answers for the caller's
	// alone. Reading and deleting them takes no role beyond skynotify:access;
	// sending one to a list takes SendToLists (the handler).
	drafts := api.Group("/mail_task_drafts")
	drafts.Get("/", mail.ListDrafts)
	drafts.Get("/:id", mail.GetDraft)
	drafts.Put("/:id", auth.RequireAnyPermission(handlers.WriteDrafts...), mail.SaveDraft)
	drafts.Delete("/:id", mail.DeleteDraft)
	drafts.Post("/:id/send", auth.RequireAnyPermission(handlers.SendToPeople...), mail.SendDraft)

	// A person's mail history by address: every reader is recorded.
	recipients := api.Group("/recipients")
	recipients.Get("/history", auth.RequireAnyPermission(handlers.ReadSends...), mail.GetRecipientHistory)
}

// contentSweepInterval is how often the content sweep runs: a send's content
// is gone within it of its retention period ending.
const contentSweepInterval = 5 * time.Minute

// contentSweepBatch is how many sends one statement of the sweep empties. A
// list send can hold thousands of rows with their HTML, so the batch is kept
// small: a run that finds many sends past retention is many short
// transactions rather than a few long ones.
const contentSweepBatch = 20

// viewSweepBatch is how many records of who opened a sensitive mail one
// statement deletes.
const viewSweepBatch = 500

// engineEventRetentionDays is how long the sender engine's events
// (mail_engine_events: counts, no person) are kept.
const engineEventRetentionDays = 90

// clearMailContent empties the content of the sends due — past
// retentionDays, sensitive or not, once none of its rows is still to go out —
// at startup and every interval after (docs/data-lifecycle.md, sent mail
// content). Nothing is masked: a sensitive send is kept as sent. It runs while the sender is paused too: it touches no row still
// to go out. Then it deletes the records of who opened a sensitive mail and of
// who read a mail history (recipient_history_views) or downloaded a CSV file
// (csv_downloads) or sent a test mail (mail_test_sends) older than
// viewRetentionDays, the bounces older than a year
// (bounce.RetentionDays) and the records of reversed unsubscribes and of
// removed suppressions older than three years, the Idempotency-Keys of
// single mails older than 72 hours, the drafts of sends nobody has written for
// 30 days, the sender engine's events older than 90 days, and the attachment records (name, type, size) of the sends it emptied.
// It logs counts only.
func clearMailContent(ctx context.Context, db *database.Store, retentionDays, viewRetentionDays int, interval time.Duration) {
	log.Info().Int("retention_days", retentionDays).Int("view_retention_days", viewRetentionDays).
		Msg("mail content sweep (MAIL_CONTENT_RETENTION_DAYS, SENT_CONTENT_VIEWS_RETENTION_DAYS)")
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		sends, rows, err := db.ClearMailContent(ctx, retentionDays, contentSweepBatch)
		if err != nil && ctx.Err() == nil {
			log.Error().Err(err).Msg("mail content sweep failed")
		}
		if sends > 0 {
			log.Info().Int("sends", sends).Int64("rows", rows).Msg("emptied the content of sends past retention")
		}
		// A Mail attachment's file goes when its row is sent (a trigger);
		// its name and size go with the send's content.
		attachments, err := db.DeleteMailAttachmentRecords(ctx, viewSweepBatch)
		if err != nil && ctx.Err() == nil {
			log.Error().Err(err).Msg("mail attachment record sweep failed")
		}
		if attachments > 0 {
			log.Info().Int64("attachments", attachments).Msg("deleted the attachment records of sends emptied")
		}
		views, err := db.DeleteSentContentViews(ctx, viewRetentionDays, viewSweepBatch)
		if err != nil && ctx.Err() == nil {
			log.Error().Err(err).Msg("sent content views sweep failed")
		}
		if views > 0 {
			log.Info().Int64("views", views).Msg("deleted the records of sensitive mail openings past retention")
		}
		reads, err := db.DeleteRecipientHistoryViews(ctx, viewRetentionDays, viewSweepBatch)
		if err != nil && ctx.Err() == nil {
			log.Error().Err(err).Msg("recipient history reads sweep failed")
		}
		if reads > 0 {
			log.Info().Int64("reads", reads).Msg("deleted the records of mail history reads past retention")
		}
		downloads, err := db.DeleteCSVDownloads(ctx, viewRetentionDays, viewSweepBatch)
		if err != nil && ctx.Err() == nil {
			log.Error().Err(err).Msg("CSV download record sweep failed")
		}
		if downloads > 0 {
			log.Info().Int64("downloads", downloads).Msg("deleted the records of CSV downloads past retention")
		}
		tests, err := db.DeleteTestMails(ctx, viewRetentionDays, viewSweepBatch)
		if err != nil && ctx.Err() == nil {
			log.Error().Err(err).Msg("test mail record sweep failed")
		}
		if tests > 0 {
			log.Info().Int64("tests", tests).Msg("deleted the records of test mails past retention")
		}
		bounces, err := db.DeleteMailBounces(ctx, bounce.RetentionDays, viewSweepBatch)
		if err != nil && ctx.Err() == nil {
			log.Error().Err(err).Msg("bounce sweep failed")
		}
		if bounces > 0 {
			log.Info().Int64("bounces", bounces).Msg("deleted the bounces past retention")
		}
		reactivations, err := db.DeleteUnsubscribeReactivations(ctx, viewSweepBatch)
		if err != nil && ctx.Err() == nil {
			log.Error().Err(err).Msg("unsubscribe reactivation sweep failed")
		}
		if reactivations > 0 {
			log.Info().Int64("reactivations", reactivations).Msg("deleted the records of reversed unsubscribes past three years")
		}
		removals, err := db.DeleteSuppressionRemovals(ctx, viewSweepBatch)
		if err != nil && ctx.Err() == nil {
			log.Error().Err(err).Msg("suppression removal sweep failed")
		}
		if removals > 0 {
			log.Info().Int64("removals", removals).Msg("deleted the records of removed suppressions past three years")
		}
		keys, err := db.DeleteMailTaskIdempotencyKeys(ctx, viewSweepBatch)
		if err != nil && ctx.Err() == nil {
			log.Error().Err(err).Msg("idempotency key sweep failed")
		}
		if keys > 0 {
			log.Info().Int64("keys", keys).Msg("deleted the Idempotency-Keys of single mails past 72 hours")
		}
		drafts, err := db.DeleteSendDrafts(ctx, viewSweepBatch)
		if err != nil && ctx.Err() == nil {
			log.Error().Err(err).Msg("send draft sweep failed")
		}
		if drafts > 0 {
			log.Info().Int64("drafts", drafts).Msg("deleted the drafts of sends nobody has written for 30 days")
		}
		events, err := db.DeleteMailEngineEvents(ctx, engineEventRetentionDays, viewSweepBatch)
		if err != nil && ctx.Err() == nil {
			log.Error().Err(err).Msg("sender engine event sweep failed")
		}
		if events > 0 {
			log.Info().Int64("events", events).Msg("deleted the sender engine's events past retention")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// trackingRetentionCheckInterval is how often the tracking retention run
// checks whether it is due; it runs at most once a day (the receipts say).
const trackingRetentionCheckInterval = time.Hour

// runTrackingRetention runs open and click tracking's retention rules
// (database.RunTrackingRetention) at startup and whenever a run of its mode
// is due, checking every interval. Off, it does nothing. Each run writes its
// receipt (tracking_retention_runs) and one log line of counts; the brake
// and a failure log at error level. Nothing it logs names a person, a token
// or a link.
func runTrackingRetention(ctx context.Context, db *database.Store, opts database.TrackingRetentionOptions, interval time.Duration) {
	if opts.Mode == tracking.RetentionOff {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		trackingRetentionOnce(ctx, db, opts)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// trackingRetentionOnce runs when due: the run checks that itself, holding
// the lock, so two replicas never run it twice in a day.
func trackingRetentionOnce(ctx context.Context, db *database.Store, opts database.TrackingRetentionOptions) {
	report, err := db.RunTrackingRetention(ctx, opts)
	if errors.Is(err, database.ErrTrackingRetentionNotDue) {
		return
	}
	if errors.Is(err, database.ErrTrackingRetentionLocked) {
		log.Info().Str("event", "tracking_retention_locked").Msg("tracking retention: another replica is running it")
		return
	}
	if report == nil {
		if ctx.Err() == nil {
			log.Error().Err(err).Str("event", "tracking_retention_failed").Msg("tracking retention could not start")
		}
		return
	}
	line := log.Info()
	switch {
	case err != nil || report.Status == "failed":
		line = log.Error().Err(err)
	case report.Status == "refused_large" || report.Status == "would_refuse_large":
		line = log.Error().Str("alarm", "tracking_retention_brake")
	case report.Status == "partial":
		line = log.Warn()
	}
	line.Str("event", "tracking_retention_run").Int64("run_id", report.RunID).Str("mode", string(report.Mode)).
		Str("status", report.Status).Time("events_cutoff", report.EventsCutoff).Interface("counts", report.Counts).
		Msg("tracking retention run (receipt in tracking_retention_runs)")
}

// recipientRetentionCheckInterval is how often the recipient retention run
// checks whether it is due; it runs at most once a day (the receipts say).
const recipientRetentionCheckInterval = time.Hour

// runRecipientRetention runs the retention of recipients without an account
// (database.RunRecipientRetention) at startup and whenever a run of its mode
// is due, checking every interval. Off, it does nothing. Each run writes its
// receipt (recipient_retention_runs) and one log line of counts; the brake
// and a failure log at error level. Nothing it logs names a person or an
// address.
func runRecipientRetention(ctx context.Context, db *database.Store, opts database.RecipientRetentionOptions, interval time.Duration) {
	if opts.Mode == database.RecipientRetentionOff {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		recipientRetentionOnce(ctx, db, opts)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// recipientRetentionOnce runs when due: the run checks that itself, holding
// the lock, so two replicas never run it twice in a day.
func recipientRetentionOnce(ctx context.Context, db *database.Store, opts database.RecipientRetentionOptions) {
	report, err := db.RunRecipientRetention(ctx, opts)
	if errors.Is(err, database.ErrRecipientRetentionNotDue) {
		return
	}
	if errors.Is(err, database.ErrRecipientRetentionLocked) {
		log.Info().Str("event", "recipient_retention_locked").Msg("recipient retention: another replica is running it")
		return
	}
	if report == nil {
		if ctx.Err() == nil {
			log.Error().Err(err).Str("event", "recipient_retention_failed").Msg("recipient retention could not start")
		}
		return
	}
	line := log.Info()
	switch {
	case err != nil || report.Status == "failed":
		line = log.Error().Err(err)
	case report.Status == "refused_large" || report.Status == "would_refuse_large":
		line = log.Error().Str("alarm", "recipient_retention_brake")
	case report.Status == "partial":
		line = log.Warn()
	}
	line.Str("event", "recipient_retention_run").Int64("run_id", report.RunID).Str("mode", string(report.Mode)).
		Str("status", report.Status).Interface("counts", report.Counts).
		Msg("recipient retention run (receipt in recipient_retention_runs)")
}

// registerMailApprovalRoutes serves Mail onayı. Anyone who can use SkyNotify —
// the /v1 gate is skynotify:access — follows their own requests. Submitting one
// takes reading what it submits, skynotify:templates:read and for a list
// skynotify:lists:read; the handler checks them, since only
// the body says which. Deciding one takes the approver's role, and the handler
// keeps a submitter's actions to the submitter.
func registerMailApprovalRoutes(api fiber.Router, auth middlewares.AuthMiddleware, approvals handlers.MailApprovalHandler) {
	requests := api.Group("/mail_approvals")
	approver := auth.RequireAnyPermission(handlers.DecideApprovals...)
	requests.Post("/", approvals.Submit)
	requests.Get("/", approvals.List)
	requests.Get("/:id", approvals.Get)
	requests.Post("/:id/approve", approver, approvals.Approve)
	requests.Post("/:id/return", approver, approvals.Return)
	requests.Post("/:id/reject", approver, approvals.Reject)
	requests.Post("/:id/accept", approvals.Accept)
	requests.Post("/:id/decline", approvals.Decline)
	requests.Post("/:id/withdraw", approvals.Withdraw)
	requests.Post("/:id/resubmit", approvals.Resubmit)
	requests.Patch("/:id/schedule", approver, approvals.EditSchedule)
	requests.Post("/:id/cancel", approvals.Cancel)
}

// registerSuppressionRoutes serves the suppression list and the unsubscribe
// record (README, "Geri dönen posta ve bastırma listesi", "Tek tık çıkış
// ucu"): a bounce is removed with skynotify:suppressions:manage, which also
// reads the bounce rate, the NDR reader's state and the addresses with
// repeated soft bounces, an
// unsubscribe reversed only with skynotify:unsubscribes:reactivate, which also
// reads the reversals; either role reads the list. skynotify:mails:read reads
// all of it and writes none (DK, see registerTemplateRoutes).
func registerSuppressionRoutes(api fiber.Router, auth middlewares.AuthMiddleware, suppressions handlers.SuppressionHandler) {
	api.Get("/suppressions.csv", auth.RequireAnyPermission(handlers.ReadSuppressions...), suppressions.Download)
	group := api.Group("/suppressions")
	group.Get("/", auth.RequireAnyPermission(handlers.ReadSuppressions...), suppressions.List)
	group.Get("/reactivations", auth.RequireAnyPermission(handlers.ReadReactivations...), suppressions.Reactivations)
	group.Get("/bounces", auth.RequireAnyPermission(handlers.ReadBounces...), suppressions.Bounces)
	group.Get("/soft-bounces", auth.RequireAnyPermission(handlers.ReadBounces...), suppressions.SoftBounces)
	group.Delete("/:id", auth.RequireAnyPermission(handlers.RemoveBounces...), suppressions.Delete)
	group.Post("/:id/reactivate", auth.RequireAnyPermission(handlers.ReverseUnsubscribes...), suppressions.Reactivate)
}

// registerNotificationRoutes serves POST /notifications to services: a service account's token with
// skynotify:notifications:send, never a person's. The notification types are
// read as templates are (skynotify:templates:read or skynotify:mails:read)
// and written by the Template seed and, their channels and inbox text, by
// operators (skynotify:templates:write).
func registerNotificationRoutes(api fiber.Router, auth middlewares.AuthMiddleware, notifications handlers.NotificationHandler) {
	api.Post("/notifications", auth.RequireAnyPermission(handlers.NotificationsSendRole), middlewares.RequireServiceAccount(), notifications.Send)
	types := api.Group("/notification_types")
	types.Get("/", auth.RequireAnyPermission(handlers.ReadTemplates...), notifications.ListTypes)
	types.Get("/:key", auth.RequireAnyPermission(handlers.ReadTemplates...), notifications.GetType)
	types.Put("/:key", auth.RequireAnyPermission(handlers.WriteTemplates...), notifications.PutType)
	types.Patch("/:key", auth.RequireAnyPermission(handlers.WriteTemplates...), notifications.PatchType)
	types.Get("/:key/revisions", auth.RequireAnyPermission(handlers.ReadTemplates...), notifications.ListTypeRevisions)
	types.Post("/:key/revisions/:revision/restore", auth.RequireAnyPermission(handlers.WriteTemplates...), notifications.RestoreTypeRevision)
	types.Post("/:key/inbox/preview", auth.RequireAnyPermission(handlers.ReadTemplates...), notifications.PreviewInboxText)
}

// registerInboxRoutes serves a person's own inbox
// (ADR 0070) at /v1/me/inbox: a person's own token issued
// for SkyNotify (aud skynotify), no role, the account access gate as on /v1. Each
// route ends its chain, so /v1's skynotify:access chain, registered after
// these, never runs for them.
func registerInboxRoutes(app *fiber.App, auth middlewares.AuthMiddleware, gate accessgate.Reader, inbox handlers.InboxHandler) {
	me := app.Group("/v1/me/inbox")
	person, gated := auth.AuthenticatePerson, middlewares.AccountAccessGate(gate)
	me.Get("/", person, gated, inbox.List)
	me.Get("/counts", person, gated, inbox.Counts)
	me.Post("/read-all", person, gated, inbox.ReadAll)
	me.Post("/seen-all", person, gated, inbox.SeenAll)
	me.Post("/:id/seen", person, gated, inbox.Seen)
	me.Post("/:id/read", person, gated, inbox.Read)
	me.Post("/:id/unread", person, gated, inbox.Unread)
	me.Post("/:id/archive", person, gated, inbox.Archive)
}

// registerDeviceRoutes serves a person's own phones (docs/devices.md) at
// /v1/me/devices with the inbox's chain: a person's own token issued for
// SkyNotify, no role, the account access gate, before /v1's skynotify:access
// chain.
func registerDeviceRoutes(app *fiber.App, auth middlewares.AuthMiddleware, gate accessgate.Reader, devices handlers.DeviceHandler) {
	me := app.Group("/v1/me/devices")
	person, gated := auth.AuthenticatePerson, middlewares.AccountAccessGate(gate)
	me.Get("/", person, gated, devices.List)
	me.Put("/:id", person, gated, devices.Put)
	me.Delete("/:id", person, gated, devices.Delete)
}

// registerEmailDeliveryRoutes serves a person's own e-mail delivery
// at /v1/me/email-delivery: which of their own
// addresses mail does not reach, with the inbox's chain (a person's own token
// issued for SkyNotify, no role, the account access gate), registered before
// /v1's skynotify:access chain as the inbox is.
func registerEmailDeliveryRoutes(app *fiber.App, auth middlewares.AuthMiddleware, gate accessgate.Reader, delivery handlers.EmailDeliveryHandler) {
	app.Get("/v1/me/email-delivery", auth.AuthenticatePerson, middlewares.AccountAccessGate(gate), delivery.Get)
}

// registerAccessRoutes serves what the caller may do in SkyNotify at
// /v1/me/access, so a screen decides its sections and buttons without the
// token: a person's own token issued for SkyNotify, no role needed (nobody's
// answer is all false), the account access gate, registered before /v1's
// skynotify:access chain as the inbox is.
func registerAccessRoutes(app *fiber.App, auth middlewares.AuthMiddleware, gate accessgate.Reader, access handlers.AccessHandler) {
	app.Get("/v1/me/access", auth.AuthenticatePersonWithRoles, middlewares.AccountAccessGate(gate), access.Get)
}

// checkTeamSend says whether Team mail can run: on, it needs CORE_URL (core
// says who leads which Team), SKYNOTIFY_MAIL_PURPOSE=on (each Team's send is
// written with its own category) and SKYNOTIFY_BULK_PREFERENCE=on (a member
// who turned a Team's category off gets none of its mail; ADR-0072 decision
// 3). Anything less stops startup.
func checkTeamSend(on bool, coreURL string, lanes mailer.SendLanes, preferences mailer.PreferenceGate) error {
	switch {
	case !on:
		return nil
	case coreURL == "":
		return errors.New("SKYNOTIFY_TEAM_SEND=on needs CORE_URL, core's address on the Docker network (e.g. http://core-backend:8080)")
	case !lanes.Purpose:
		return errors.New("SKYNOTIFY_TEAM_SEND=on needs SKYNOTIFY_MAIL_PURPOSE=on: each Team's send carries its own category")
	case !preferences.On:
		return errors.New("SKYNOTIFY_TEAM_SEND=on needs SKYNOTIFY_BULK_PREFERENCE=on: a member who turned a Team's category off gets none of its mail")
	}
	return nil
}

// registerTeamMailRoutes serves Team mail (ADR-0067 addendum of 2026-11-08)
// in a chain of its own, registered
// before /v1's skynotify:access chain as the inbox is: the token
// (AuthenticateTeamSender), the account access gate, then skynotify:access or a
// Team core says the caller leads (RequireAccessOrTeamLeader, core's answer
// kept a minute). A Leader without skynotify:access reaches these routes and
// nothing else of SkyNotify; the handlers keep them to Team mail and the free
// announcement. Anyone with skynotify:access goes through as on /v1, and
// never waits for core here. Off (leaders nil), only GET
// /v1/me/team_audiences is served, 404 team_mail.off, and every other route
// stays on /v1 as before.
func registerTeamMailRoutes(app *fiber.App, auth middlewares.AuthMiddleware, gate accessgate.Reader, leaders teams.Reader, team handlers.TeamMailHandler, approvals handlers.MailApprovalHandler, templates handlers.TemplateHandler) {
	if leaders == nil {
		app.Get("/v1/me/team_audiences", func(fiber.Ctx) error { return handlers.ErrTeamMailOff })
		return
	}
	seat := []any{auth.AuthenticateTeamSender, middlewares.AccountAccessGate(gate), middlewares.RequireAccessOrTeamLeader(leaders)}
	route := func(handler fiber.Handler) []any { return append(append([]any{}, seat[1:]...), handler) }
	app.Get("/v1/me/team_audiences", seat[0], route(team.Audiences)...)
	app.Post("/v1/mail_approvals", seat[0], route(approvals.Submit)...)
	app.Get("/v1/mail_approvals", seat[0], route(approvals.List)...)
	app.Get("/v1/mail_approvals/:id", seat[0], route(approvals.Get)...)
	app.Post("/v1/mail_approvals/:id/resubmit", seat[0], route(approvals.Resubmit)...)
	app.Post("/v1/mail_approvals/:id/accept", seat[0], route(approvals.Accept)...)
	app.Post("/v1/mail_approvals/:id/decline", seat[0], route(approvals.Decline)...)
	app.Post("/v1/mail_approvals/:id/withdraw", seat[0], route(approvals.Withdraw)...)
	app.Post("/v1/mail_approvals/:id/cancel", seat[0], route(approvals.Cancel)...)
	// The free announcement's frame, which the form fills and previews.
	app.Get("/v1/templates/by-key/:key", seat[0], route(freeTemplateOrTemplatesRead(leaders, templates.GetTemplateByKey))...)
}

// freeTemplateOrTemplatesRead reads a template by key with
// skynotify:templates:read or skynotify:mails:read, as /v1 does (the role of
// a Leader's seat counts for nothing). The free announcement's frame
// (handlers.FreeTemplateKey), which Team mail sends without that role, is
// read without it too by a Leader: one without skynotify:access (the seat
// asked core already), or one with it whom core names (its answer kept a
// minute; core not answering is 503 for this read only).
func freeTemplateOrTemplatesRead(leaders teams.Reader, read fiber.Handler) fiber.Handler {
	return func(c fiber.Ctx) error {
		roles, _ := c.Locals("roles").([]string)
		switch {
		case handlers.ReadTemplates.Allows(roles) && !middlewares.TeamSeat(c):
			return read(c)
		case c.Params("key") != handlers.FreeTemplateKey:
			return apperrors.ErrForbidden
		case middlewares.TeamSeat(c):
			return read(c)
		}
		sub, _ := c.Locals("user_id").(string)
		led, err := leaders.Led(c.Context(), sub)
		if err != nil {
			log.Warn().Ctx(c.Context()).Err(err).Str("event", "team_mail_leadership_unavailable").Msg("Team mail: core did not say which Teams the caller leads")
			return teams.ErrLeadershipUnavailable
		}
		if len(led) == 0 {
			return apperrors.ErrForbidden
		}
		return read(c)
	}
}

// inboxSweepInterval is how often the inbox sweep runs: an item is gone
// within it of its expiry (reads leave it out from the moment it expires).
const inboxSweepInterval = time.Hour

// inboxSweepBatch is how many inbox items one statement of the sweep deletes.
const inboxSweepBatch = 1000

// sweepInbox deletes the inbox items past their expiry — 90 days after they
// were written, or sooner (ADR 0070; ADR-0062: each service deletes its own
// data with its own job) — the devices not seen for 270 days and the push
// deliveries that are over, at startup and every interval after. It logs the
// counts only.
func sweepInbox(ctx context.Context, db *database.Store, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		deleted, err := db.DeleteExpiredInbox(ctx, time.Now(), inboxSweepBatch)
		if err != nil && ctx.Err() == nil {
			log.Error().Err(err).Str("event", "inbox_sweep_failed").Msg("inbox sweep failed")
		}
		if deleted > 0 {
			log.Info().Str("event", "inbox_sweep").Int64("items", deleted).Msg("deleted inbox items past their expiry")
		}
		unseen, err := db.DeleteUnseenDevices(ctx, time.Now())
		if err != nil && ctx.Err() == nil {
			log.Error().Err(err).Str("event", "device_sweep_failed").Msg("device sweep failed")
		}
		if unseen > 0 {
			log.Info().Str("event", "device_sweep").Int64("devices", unseen).Msg("deleted devices not seen for 270 days")
		}
		expired, err := db.ExpirePushDeliveries(ctx, time.Now())
		if err == nil {
			deleted, err = db.DeleteDonePushDeliveries(ctx, time.Now())
		}
		if err != nil && ctx.Err() == nil {
			log.Error().Err(err).Str("event", "push_sweep_failed").Msg("push delivery sweep failed")
		}
		if err == nil && expired+deleted > 0 {
			log.Info().Str("event", "push_sweep").Int64("expired", expired).Int64("deleted", deleted).Msg("closed push deliveries past their expiry, deleted those done 7 days ago")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// scheduleInterval is how often each process looks for scheduled sends whose
// time has come: a send goes out within it of its time.
const scheduleInterval = 30 * time.Second

// fireScheduledSends fires the scheduled sends that are due, at once and then
// every interval: the sends themselves, and the approved requests whose sends
// are made at their time.
func fireScheduledSends(ctx context.Context, interval time.Duration, fire ...func(context.Context) (int, error)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		for _, due := range fire {
			if _, err := due(ctx); err != nil && ctx.Err() == nil {
				log.Error().Err(err).Msg("could not look for scheduled sends that are due")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// expireMailApprovals expires the requests left undecided past their deadline
// every interval, and tells each submitter. It is the only writer of an
// expiry but one: an action on an overdue request expires it in its own
// transaction and is refused. Reads write nothing; they report an overdue
// request as expired, so nothing a reader sees waits on the sweep.
func expireMailApprovals(ctx context.Context, approvals handlers.MailApprovalHandler, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			expired, err := approvals.ExpireDue(ctx)
			if err != nil {
				log.Error().Err(err).Msg("mail approval expiry sweep failed")
			}
			if expired > 0 {
				log.Info().Int("expired", expired).Msg("expired mail approval requests past their deadline")
			}
		}
	}
}

// defaultTrustedProxyRanges covers the private and loopback space a container
// network hands out. The proxy in front of SkyNotify is itself a container whose
// address inside that network is reassigned whenever it is recreated, so trust
// is expressed as ranges and never as one address.
const defaultTrustedProxyRanges = "10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,127.0.0.0/8,::1/128,fc00::/7"

// trustedProxyRanges reads TRUSTED_PROXY_RANGES as a comma-separated list of
// CIDR ranges; a bare address means that single host. An entry that is neither
// stops startup rather than being skipped, because a typo would quietly either
// trust a spoofable header or stop trusting the real proxy.
func trustedProxyRanges(getenv func(string) string) ([]string, error) {
	raw := strings.TrimSpace(getenv("TRUSTED_PROXY_RANGES"))
	if raw == "" {
		raw = defaultTrustedProxyRanges
	}
	var ranges []string
	for _, field := range strings.Split(raw, ",") {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		if _, _, err := net.ParseCIDR(field); err != nil && net.ParseIP(field) == nil {
			return nil, fmt.Errorf("TRUSTED_PROXY_RANGES: %q is neither a CIDR range nor an IP address", field)
		}
		ranges = append(ranges, field)
	}
	if len(ranges) == 0 {
		return nil, errors.New("TRUSTED_PROXY_RANGES must list at least one CIDR range")
	}
	return ranges, nil
}

// registerPublicRoutes serves liveness, readiness and the API docs.
// /health is liveness: 204 while the process answers (release checks read
// it). /ready is readiness: the task is not shutting down and its database
// answers, then the account access gate (enforce mode only); ?gate=skip, the
// container's health check, leaves the gate out (docs/health-and-shutdown.md).
// A nil readiness asks no database.
func registerPublicRoutes(app *fiber.App, gate accessgate.Reader, readiness *health.Readiness) {
	document := swaggerDocument()
	app.Get("/health", func(c fiber.Ctx) error {
		return c.SendStatus(fiber.StatusNoContent)
	})
	app.Get("/ready", func(c fiber.Ctx) error {
		if err := readiness.Check(c.Context()); err != nil {
			return unavailable(c)
		}
		if gate != nil && c.Query("gate") != "skip" {
			if err := gate.Ready(c.Context()); err != nil {
				return unavailable(c)
			}
		}
		return c.SendStatus(fiber.StatusNoContent)
	})
	app.Get("/docs/openapi.json", func(c fiber.Ctx) error {
		c.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSONCharsetUTF8)
		return c.SendString(document)
	})
	app.Group("/docs").
		Use(scalar.New(scalar.Config{
			FileContentString: document,
			Path:              "",
			Title:             "SkyNotify API Documentation",
		}))
}

// registerServiceRoutes serves what core calls as a service: public /v1
// routes guarded by an application permission (Microsoft Graph's model). Each
// checks its own token locally: the calling
// client's service account (client_id = azp, never a person's token whatever
// its roles), for SkyNotify, with the route's role; then a budget per caller.
// They take no person's token and have no skynotify:access, so they are
// registered before /v1's chain: a route ends its chain, and /v1's never runs for them.
// Until 2026-12 they were /internal/v1/..., on the Docker network only; core
// still calls them over the Docker network (ADR-0016), the path alone changed.
func registerServiceRoutes(app *fiber.App, erasure handlers.AccountErasureHandler, withdrawal handlers.TrackingWithdrawalHandler) {
	app.Put("/v1/account-erasures/:request_id", erasure.Erase)
	app.Put("/v1/tracking-withdrawals/:sub", withdrawal.Withdraw)
}

// registerMetricsRoute serves /v1/metrics, Prometheus' text, to callers
// inside the container alone (InternalRouteGuard; ADR-0016), as core's and
// SkyMail's: the
// account access gate's decisions and comparisons, core's events (the
// consumer's skylab_events_* families, the cleanup's, SkyNotify's handler's),
// the sender engine (its queue, budget, sends and failures) and the inbox
// items written, the HTTP requests by route template (http_server_request_duration_seconds,
// http_server_active_requests) and the Go runtime's and the process's
// families (go_*, process_*). No token: it is registered before /v1's chain,
// and names nobody.
func registerMetricsRoute(app *fiber.App, prometheus ...interface{ Prometheus() string }) {
	app.Get("/v1/metrics", middlewares.InternalRouteGuard(), func(c fiber.Ctx) error {
		var body strings.Builder
		for _, more := range prometheus {
			if more != nil {
				body.WriteString(more.Prometheus())
			}
		}
		c.Set(fiber.HeaderCacheControl, "no-store")
		c.Set(fiber.HeaderContentType, "text/plain; version=0.0.4; charset=utf-8")
		return c.SendString(body.String())
	})
}

// exposedHeaders are the answers' own headers a page on another origin (the
// panel) reads: a list's total, a download's file name, when to try again.
const exposedHeaders = "X-Total-Count, " + fiber.HeaderContentDisposition + ", " + fiber.HeaderRetryAfter

// exposeHeaders names exposedHeaders on every answer of the routes people's
// tokens reach, refusals too: without it a browser hides them from the page.
// The edge answers the rest of CORS (which origins, the preflight) and sends
// no Access-Control-Expose-Headers. It is sent whatever the request's Origin,
// as the edge's own middleware would: only a page the edge let in can use it,
// and the answer does not vary by Origin for a cache.
func exposeHeaders(c fiber.Ctx) error {
	c.Set(fiber.HeaderAccessControlExposeHeaders, exposedHeaders)
	return c.Next()
}

func protectedAPI(app *fiber.App, auth middlewares.AuthMiddleware, gate accessgate.Reader) fiber.Router {
	api := app.Group("/v1")
	api.Use(auth.Authenticate)
	api.Use(middlewares.AccountAccessGate(gate))
	api.Use(auth.RequireAnyPermission("skynotify:access"))
	return api
}

func unavailable(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	c.Set(fiber.HeaderRetryAfter, "1")
	return apperrors.ErrServiceUnavailable
}

func newFiberConfig(vld fiber.StructValidator, trustedProxies []string) fiber.Config {
	// The reverse proxy in front of SkyNotify discards a caller-supplied
	// X-Forwarded-For and writes its own, so ProxyHeader is only safe to read
	// when the connection came from one of those proxies. Without TrustProxy
	// Fiber ignores the header entirely and ctx.IP() reports the proxy.
	return fiber.Config{
		StructValidator: vld,
		JSONDecoder:     sonic.Unmarshal,
		JSONEncoder:     sonic.Marshal,
		ErrorHandler:    errorHandler,
		// Fiber's 4 KiB read buffer also caps the request headers, and an
		// admin's bearer (many groups and roles) plus the browser's
		// .yildizskylab.com cookies ran over it: every call answered 431.
		// 16 KiB matches core-backend and Node's default.
		ReadBufferSize:     16 << 10,
		TrustProxy:         true,
		TrustProxyConfig:   fiber.TrustProxyConfig{Proxies: trustedProxies},
		ProxyHeader:        fiber.HeaderXForwardedFor,
		EnableIPValidation: true,
		// Fiber c.IP(), c.Params(), c.Query(), c.Get() ve c.Body() değerlerini
		// isteğin kendi baytlarından verir; aynı bağlantıdaki sonraki istek bu
		// baytların üzerine yazar. İşleyici bittikten sonra saklanan bir değer
		// (bir haritadaki anahtar gibi) böylece başka bir isteğin verisine
		// dönüşür. Immutable açıkken Fiber bu değerleri kopyalayarak verir.
		Immutable: true,
	}
}

// clientClass is what a log line says of a client instead of its address:
// loopback, private (the Docker networks, RFC 1918, fc00::/7), link_local,
// public, or unknown when the address does not parse. An IP address is
// personal data and is never logged.
func clientClass(raw string) string {
	ip := net.ParseIP(raw)
	switch {
	case ip == nil || ip.IsUnspecified():
		return "unknown"
	case ip.IsLoopback():
		return "loopback"
	case ip.IsPrivate():
		return "private"
	case ip.IsLinkLocalUnicast():
		return "link_local"
	default:
		return "public"
	}
}

func errorHandler(ctx fiber.Ctx, err error) error {
	var validationErrors validator.ValidationErrors
	if errors.As(err, &validationErrors) {
		return apperrors.WriteProblem(ctx, fiber.StatusBadRequest, apperrors.ErrValidation.WithParams(map[string]interface{}{
			"errors": validator.ParseValidationErrors(validationErrors),
		}))
	}

	var appError *apperrors.AppError
	if errors.As(err, &appError) {
		if appError.RetryAfter > 0 {
			ctx.Set(fiber.HeaderRetryAfter, strconv.Itoa(appError.RetryAfter))
		}
		return apperrors.WriteProblem(ctx, appError.Status, appError)
	}

	var malformed *fiber.BindError
	if errors.As(err, &malformed) {
		return apperrors.WriteProblem(ctx, fiber.StatusBadRequest, handlers.MalformedBody(malformed))
	}

	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
		// An IP address is personal data: the line says what kind of client
		// asked (clientClass), never its address or its User-Agent.
		log.Info().Ctx(ctx.Context()).
			Str("method", ctx.Method()).
			Str("path", ctx.Path()).
			Str("client", clientClass(ctx.IP())).
			Err(err).
			Msg("Resource not found in database (404)")
		return apperrors.WriteProblem(ctx, apperrors.ErrStatusNotFound.Status, apperrors.ErrStatusNotFound)
	}

	var pgError *pgconn.PgError
	if errors.As(err, &pgError) && pgError.Code == "23505" {
		conflict := handlers.UniqueConflict(pgError.ConstraintName)
		return apperrors.WriteProblem(ctx, conflict.Status, conflict)
	}

	var e *fiber.Error
	if errors.As(err, &e) {
		appError = apperrors.FromFiberError(e)
	} else {
		appError = apperrors.ErrStatusInternalServer
	}

	if appError.Status >= 500 {
		log.Error().Ctx(ctx.Context()).
			Str("path", ctx.Path()).
			Str("type", fmt.Sprintf("%T", err)).
			Err(err).
			Msg("server error")
	}

	return apperrors.WriteProblem(ctx, appError.Status, appError)
}
