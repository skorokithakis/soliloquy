package config

import (
	"errors"
	"flag"
	"io"
	"os"
	"strings"
	"testing"
)

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(nil, func(string) string { return "" })
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.ListenAddr != DefaultListenAddr {
		t.Errorf("ListenAddr = %q, want %q", cfg.ListenAddr, DefaultListenAddr)
	}
	if cfg.DBPath != DefaultDBPath {
		t.Errorf("DBPath = %q, want %q", cfg.DBPath, DefaultDBPath)
	}
	if cfg.BaseURL != DefaultBaseURL {
		t.Errorf("BaseURL = %q, want %q", cfg.BaseURL, DefaultBaseURL)
	}
}

func TestLoadEnvironmentFallback(t *testing.T) {
	env := map[string]string{
		EnvListenAddr: "127.0.0.1:9000",
		EnvDBPath:     "/tmp/forum.db",
		EnvBaseURL:    "https://forum.example.com/",
	}

	cfg, err := Load(nil, lookup(env))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.ListenAddr != "127.0.0.1:9000" {
		t.Errorf("ListenAddr = %q", cfg.ListenAddr)
	}
	if cfg.DBPath != "/tmp/forum.db" {
		t.Errorf("DBPath = %q", cfg.DBPath)
	}
	if cfg.BaseURL != "https://forum.example.com" {
		t.Errorf("BaseURL = %q, want trailing slash removed", cfg.BaseURL)
	}
}

func TestFlagsOverrideEnvironment(t *testing.T) {
	env := map[string]string{
		EnvListenAddr: ":9000",
		EnvDBPath:     "/tmp/env.db",
		EnvBaseURL:    "https://env.example.com",
	}

	cfg, err := Load([]string{
		"-listen", ":7000",
		"-db", "/tmp/flag.db",
		"-base-url", "https://flag.example.com",
	}, lookup(env))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.ListenAddr != ":7000" {
		t.Errorf("ListenAddr = %q", cfg.ListenAddr)
	}
	if cfg.DBPath != "/tmp/flag.db" {
		t.Errorf("DBPath = %q", cfg.DBPath)
	}
	if cfg.BaseURL != "https://flag.example.com" {
		t.Errorf("BaseURL = %q", cfg.BaseURL)
	}
}

func TestLoadRejectsInvalidBaseURL(t *testing.T) {
	tests := []string{
		"",
		"forum.example.com",
		"ftp://forum.example.com",
		"https://",
	}

	for _, baseURL := range tests {
		t.Run(baseURL, func(t *testing.T) {
			if _, err := Load([]string{"-base-url", baseURL}, func(string) string { return "" }); err == nil {
				t.Fatalf("Load accepted invalid base URL %q", baseURL)
			}
		})
	}
}

func TestClientIPHeader(t *testing.T) {
	cfg, err := Load(nil, func(string) string { return "" })
	if err != nil || cfg.ClientIPHeader != "" {
		t.Fatalf("default: ClientIPHeader = %q, err = %v; want empty", cfg.ClientIPHeader, err)
	}

	cfg, err = Load(nil, lookup(map[string]string{EnvClientIPHeader: "  X-Real-IP  "}))
	if err != nil || cfg.ClientIPHeader != "X-Real-IP" {
		t.Fatalf("env: ClientIPHeader = %q, err = %v; want trimmed header", cfg.ClientIPHeader, err)
	}

	cfg, err = Load([]string{"-client-ip-header", " CF-Connecting-IP "}, func(string) string { return "" })
	if err != nil || cfg.ClientIPHeader != "CF-Connecting-IP" {
		t.Fatalf("flag: ClientIPHeader = %q, err = %v; want trimmed header", cfg.ClientIPHeader, err)
	}
}

func lookup(env map[string]string) func(string) string {
	return func(key string) string { return env[key] }
}

