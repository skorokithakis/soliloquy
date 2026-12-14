// Package config loads the server configuration from flags and environment
// variables. Flags take precedence over environment variables, which take
// precedence over the defaults.
package config

import (
	"errors"
	"flag"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Defaults used when neither a flag nor an environment variable is set.
const (
	DefaultListenAddr = ":8080"
	DefaultDBPath     = "soliloquy.db"
	DefaultBaseURL    = "http://localhost:8080"
)

// Environment variables used as a fallback when a flag is not given.
const (
	EnvListenAddr = "SOLILOQUY_LISTEN_ADDR"
	EnvDBPath     = "SOLILOQUY_DB_PATH"
	EnvBaseURL    = "SOLILOQUY_BASE_URL"
	// EnvAllowAnyOrigin is for QA and debugging servers only.
	EnvAllowAnyOrigin = "SOLILOQUY_ALLOW_ANY_ORIGIN"
	// EnvMetricsToken is the bearer token that protects /metrics. It is read
	// from the environment only: a flag would show up in the process listing.
	// An empty value turns the endpoint off.
	EnvMetricsToken = "SOLILOQUY_METRICS_TOKEN"
	// EnvClientIPHeader is the header a reverse proxy sets with the real
	// client address, such as X-Real-IP. Empty means the app uses the address
	// of the connection itself, which is what it sees without a proxy.
	EnvClientIPHeader = "SOLILOQUY_CLIENT_IP_HEADER"
	// EnvGoogleClientID and EnvGoogleClientSecret are the OAuth client used
	// for Google login. The pair is read here rather than from the settings
	// table so the secret does not appear on the admin page or in database
	// backups. Google login is on only when both are set.
	EnvGoogleClientID     = "SOLILOQUY_GOOGLE_CLIENT_ID"
	EnvGoogleClientSecret = "SOLILOQUY_GOOGLE_CLIENT_SECRET"
)

// Config is the runtime configuration of the server.
type Config struct {
	// ListenAddr is the address passed to http.Server, for example ":8080".
	ListenAddr string
	// DBPath is the path to the SQLite database file.
	DBPath string
	// BaseURL is the public base URL of the site. It is used to build
	// absolute links such as invites and password resets.
	BaseURL string
	// AllowAnyOrigin turns off the Origin check on POST requests, which is
	// the CSRF defence. It exists so QA and debugging servers work at any
	// address. Never set it on a real deployment.
	AllowAnyOrigin bool
	// MetricsToken is the bearer token clients must send to GET /metrics. It
	// is empty when the endpoint is off.
	MetricsToken string
	// ClientIPHeader is the HTTP header that carries the real client address
	// when the app runs behind a reverse proxy, for example X-Real-IP. It is
	// empty when the app is not behind a proxy and should use the connection
	// address. The value comes from the client if the app is reachable
	// directly, so only rate limits may use it.
	ClientIPHeader string
	// GoogleClientID and GoogleClientSecret are the OAuth client Google login
	// uses. Both are empty when the feature is off; setting only one is an
	// error, because a half-configured feature would fail at the callback.
	GoogleClientID     string
	GoogleClientSecret string
}

// Load reads configuration from environment variables and command-line
// arguments. getenv is normally os.Getenv; it is a parameter so tests can
// supply their own environment.
func Load(args []string, getenv func(string) string) (Config, error) {
	cfg := Config{
		ListenAddr:   envOrDefault(getenv, EnvListenAddr, DefaultListenAddr),
		DBPath:       envOrDefault(getenv, EnvDBPath, DefaultDBPath),
		BaseURL:      envOrDefault(getenv, EnvBaseURL, DefaultBaseURL),
		MetricsToken: strings.TrimSpace(getenv(EnvMetricsToken)),
		// Unlike a secret, the header name is harmless in the process
		// listing, so it also has a flag.
		ClientIPHeader:     strings.TrimSpace(getenv(EnvClientIPHeader)),
		GoogleClientID:     strings.TrimSpace(getenv(EnvGoogleClientID)),
		GoogleClientSecret: strings.TrimSpace(getenv(EnvGoogleClientSecret)),
	}

	if value := strings.TrimSpace(getenv(EnvAllowAnyOrigin)); value != "" {
		allow, err := strconv.ParseBool(value)
		if err != nil {
			return Config{}, fmt.Errorf("invalid %s %q: %w", EnvAllowAnyOrigin, value, err)
		}
		cfg.AllowAnyOrigin = allow
	}

	flags := flag.NewFlagSet("soliloquy", flag.ContinueOnError)
	flags.StringVar(&cfg.ListenAddr, "listen", cfg.ListenAddr, "listen address (env "+EnvListenAddr+")")
	flags.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database file path (env "+EnvDBPath+")")
	flags.StringVar(&cfg.BaseURL, "base-url", cfg.BaseURL, "public base URL used to build links (env "+EnvBaseURL+")")
	flags.StringVar(&cfg.ClientIPHeader, "client-ip-header", cfg.ClientIPHeader, "header a reverse proxy sets with the real client address (env "+EnvClientIPHeader+")")
	flags.StringVar(&cfg.GoogleClientID, "google-client-id", cfg.GoogleClientID, "Google OAuth client ID; together with the secret it turns Google login on (env "+EnvGoogleClientID+")")
	// The flag's default is empty so that -help never prints the secret; the
	// environment value is applied after parsing unless the flag was given.
	envGoogleClientSecret := cfg.GoogleClientSecret
	flags.StringVar(&cfg.GoogleClientSecret, "google-client-secret", "", "Google OAuth client secret (env "+EnvGoogleClientSecret+")")

	flags.BoolVar(&cfg.AllowAnyOrigin, "allow-any-origin", cfg.AllowAnyOrigin, "accept POST requests from any Origin; disables CSRF protection, for QA only (env "+EnvAllowAnyOrigin+")")

	if err := flags.Parse(args); err != nil {
		return Config{}, err
	}

	secretGiven := false
	flags.Visit(func(given *flag.Flag) {
		if given.Name == "google-client-secret" {
			secretGiven = true
		}
	})
	if !secretGiven {
		cfg.GoogleClientSecret = envGoogleClientSecret
	}

	if err := cfg.validate(); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

func (c *Config) validate() error {
	c.ListenAddr = strings.TrimSpace(c.ListenAddr)
	if c.ListenAddr == "" {
		return errors.New("listen address must not be empty")
	}

	c.DBPath = strings.TrimSpace(c.DBPath)
	if c.DBPath == "" {
		return errors.New("database path must not be empty")
	}

	c.BaseURL = strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	base, err := url.Parse(c.BaseURL)
	if err != nil {
		return fmt.Errorf("invalid base URL %q: %w", c.BaseURL, err)
	}
	if base.Scheme != "http" && base.Scheme != "https" {
		return fmt.Errorf("invalid base URL %q: scheme must be http or https", c.BaseURL)
	}
	if base.Host == "" {
		return fmt.Errorf("invalid base URL %q: host must not be empty", c.BaseURL)
	}

	c.ClientIPHeader = strings.TrimSpace(c.ClientIPHeader)

	c.GoogleClientID = strings.TrimSpace(c.GoogleClientID)
	c.GoogleClientSecret = strings.TrimSpace(c.GoogleClientSecret)
	// A missing secret would make every callback exchange fail, while a
	// missing ID would break the authorization URL. Refusing to start beats
	// showing a Google button that cannot work.
	if (c.GoogleClientID == "") != (c.GoogleClientSecret == "") {
		return errors.New("Google login needs both a client ID and a client secret")
	}

	return nil
}

func envOrDefault(getenv func(string) string, key, fallback string) string {
	if value := strings.TrimSpace(getenv(key)); value != "" {
		return value
	}
	return fallback
}
