package push

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// Config keeps the queue writer and the sender on the same mode. Only the
// provider retains the signing material. Nothing contacts Google at startup.
type Config struct {
	mode          Mode
	prepareClient func(context.Context) (*fcmClient, error)
}

func (c Config) Mode() Mode { return c.mode }

// Project IDs (not numeric project numbers) must fit one FCM path segment.
var projectIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)

type providerFactory func(projectID, raw string) (func(context.Context) (http.RoundTripper, error), error)

// ConfigFromEnv validates local settings before migrations and workers start.
// Off, even the FCM environment variables are left unread.
func ConfigFromEnv(value func(string) string) (Config, error) {
	return configFromEnv(value, NewFCMProvider)
}

func configFromEnv(value func(string) string, provider providerFactory) (Config, error) {
	mode, err := ModeFromEnv(value)
	if err != nil || !mode.Writes() {
		return Config{mode: mode}, err
	}
	project := value("SKYNOTIFY_FCM_PROJECT_ID")
	if !projectIDPattern.MatchString(project) {
		return Config{}, errors.New("SKYNOTIFY_FCM_PROJECT_ID must be a valid project ID")
	}
	raw := value("SKYNOTIFY_FCM_SERVICE_ACCOUNT_JSON")
	if strings.TrimSpace(raw) == "" {
		return Config{}, errors.New("SKYNOTIFY_FCM_SERVICE_ACCOUNT_JSON is required")
	}
	prepare, err := provider(project, raw)
	if err != nil || prepare == nil {
		return Config{}, errors.New("SKYNOTIFY_FCM_SERVICE_ACCOUNT_JSON is invalid")
	}
	return Config{mode: mode, prepareClient: func(ctx context.Context) (*fcmClient, error) {
		transport, err := prepare(ctx)
		if err != nil {
			return nil, errFCMClient
		}
		return newFCMClient(project, transport, 15*time.Second)
	}}, nil
}

// Run asks the directory and core directly. What they said while the
// notification was queued may have changed since.
func (c Config) Run(ctx context.Context, db *database.Store, recipients RecipientResolver, preferences PreferenceReader, results *ResultMetrics) {
	c.run(ctx, deliveryQueue{db: db}, recipients, preferences, results)
}

func (c Config) run(ctx context.Context, store deliveryStore, recipients RecipientResolver, preferences PreferenceReader, results *ResultMetrics) {
	w := worker{
		mode: c.mode, store: store, recipients: recipients, preferences: preferences,
		prepareClient: c.prepareClient, metrics: results,
	}
	w.Run(ctx)
}
