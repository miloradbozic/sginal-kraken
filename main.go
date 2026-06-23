package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"slackjobalert/internal/config"
	"slackjobalert/internal/matcher"
	"slackjobalert/internal/scanner"
	"slackjobalert/internal/store"
	"slackjobalert/internal/summarizer"
	"slackjobalert/internal/telegram"
)

func main() {
	logger, closeLog := setupLogger()
	defer closeLog()

	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "login":
		cmdLogin(logger)
	case "scan":
		cmdScan(logger)
	case "daemon":
		cmdDaemon(logger)
	case "digest":
		cmdDigest(logger)
	default:
		usage()
		os.Exit(1)
	}
}

func usage() {
	fmt.Println(`Usage: slackjobalert <command>

Commands:
  login    Open a visible browser window to authenticate with Slack (one-time; session persists)
  scan     Run a single scan pass over all configured channels and exit
  daemon   Run scan repeatedly every SCAN_INTERVAL_SECONDS
  digest   Send a summary of today's scanned/matched/excluded posts to Telegram`)
}

func setupLogger() (*slog.Logger, func()) {
	fallback := func() {}
	if err := os.MkdirAll("logs", 0o755); err != nil {
		return slog.New(slog.NewTextHandler(os.Stdout, nil)), fallback
	}
	f, err := os.OpenFile(filepath.Join("logs", "app.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return slog.New(slog.NewTextHandler(os.Stdout, nil)), fallback
	}
	handler := slog.NewTextHandler(io.MultiWriter(os.Stdout, f), &slog.HandlerOptions{Level: slog.LevelInfo})
	return slog.New(handler), func() { f.Close() }
}

func cmdLogin(logger *slog.Logger) {
	cfg, err := config.Load()
	if err != nil {
		logger.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	logger.Info("checking playwright driver install")
	if err := scanner.EnsureInstalled(); err != nil {
		logger.Error("playwright install failed", "error", err)
		os.Exit(1)
	}

	cdpURL := fmt.Sprintf("http://localhost:%d", cfg.DebugPort)
	target := cfg.Channels[0].URL

	if scanner.DebugPortAlive(cfg.DebugPort) {
		logger.Info("chrome is already running with the debug port open; reusing it", "port", cfg.DebugPort)
	} else {
		logger.Info("launching a plain (non-automated) chrome window for manual login", "profile_dir", cfg.PlaywrightProfileDir, "port", cfg.DebugPort)
		if err := scanner.LaunchManualChrome(cfg.PlaywrightProfileDir, target, cfg.DebugPort); err != nil {
			logger.Error("failed to launch chrome", "error", err)
			os.Exit(1)
		}
		time.Sleep(3 * time.Second)
	}

	fmt.Printf(`
A Chrome window should now be visible on this machine's screen, opened to:
  %s

Log into Slack in that window yourself (email/password, workspace SSO, and
any MFA on your phone). This program polls automatically and will detect
when you're logged in -- no key presses needed.

IMPORTANT: leave this Chrome window open after logging in. Closing it ends
the session -- "scan" and "daemon" reuse this same running window rather
than starting a new one.
`, target)

	_ = os.MkdirAll("artifacts", 0o755)

	const pollInterval = 4 * time.Second
	const maxWait = 10 * time.Minute
	deadline := time.Now().Add(maxWait)

	for attempt := 1; time.Now().Before(deadline); attempt++ {
		res, pageURL, err := checkLoginState(cdpURL)
		if err != nil {
			logger.Warn("could not check login state, will retry", "error", err)
		} else if !res.SignedOut && len(res.Messages) > 0 {
			logger.Info("login verified", "channel", cfg.Channels[0].Name, "messages_visible", len(res.Messages))
			fmt.Println("\nLogin verified. Leave this Chrome window open -- `scan` / `daemon` will reuse it.")
			return
		} else if attempt <= 3 || attempt%5 == 0 {
			logger.Info("still waiting for login", "signed_out", res.SignedOut, "messages_seen", len(res.Messages), "url", pageURL)
		}
		time.Sleep(pollInterval)
	}

	logger.Warn("timed out waiting for login after 10 minutes; rerun `login` once ready")
}

func checkLoginState(cdpURL string) (scanner.ExtractResult, string, error) {
	sess, err := scanner.ConnectExisting(cdpURL)
	if err != nil {
		return scanner.ExtractResult{}, "", err
	}
	defer sess.Close()

	page, err := sess.Page()
	if err != nil {
		return scanner.ExtractResult{}, "", fmt.Errorf("getting page: %w", err)
	}
	res, err := scanner.Extract(page)
	if err != nil {
		return scanner.ExtractResult{}, "", err
	}
	return res, page.URL(), nil
}

func cmdScan(logger *slog.Logger) {
	cfg, err := config.Load()
	if err != nil {
		logger.Error("failed to load config", "error", err)
		os.Exit(1)
	}
	runOnce(cfg, logger)
}

func cmdDaemon(logger *slog.Logger) {
	cfg, err := config.Load()
	if err != nil {
		logger.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	interval := time.Duration(cfg.ScanIntervalSeconds) * time.Second
	logger.Info("starting daemon", "interval", interval.String())

	for {
		func() {
			defer func() {
				if r := recover(); r != nil {
					logger.Error("recovered from panic during scan; daemon will continue", "panic", fmt.Sprintf("%v", r))
				}
			}()
			runOnce(cfg, logger)
		}()
		logger.Info("scan cycle complete, sleeping", "seconds", cfg.ScanIntervalSeconds)
		time.Sleep(interval)
	}
}

// cmdDigest reports how many posts were scanned today and why each
// non-matched one was excluded, so the user can review what's being
// filtered out for being location-locked (e.g. "US citizens only") and
// reconsider those manually rather than just losing them silently.
func cmdDigest(logger *slog.Logger) {
	cfg, err := config.Load()
	if err != nil {
		logger.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	db, err := store.Open(filepath.Join("data", "slackjobs.db"))
	if err != nil {
		logger.Error("failed to open dedup store", "error", err)
		os.Exit(1)
	}
	defer db.Close()

	now := time.Now()
	since := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())

	d, err := db.Digest(since)
	if err != nil {
		logger.Error("failed to compute digest", "error", err)
		os.Exit(1)
	}

	text := formatDigest(d, since.Format("2006-01-02"))

	if cfg.DryRun {
		fmt.Println(text)
		logger.Info("[DRY RUN] would send digest", "total", d.Total, "matched", d.Matched, "location_excluded", d.LocationExcluded)
		return
	}
	if err := cfg.RequireTelegram(); err != nil {
		logger.Error("telegram not configured", "hint", "set DRY_RUN=true in .env to print the digest instead of sending", "error", err)
		os.Exit(1)
	}
	tg := telegram.New(cfg.TelegramBotToken, cfg.TelegramChatID)
	if err := tg.Send(text); err != nil {
		logger.Error("failed to send digest", "error", err)
		os.Exit(1)
	}
	logger.Info("digest sent", "total", d.Total, "matched", d.Matched, "location_excluded", d.LocationExcluded)
}

func formatDigest(d store.Digest, date string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Daily digest — %s\n\n", date)
	fmt.Fprintf(&b, "Scanned: %d new posts\n", d.Total)
	fmt.Fprintf(&b, "Matched & sent: %d\n", d.Matched)
	fmt.Fprintf(&b, "Excluded (location-locked): %d\n", d.LocationExcluded)
	fmt.Fprintf(&b, "Excluded (other - junior/intern/unpaid/etc): %d\n", d.NegativeExcluded)
	fmt.Fprintf(&b, "Below keyword threshold: %d\n", d.BelowThreshold)

	if len(d.LocationPosts) > 0 {
		b.WriteString("\nLocation-locked posts (for your own review):\n")
		for _, p := range d.LocationPosts {
			fmt.Fprintf(&b, "#%s: %s\n", p.Channel, p.Preview)
		}
	}
	return telegram.CapLength(b.String(), 0)
}

// runOnce performs exactly one scan pass over every configured channel. It
// never returns an error: every failure mode (browser launch, one channel's
// extraction, a Telegram send) is logged and the function degrades to
// "do as much as possible, then return" so the caller (cmdScan or the
// daemon loop) always completes cleanly.
func runOnce(cfg *config.Config, logger *slog.Logger) {
	if err := scanner.EnsureInstalled(); err != nil {
		logger.Error("playwright install failed", "error", err)
		return
	}

	if err := os.MkdirAll("data", 0o755); err != nil {
		logger.Error("failed to create data dir", "error", err)
		return
	}
	db, err := store.Open(filepath.Join("data", "slackjobs.db"))
	if err != nil {
		logger.Error("failed to open dedup store", "error", err)
		return
	}
	defer db.Close()

	var tg *telegram.Client
	if !cfg.DryRun {
		if err := cfg.RequireTelegram(); err != nil {
			logger.Error("telegram not configured", "hint", "set DRY_RUN=true in .env to test without sending", "error", err)
			return
		}
		tg = telegram.New(cfg.TelegramBotToken, cfg.TelegramChatID)
	} else {
		logger.Info("DRY_RUN enabled: matches will be logged, not sent to Telegram")
	}

	var summ *summarizer.Client
	if cfg.AnthropicAPIKey != "" {
		summ = summarizer.New(cfg.AnthropicAPIKey)
	} else {
		logger.Info("ANTHROPIC_API_KEY not set: alerts will include raw message text instead of a summary")
	}

	if !scanner.DebugPortAlive(cfg.DebugPort) {
		logger.Error("chrome isn't running with the debug port open; run `slackjobalert login` and keep that window open", "port", cfg.DebugPort)
		return
	}
	sess, err := scanner.ConnectExisting(fmt.Sprintf("http://localhost:%d", cfg.DebugPort))
	if err != nil {
		logger.Error("failed to connect to the running chrome window", "error", err)
		return
	}
	defer sess.Close()

	page, err := sess.Page()
	if err != nil {
		logger.Error("failed to open a browser page", "error", err)
		return
	}

	for _, ch := range cfg.Channels {
		logger.Info("scanning channel", "channel", ch.Name, "url", ch.URL)

		result, err := scanner.ScanChannel(page, ch.Name, ch.URL, "artifacts", logger)
		if err != nil {
			logger.Error("channel scan failed, continuing to next channel", "channel", ch.Name, "error", err)
			continue
		}
		if result.SignedOut {
			logger.Error("appears signed out of Slack for this channel; run `slackjobalert login` to re-authenticate", "channel", ch.Name, "screenshot", result.Screenshot)
			continue
		}
		if result.Screenshot != "" {
			logger.Warn("no messages extracted from channel; saved debug screenshot for inspection", "channel", ch.Name, "screenshot", result.Screenshot, "selector_tier", result.Tier)
		}
		logger.Info("messages extracted", "channel", ch.Name, "count", len(result.Messages), "selector_tier", result.Tier)

		newCount, matchedCount, sentCount, failedCount := processMessages(db, tg, summ, cfg, ch.Name, ch.Workspace, result.Messages, logger)
		logger.Info("channel scan complete", "channel", ch.Name, "new_messages", newCount, "matched", matchedCount, "sent", sentCount, "send_failed", failedCount)
	}
}

func processMessages(db *store.Store, tg *telegram.Client, summ *summarizer.Client, cfg *config.Config, channelName, workspace string, messages []scanner.RawMessage, logger *slog.Logger) (newCount, matchedCount, sentCount, failedCount int) {
	for _, m := range messages {
		fp := store.Fingerprint(channelName, m.Ts, m.Text)
		row, err := db.SeeMessage(fp, channelName, preview(m.Text), m.Ts)
		if err != nil {
			logger.Error("dedup store error, skipping message", "channel", channelName, "error", err)
			continue
		}
		if row.Notified {
			continue
		}
		newCount++

		res := matcher.Score(m.Text, cfg.PositiveKeywords, cfg.NegativeKeywords, cfg.LocationExcludeKeywords, cfg.MatchThreshold)
		if !res.Matched {
			category := store.CategoryBelowThreshold
			switch {
			case len(res.LocationExclude) > 0:
				category = store.CategoryLocationExclude
			case len(res.Negative) > 0:
				category = store.CategoryNegative
			}
			if err := db.MarkHandled(fp, category); err != nil {
				logger.Error("failed to mark non-matching message handled", "error", err)
			}
			continue
		}
		matchedCount++

		body := m.Text
		if summ != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			summary, err := summ.Summarize(ctx, m.Text)
			cancel()
			if err != nil {
				logger.Warn("summarization failed, sending raw message text instead", "channel", channelName, "error", err)
			} else {
				body = summary
			}
		}

		if cfg.DryRun {
			logger.Info("[DRY RUN] would send telegram alert", "channel", channelName, "workspace", workspace, "keywords", res.Positive, "preview", preview(body))
			sentCount++
			if err := db.MarkHandled(fp, store.CategoryMatched); err != nil {
				logger.Error("failed to mark dry-run message handled", "error", err)
			}
			continue
		}

		text := telegram.FormatAlert(workspace, channelName, body, m.Ts, res.Positive)
		if err := tg.Send(text); err != nil {
			logger.Error("telegram send failed; will retry on next scan", "channel", channelName, "error", err)
			failedCount++
			continue
		}
		sentCount++
		logger.Info("telegram alert sent", "channel", channelName, "keywords", res.Positive)
		if err := db.MarkHandled(fp, store.CategoryMatched); err != nil {
			logger.Error("failed to mark sent message handled", "error", err)
		}
	}
	return
}

func preview(text string) string {
	const max = 300
	t := strings.TrimSpace(text)
	r := []rune(t)
	if len(r) > max {
		return string(r[:max]) + "…"
	}
	return t
}