func TestGoogleCredentials(t *testing.T) {
	cfg, err := Load(nil, func(string) string { return "" })
	if err != nil || cfg.GoogleClientID != "" || cfg.GoogleClientSecret != "" {
		t.Fatalf("default: credentials = %q/%q, err = %v; want empty", cfg.GoogleClientID, cfg.GoogleClientSecret, err)
	}

	cfg, err = Load(nil, lookup(map[string]string{
		EnvGoogleClientID:     "  client-id  ",
		EnvGoogleClientSecret: "  client-secret  ",
	}))
	if err != nil || cfg.GoogleClientID != "client-id" || cfg.GoogleClientSecret != "client-secret" {
		t.Fatalf("env: credentials = %q/%q, err = %v; want trimmed values", cfg.GoogleClientID, cfg.GoogleClientSecret, err)
	}

	cfg, err = Load([]string{
		"-google-client-id", "flag-id",
		"-google-client-secret", "flag-secret",
	}, func(string) string { return "" })
	if err != nil || cfg.GoogleClientID != "flag-id" || cfg.GoogleClientSecret != "flag-secret" {
		t.Fatalf("flags: credentials = %q/%q, err = %v", cfg.GoogleClientID, cfg.GoogleClientSecret, err)
	}

	// An explicit flag wins over the environment; the environment secret is
	// applied only when the flag is absent.
	cfg, err = Load([]string{"-google-client-secret", "flag-secret"}, lookup(map[string]string{
		EnvGoogleClientID:     "env-id",
		EnvGoogleClientSecret: "env-secret",
	}))
	if err != nil || cfg.GoogleClientSecret != "flag-secret" || cfg.GoogleClientID != "env-id" {
		t.Fatalf("flag over env: credentials = %q/%q, err = %v", cfg.GoogleClientID, cfg.GoogleClientSecret, err)
	}

	// One half of the pair is a configuration mistake that would only appear
	// when someone tries to sign in, so it must fail at startup.
	for name, env := range map[string]map[string]string{
		"only ID":     {EnvGoogleClientID: "client-id"},
		"only secret": {EnvGoogleClientSecret: "client-secret"},
	} {
		if _, err := Load(nil, lookup(env)); err == nil {
			t.Errorf("%s: Load accepted half a Google client", name)
		}
	}
}

// TestGoogleClientSecretHiddenFromHelp checks that the secret never appears in
// the flag usage, which an operator may paste into a bug report.
func TestGoogleClientSecretHiddenFromHelp(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatalf("create pipe: %v", err)
	}

	original := os.Stderr
	os.Stderr = write
	_, loadErr := Load([]string{"-help"}, lookup(map[string]string{
		EnvGoogleClientSecret: "env-secret",
	}))
	os.Stderr = original
	if err := write.Close(); err != nil {
		t.Fatalf("close pipe: %v", err)
	}

	usage, err := io.ReadAll(read)
	if err != nil {
		t.Fatalf("read usage: %v", err)
	}
	if !errors.Is(loadErr, flag.ErrHelp) {
		t.Fatalf("Load(-help) error = %v, want flag.ErrHelp", loadErr)
	}
	if strings.Contains(string(usage), "env-secret") {
		t.Errorf("-help output contains the client secret:\n%s", usage)
	}
}

func TestMetricsToken(t *testing.T) {
	cfg, err := Load(nil, func(string) string { return "" })
	if err != nil || cfg.MetricsToken != "" {
		t.Fatalf("default: MetricsToken = %q, err = %v; want empty", cfg.MetricsToken, err)
	}

	cfg, err = Load(nil, lookup(map[string]string{EnvMetricsToken: "  s3cret  "}))
	if err != nil || cfg.MetricsToken != "s3cret" {
		t.Fatalf("env: MetricsToken = %q, err = %v; want trimmed token", cfg.MetricsToken, err)
	}
}

func TestAllowAnyOrigin(t *testing.T) {
	cfg, err := Load(nil, func(string) string { return "" })
	if err != nil || cfg.AllowAnyOrigin {
		t.Fatalf("default: AllowAnyOrigin = %v, err = %v; want false", cfg.AllowAnyOrigin, err)
	}

	cfg, err = Load(nil, lookup(map[string]string{EnvAllowAnyOrigin: "true"}))
	if err != nil || !cfg.AllowAnyOrigin {
		t.Fatalf("env: AllowAnyOrigin = %v, err = %v; want true", cfg.AllowAnyOrigin, err)
	}

	cfg, err = Load([]string{"-allow-any-origin"}, func(string) string { return "" })
	if err != nil || !cfg.AllowAnyOrigin {
		t.Fatalf("flag: AllowAnyOrigin = %v, err = %v; want true", cfg.AllowAnyOrigin, err)
	}

	if _, err := Load(nil, lookup(map[string]string{EnvAllowAnyOrigin: "maybe"})); err == nil {
		t.Fatal("invalid env value: want error")
	}
}
