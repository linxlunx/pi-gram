// Package config loads and validates application configuration from
// environment variables.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config holds all application settings.
type Config struct {
	// Telegram settings.
	TelegramBotToken       string
	TelegramWebhookSecret  string
	TelegramWebhookURL     string
	TelegramAllowedUserIDs []int64

	// Pi process settings.
	PIBinary           string
	PIProvider         string
	PIModel            string
	PIWorkingDirectory string
	PISessionDirectory string

	// HTTP server settings.
	HTTPListenAddress string
	LogLevel          string

	// Internal behavior.
	PromptTimeout  time.Duration
	BashTimeout    time.Duration
	CommandTimeout time.Duration
	StateFile      string

	// MaxSessionFiles caps the number of Pi session files kept on
	// disk; the oldest non-active files (by mtime) are pruned to
	// honour it. 0 or negative disables pruning.
	MaxSessionFiles int

	// Upload staging settings.
	// PIUploadDirectory is the root for staged Telegram files. Empty
	// falls back to <PIWorkingDirectory>/telegram-uploads so Pi can
	// reach staged files via its own file tools without further config.
	PIUploadDirectory         string
	PIUploadMaxBytes          int64
	PIUploadInlineImageMaxBytes int64
	PIUploadTTL               time.Duration
	PIUploadMaxTotalBytes     int64
}

