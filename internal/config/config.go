package config

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
)

type Channel struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	Workspace string `json:"workspace"`
}

type FileConfig struct {
	Channels                []Channel `json:"channels"`
	PositiveKeywords        []string  `json:"positive_keywords"`
	NegativeKeywords        []string  `json:"negative_keywords"`
	LocationExcludeKeywords []string  `json:"location_exclude_keywords"`
	MatchThreshold          int       `json:"match_threshold"`
}

type Env struct {
	TelegramBotToken     string
	TelegramChatID       string
	PlaywrightProfileDir string
	ScanIntervalSeconds  int
	DebugPort            int
	DryRun               bool
	AnthropicAPIKey      string
}

type Config struct {
	FileConfig
	Env
}

// LoadEnvFile reads simple KEY=VALUE lines from path into the process
// environment, skipping blanks/comments. Existing environment variables are
// not overwritten, so real env vars always win over the .env file.
func LoadEnvFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		val = strings.Trim(val, `"'`)
		if _, exists := os.LookupEnv(key); !exists {
			os.Setenv(key, val)
		}
	}
	return scanner.Err()
}

func loadEnv() Env {
	e := Env{
		TelegramBotToken:     os.Getenv("TELEGRAM_BOT_TOKEN"),
		TelegramChatID:       os.Getenv("TELEGRAM_CHAT_ID"),
		PlaywrightProfileDir: getOr("PLAYWRIGHT_PROFILE_DIR", "./profile"),
		ScanIntervalSeconds:  getIntOr("SCAN_INTERVAL_SECONDS", 120),
		DebugPort:            getIntOr("PLAYWRIGHT_DEBUG_PORT", 9222),
		DryRun:               getBoolOr("DRY_RUN", false),
		AnthropicAPIKey:      os.Getenv("ANTHROPIC_API_KEY"),
	}
	return e
}

func getOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func getIntOr(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func getBoolOr(key string, def bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

// Load reads .env (if present) then config.json (or the path in
// SLACKJOBS_CONFIG) and validates the result.
func Load() (*Config, error) {
	_ = LoadEnvFile(".env")

	configPath := getOr("SLACKJOBS_CONFIG", "config.json")
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("reading config file %q: %w (copy config.example.json to config.json and edit it)", configPath, err)
	}

	var fc FileConfig
	if err := json.Unmarshal(data, &fc); err != nil {
		return nil, fmt.Errorf("parsing config file %q: %w", configPath, err)
	}

	if fc.MatchThreshold <= 0 {
		fc.MatchThreshold = 1
	}

	cfg := &Config{FileConfig: fc, Env: loadEnv()}

	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) validate() error {
	if len(c.Channels) == 0 {
		return fmt.Errorf("config: at least one channel is required in config.json")
	}
	for i, ch := range c.Channels {
		if ch.Name == "" {
			return fmt.Errorf("config: channels[%d] is missing a name", i)
		}
		if ch.URL == "" {
			return fmt.Errorf("config: channels[%d] (%s) is missing a url", i, ch.Name)
		}
	}
	if c.PlaywrightProfileDir == "" {
		return fmt.Errorf("config: PLAYWRIGHT_PROFILE_DIR must not be empty")
	}
	return nil
}

// RequireTelegram validates that Telegram credentials are present. Called
// only by commands that actually need to send messages, so `scan
// --dry-run`-style usage without Telegram configured yet still works during
// initial setup... but DRY_RUN itself is checked by the caller, not here.
func (c *Config) RequireTelegram() error {
	if c.TelegramBotToken == "" || c.TelegramChatID == "" {
		return fmt.Errorf("TELEGRAM_BOT_TOKEN and TELEGRAM_CHAT_ID must be set (see .env.example)")
	}
	return nil
}
