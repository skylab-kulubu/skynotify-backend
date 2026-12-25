package main

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
)

// NewsCMSURLEnv is inscribed's address for a News send's read, without the
// /cms path (http://inscribed:8080 on the Docker network, or the public
// https://api.yildizskylab.com/api/cms's base https://api.yildizskylab.com/api).
const NewsCMSURLEnv = "SKYNOTIFY_NEWS_CMS_URL"

// NewsImageHostsEnv names the hosts a News record's cover may come from,
// comma-separated; each also allows its subdomains. Unset: yildizskylab.com.
const NewsImageHostsEnv = "SKYNOTIFY_NEWS_IMAGE_HOSTS"

// newsRecordWaits: a record core has just published may still be answered in
// its older version for a moment; past these core retries (503).
var newsRecordWaits = []time.Duration{time.Second, 2 * time.Second}

// newsSendConfig is what a News send needs (README, "Haberden gönderim").
type newsSendConfig struct {
	Options handlers.NewsSendOptions
	CMSURL  string
}

// newsSendConfigFromEnv reads SKYNOTIFY_NEWS_SEND, SKYNOTIFY_NEWS_READ_MORE,
// SKYNOTIFY_NEWS_CMS_URL and SKYNOTIFY_NEWS_IMAGE_HOSTS. On needs the CMS's
// address, coreURL (CORE_URL), SKYNOTIFY_LIST_UNSUBSCRIBE and
// SKYNOTIFY_MAIL_PURPOSE on (lanes): a News mail never goes without its
// one-click unsubscribe header, nor a send without its purpose, category and
// the sender's statement. Without any of them startup stops, as it does for
// a value other than the ones named.
func newsSendConfigFromEnv(getenv func(string) string, coreURL string, lanes mailer.SendLanes) (newsSendConfig, error) {
	var cfg newsSendConfig
	cfg.Options.RecordWaits = newsRecordWaits
	switch raw := strings.ToLower(strings.TrimSpace(getenv(handlers.NewsSendEnv))); raw {
	case "", "off":
	case "on":
		cfg.Options.Enabled = true
	default:
		return cfg, fmt.Errorf("%s must be off or on, not %q", handlers.NewsSendEnv, raw)
	}
	switch raw := strings.ToLower(strings.TrimSpace(getenv(handlers.NewsReadMoreEnv))); raw {
	case "", news.ReadMoreHome:
		cfg.Options.ReadMore = news.ReadMoreHome
	case news.ReadMorePages:
		cfg.Options.ReadMore = news.ReadMorePages
	default:
		return cfg, fmt.Errorf("%s must be home or pages, not %q", handlers.NewsReadMoreEnv, raw)
	}
	cfg.CMSURL = strings.TrimRight(strings.TrimSpace(getenv(NewsCMSURLEnv)), "/")
	if cfg.CMSURL != "" {
		parsed, err := url.Parse(cfg.CMSURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" {
			return cfg, fmt.Errorf("%s must be an http or https address without a query", NewsCMSURLEnv)
		}
	}
	cfg.Options.ImageHosts = news.DefaultImageHosts
	if raw := strings.TrimSpace(getenv(NewsImageHostsEnv)); raw != "" {
		cfg.Options.ImageHosts = nil
		for _, host := range strings.Split(raw, ",") {
			host = strings.ToLower(strings.TrimSpace(host))
			if host == "" || strings.ContainsAny(host, "/:@ ") || !strings.Contains(host, ".") {
				return cfg, fmt.Errorf("%s must be host names separated by commas, such as yildizskylab.com", NewsImageHostsEnv)
			}
			cfg.Options.ImageHosts = append(cfg.Options.ImageHosts, host)
		}
	}
	if !cfg.Options.Enabled {
		return cfg, nil
	}
	if cfg.CMSURL == "" {
		return cfg, fmt.Errorf("%s=on needs %s, inscribed's address", handlers.NewsSendEnv, NewsCMSURLEnv)
	}
	if strings.TrimSpace(coreURL) == "" {
		return cfg, errors.New(handlers.NewsSendEnv + "=on needs CORE_URL, core's address on the Docker network (e.g. http://core-backend:8080)")
	}
	if !lanes.ListUnsubscribe {
		return cfg, errors.New(handlers.NewsSendEnv + "=on needs SKYNOTIFY_LIST_UNSUBSCRIBE=on: a News mail goes with its one-click unsubscribe header (List-Unsubscribe, RFC 8058)")
	}
	if !lanes.Purpose {
		return cfg, errors.New(handlers.NewsSendEnv + "=on needs SKYNOTIFY_MAIL_PURPOSE=on: a News send is written with its purpose, category and commercial statement")
	}
	return cfg, nil
}

func logNewsSend(cfg newsSendConfig) {
	log.Info().Bool("on", cfg.Options.Enabled).Str("read_more", cfg.Options.ReadMore).Str("cms_url", cfg.CMSURL).
		Strs("image_hosts", cfg.Options.ImageHosts).
		Msg("News sends (SKYNOTIFY_NEWS_SEND, SKYNOTIFY_NEWS_READ_MORE, SKYNOTIFY_NEWS_CMS_URL, SKYNOTIFY_NEWS_IMAGE_HOSTS)")
}

// registerNewsSendRoutes serves POST /v1/news_sends: a direct sender (handlers.DirectSender: a person with
// skynotify:mails:write and skynotify:mails:send, ADMIN and YK) mails a
// published News record directly; the handler checks mails:send and that the
// caller is a person. Sending it to who was missing (resend-missing) takes
// the same. Its preview, test mail and live count
// are for who prepares a send (skynotify:mails:write).
func registerNewsSendRoutes(api fiber.Router, auth middlewares.AuthMiddleware, sends handlers.NewsSendHandler) {
	prepares := auth.RequireAnyPermission(handlers.PrepareNews...)
	group := api.Group("/news_sends")
	group.Get("/availability", sends.Availability)
	group.Post("/preview", prepares, sends.Preview)
	group.Post("/test", prepares, sends.Test)
	group.Post("/count", prepares, sends.Count)
	group.Post("/", auth.RequireAnyPermission(handlers.PrepareNews...), sends.Send)
	group.Post("/scheduled", prepares, sends.Schedule)
	group.Post("/:id/resend-missing", prepares, sends.ResendMissing)
}

// registerApprovedNewsRoutes serves the mail of the News records approved in
// core: POST /v1/news_sends/approved, an application permission of core's
// service account alone, and GET /v1/news_sends/{id}, a News send's numbers
// for who reads the sends and for core, its own. After
// registerNewsSendRoutes: /availability is not an id.
func registerApprovedNewsRoutes(api fiber.Router, auth middlewares.AuthMiddleware, sends handlers.NewsSendHandler, mail handlers.MailHandler) {
	group := api.Group("/news_sends")
	group.Post("/approved", auth.RequireAnyPermission(handlers.ApprovedNewsSendRole),
		middlewares.RequireServiceAccountOf(handlers.CoreClientID), sends.SendApproved)
	group.Get("/:id", auth.RequireAnyPermission(append([]string{handlers.ApprovedNewsSendRole}, handlers.ReadSends...)...), mail.GetNewsSend)
}