// Load reads configuration from the environment and validates it.
func Load() (*Config, error) {
	cfg := &Config{
		TelegramBotToken:       os.Getenv("TELEGRAM_BOT_TOKEN"),
		TelegramWebhookSecret:  os.Getenv("TELEGRAM_WEBHOOK_SECRET"),
		TelegramWebhookURL:     os.Getenv("TELEGRAM_WEBHOOK_URL"),
		TelegramAllowedUserIDs: parseUserIDs(os.Getenv("TELEGRAM_ALLOWED_USER_IDS")),

		PIBinary:           getenv("PI_BINARY", "pi"),
		PIProvider:         os.Getenv("PI_PROVIDER"),
		PIModel:            os.Getenv("PI_MODEL"),
		PIWorkingDirectory: os.Getenv("PI_WORKING_DIRECTORY"),
		PISessionDirectory: getenv("PI_SESSION_DIRECTORY", "/var/lib/pi/sessions"),

		HTTPListenAddress: getenv("HTTP_LISTEN_ADDRESS", "127.0.0.1:8080"),
		LogLevel:          getenv("LOG_LEVEL", "info"),

		PromptTimeout:  durationEnv("PI_PROMPT_TIMEOUT_SECONDS", 15*time.Minute),
		BashTimeout:    durationEnv("PI_BASH_TIMEOUT_SECONDS", 5*time.Minute),
		CommandTimeout: durationEnv("PI_COMMAND_TIMEOUT_SECONDS", 60*time.Second),

		MaxSessionFiles: intEnv("PI_SESSION_MAX_FILES", 0),

		PIUploadDirectory:           os.Getenv("PI_UPLOAD_DIRECTORY"),
		PIUploadMaxBytes:            int64Env("PI_UPLOAD_MAX_BYTES", 20<<20),
		PIUploadInlineImageMaxBytes: int64Env("PI_UPLOAD_INLINE_IMAGE_MAX_BYTES", 5<<20),
		PIUploadTTL:                 hoursEnv("PI_UPLOAD_TTL_HOURS", 24*time.Hour),
		PIUploadMaxTotalBytes:       int64Env("PI_UPLOAD_MAX_TOTAL_MB", 1024) << 20,

		StateFile: os.Getenv("STATE_FILE"),
	}
	if cfg.StateFile == "" {
		cfg.StateFile = cfg.PISessionDirectory + "/pi-telegram-state.json"
	}
	if cfg.PIUploadDirectory == "" {
		cfg.PIUploadDirectory = filepath.Join(cfg.PIWorkingDirectory, "telegram-uploads")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Validate checks that required configuration values are present.
// Provider and model are deliberately not validated: they are passed
// through to Pi, which is authoritative for its own defaults.
//
// The one exception is provider-specific credentials: when the
// operator explicitly selects a provider the gateway knows about, the
// matching API key is required to be set in the environment. The
// gateway does not read these values — it only fails fast if they are
// missing, so a misconfiguration is reported before the webhook goes
// live instead of discovered via Pi's startup crash loop later.
func (c *Config) Validate() error {
	var missing []string
	if c.TelegramBotToken == "" {
		missing = append(missing, "TELEGRAM_BOT_TOKEN")
	}
	if c.TelegramWebhookSecret == "" {
		missing = append(missing, "TELEGRAM_WEBHOOK_SECRET")
	}
	if c.TelegramWebhookURL == "" {
		missing = append(missing, "TELEGRAM_WEBHOOK_URL")
	}
	if len(c.TelegramAllowedUserIDs) == 0 {
		missing = append(missing, "TELEGRAM_ALLOWED_USER_IDS")
	}
	for _, key := range providerRequiredEnv[providerKey(c.PIProvider)] {
		if os.Getenv(key) == "" {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required configuration: %s", strings.Join(missing, ", "))
	}
	return nil
}

// providerRequiredEnv lists env vars each declared Pi provider
// requires. Keys are normalised via providerKey (case-insensitive,
// trimmed). Add a new provider by appending one line — the gateway
// does not read these values, it only enforces that they are present.
var providerRequiredEnv = map[string][]string{
	"opencode": {"OPENCODE_API_KEY"},
}

// providerKey normalises a PI_PROVIDER value for lookup in
// providerRequiredEnv.
func providerKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// WebhookPath returns the URL path the webhook should be served on,
// derived from the configured public webhook URL.
func (c *Config) WebhookPath() string {
	u := c.TelegramWebhookURL
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	if i := strings.Index(u, "/"); i >= 0 {
		return strings.TrimSuffix(u[i:], "/")
	}
	return ""
}

// PIArgs builds the command line arguments used to start Pi in RPC
// mode. Provider and model flags are only included when configured;
// otherwise Pi uses its own defaults.
func (c *Config) PIArgs() []string {
	args := []string{"--mode", "rpc"}
	if c.PIProvider != "" {
		args = append(args, "--provider", c.PIProvider)
	}
	if c.PIModel != "" {
		args = append(args, "--model", c.PIModel)
	}
	args = append(args, "--session-dir", c.PISessionDirectory)
	return args
}

// LoadEnvFile reads KEY=VALUE pairs from a file into the process
// environment. Lines starting with '#' and blank lines are ignored.
// Values may be single- or double-quoted. Existing environment
// variables take precedence, so real env wins over the file.
func LoadEnvFile(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read env file: %w", err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])
		if ln := len(val); ln >= 2 &&
			((val[0] == '"' && val[ln-1] == '"') || (val[0] == '\'' && val[ln-1] == '\'')) {
			val = val[1 : ln-1]
		}
		if _, ok := os.LookupEnv(key); !ok {
			if err := os.Setenv(key, val); err != nil {
				return fmt.Errorf("set %s: %w", key, err)
			}
		}
	}
	return nil
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func parseUserIDs(s string) []int64 {
	var ids []int64
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			continue
		}
		ids = append(ids, id)
	}
	return ids
}

func durationEnv(key string, def time.Duration) time.Duration {
	s := os.Getenv(key)
	if s == "" {
		return def
	}
	secs, err := strconv.Atoi(s)
	if err != nil || secs <= 0 {
		return def
	}
	return time.Duration(secs) * time.Second
}

// hoursEnv reads a positive integer count of hours from the
// environment. Missing, malformed, or non-positive values fall back
// to def.
func hoursEnv(key string, def time.Duration) time.Duration {
	s := os.Getenv(key)
	if s == "" {
		return def
	}
	h, err := strconv.Atoi(s)
	if err != nil || h <= 0 {
		return def
	}
	return time.Duration(h) * time.Hour
}

// intEnv reads a non-negative integer from the environment. Missing,
// malformed, or negative values fall back to def.
func intEnv(key string, def int) int {
	s := os.Getenv(key)
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return def
	}
	return n
}

// int64Env is the int64 sibling of intEnv. Used for byte caps.
func int64Env(key string, def int64) int64 {
	s := os.Getenv(key)
	if s == "" {
		return def
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return def
	}
	return n
}
