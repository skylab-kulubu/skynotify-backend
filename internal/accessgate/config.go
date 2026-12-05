package accessgate

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

type Mode string

const (
	// ModeOff reads nothing: /v1 lets every verified token through.
	ModeOff Mode = "off"
	// ModeLog reads and counts, refuses nobody (a source's dry run).
	ModeLog Mode = "log"
	// ModeEnforce refuses a blocked caller (401) and answers 503 when the
	// source cannot be read.
	ModeEnforce Mode = "enforce"
)

// Source is what the gate on /v1 reads (ACCOUNT_ACCESS_GATE_SOURCE): the
// shared Redis core writes, SkyNotify's own record (account_blocks, fed by
// core's events and the Erasure command; docs/account-access-gate.md), or
// both side by side while SkyNotify moves from the first to the second.
type Source string

const (
	// SourceRedis reads core's markers in the shared Redis (the default:
	// SkyNotify's gate before its own record).
	SourceRedis Source = "redis"
	// SourceCompare decides on Redis as SourceRedis does and reads the own
	// record next to it: every check counts whether the two agree
	// (skynotify_account_access_gate_compare_total). The step before
	// SourcePostgres.
	SourceCompare Source = "compare"
	// SourcePostgres reads the own record alone; Redis is not configured.
	SourcePostgres Source = "postgres"
)

// The variables of the gate.
const (
	EnvMode   = "ACCOUNT_ACCESS_GATE_MODE"
	EnvSource = "ACCOUNT_ACCESS_GATE_SOURCE"
)

type Config struct {
	Mode   Mode
	Source Source
	// Issuer is the realm's issuer (KEYCLOAK_REALM_URL without a trailing
	// slash, as /v1 checks the tokens' iss): core hashes it with the subject
	// in a marker's key, so the gate reads the markers of its own realm.
	Issuer           string
	Address          string
	Username         string
	Password         string
	DB               int
	TLSServerName    string
	TLSCertFile      string
	TLSKeyFile       string
	CACertFile       string
	OperationTimeout time.Duration
}

// NeedsRedis says whether the gate reads core's Redis: in log or enforce
// mode, from the redis or compare source. Its settings are then required.
func (c Config) NeedsRedis() bool {
	return c.Mode != ModeOff && c.Source != SourcePostgres
}

// ConfigFromEnv reads ACCOUNT_ACCESS_GATE_MODE (off, the default; log;
// enforce) and ACCOUNT_ACCESS_GATE_SOURCE (redis, the default; compare;
// postgres), and the Redis settings when the gate reads Redis. The markers
// are keyed by keycloakRealmURL's issuer (Config.Issuer).
func ConfigFromEnv(getenv func(string) string, keycloakRealmURL string) (Config, error) {
	mode := Mode(strings.TrimSpace(getenv(EnvMode)))
	if mode == "" {
		mode = ModeOff
	}
	if mode != ModeOff && mode != ModeLog && mode != ModeEnforce {
		return Config{}, errors.New("ACCOUNT_ACCESS_GATE_MODE must be off, log or enforce")
	}
	source := Source(strings.TrimSpace(getenv(EnvSource)))
	if source == "" {
		source = SourceRedis
	}
	if source != SourceRedis && source != SourceCompare && source != SourcePostgres {
		return Config{}, errors.New("ACCOUNT_ACCESS_GATE_SOURCE must be redis, compare or postgres")
	}
	config := Config{Mode: mode, Source: source}
	if !config.NeedsRedis() {
		return config, nil
	}
	// core's markers are keyed by the exact issuer and the subject: the
	// issuer /v1 checks the tokens against.
	config.Issuer = strings.TrimRight(strings.TrimSpace(keycloakRealmURL), "/")
	if config.Issuer == "" {
		return Config{}, errors.New("account access gate requires the realm's issuer (KEYCLOAK_REALM_URL)")
	}

	required := []struct {
		key  string
		dest *string
	}{
		{"ACCOUNT_ACCESS_REDIS_ADDR", &config.Address},
		{"ACCOUNT_ACCESS_REDIS_USERNAME", &config.Username},
		{"ACCOUNT_ACCESS_REDIS_PASSWORD", &config.Password},
		{"ACCOUNT_ACCESS_REDIS_TLS_SERVER_NAME", &config.TLSServerName},
		{"ACCOUNT_ACCESS_REDIS_TLS_CERT_FILE", &config.TLSCertFile},
		{"ACCOUNT_ACCESS_REDIS_TLS_KEY_FILE", &config.TLSKeyFile},
		{"ACCOUNT_ACCESS_REDIS_CA_CERT_FILE", &config.CACertFile},
	}
	for _, item := range required {
		*item.dest = strings.TrimSpace(getenv(item.key))
		if *item.dest == "" {
			return Config{}, fmt.Errorf("%s is required when the gate reads Redis", item.key)
		}
	}
	if strings.TrimSpace(getenv("ACCOUNT_ACCESS_REDIS_TLS")) != "true" {
		return Config{}, errors.New("ACCOUNT_ACCESS_REDIS_TLS must be true when the gate reads Redis")
	}

	var err error
	config.DB, err = requiredNonNegativeInt(getenv, "ACCOUNT_ACCESS_REDIS_DB")
	if err != nil {
		return Config{}, err
	}
	config.OperationTimeout, err = requiredPositiveDuration(getenv, "ACCOUNT_ACCESS_REDIS_OPERATION_TIMEOUT")
	if err != nil {
		return Config{}, err
	}
	if config.OperationTimeout < 50*time.Millisecond || config.OperationTimeout > 2*time.Second {
		return Config{}, errors.New("ACCOUNT_ACCESS_REDIS_OPERATION_TIMEOUT must be between 50ms and 2s")
	}
	return config, nil
}

func NewRedisClient(config Config) (*redis.Client, error) {
	if !config.NeedsRedis() {
		return nil, errors.New("account access Redis client: the gate does not read Redis")
	}

	clientCertificate, err := tls.LoadX509KeyPair(config.TLSCertFile, config.TLSKeyFile)
	if err != nil {
		return nil, fmt.Errorf("load account access Redis client certificate: %w", err)
	}
	pem, err := os.ReadFile(config.CACertFile)
	if err != nil {
		return nil, fmt.Errorf("read account access Redis CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New("account access Redis CA contains no certificates")
	}

	return redis.NewClient(&redis.Options{
		Addr:     config.Address,
		Username: config.Username,
		Password: config.Password,
		DB:       config.DB,
		TLSConfig: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			ServerName:   config.TLSServerName,
			Certificates: []tls.Certificate{clientCertificate},
			RootCAs:      roots,
		},
		DialTimeout:           config.OperationTimeout,
		ReadTimeout:           config.OperationTimeout,
		WriteTimeout:          config.OperationTimeout,
		MaxRetries:            -1,
		ContextTimeoutEnabled: true,
	}), nil
}

func requiredNonNegativeInt(getenv func(string) string, key string) (int, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return 0, fmt.Errorf("%s is required when the gate reads Redis", key)
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		return 0, fmt.Errorf("%s must be a non-negative integer", key)
	}
	return value, nil
}

func requiredPositiveDuration(getenv func(string) string, key string) (time.Duration, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return 0, fmt.Errorf("%s is required when the gate reads Redis", key)
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration", key)
	}
	return value, nil
}
