package scanner

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/playwright-community/playwright-go"
)

// waitSelectors covers every state we might land on after navigating to a
// channel URL: a logged-in message list (two DOM generations of Slack's web
// client), a generic list fallback, or a sign-in form. Waiting on the union
// lets us proceed as soon as the page settles into any of these states
// instead of guessing which one Slack will render.
const waitSelectors = `[data-qa="message_container"], [class*="c-message_kit__background"], [role="listitem"], [data-qa="signin_form"], input[name="email"], button[data-qa="signin_button"]`

type Session struct {
	pw       *playwright.Playwright
	Ctx      playwright.BrowserContext
	attached bool // true if Ctx belongs to a browser we connected to rather than launched
}

// EnsureInstalled downloads the Playwright driver only. It deliberately
// skips Playwright's bundled Chromium download: Playwright's installer
// rejects very new/uncommon Linux distros by exact version-string match
// (e.g. it doesn't yet recognize Ubuntu 26.04). This doesn't matter anyway
// since this package never has Playwright launch a browser itself (see
// ConnectExisting for why), so no browser binary download is needed at all.
func EnsureInstalled() error {
	return playwright.Install(&playwright.RunOptions{
		SkipInstallBrowsers: true,
	})
}

// DebugPortAlive reports whether a Chrome instance is already listening on
// the given remote-debugging port.
func DebugPortAlive(port int) bool {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://localhost:%d/json/version", port))
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// LaunchManualChrome starts a plain, non-automated Google Chrome process
// with a remote-debugging port open, detached so it keeps running after this
// program exits. Deliberately does NOT go through Playwright: a browser
// started via Playwright's launch path carries the --enable-automation flag
// (which sets navigator.webdriver=true), and Google's sign-in blocks OAuth
// from any browser exhibiting that flag ("This browser or app may not be
// secure"). A plain `chrome --remote-debugging-port=...` process has no such
// flag, so the user can complete real SSO login in it, and ConnectExisting
// can still attach to it afterward over the same debugging port.
func LaunchManualChrome(profileDir, url string, port int) error {
	absProfileDir, err := filepath.Abs(profileDir)
	if err != nil {
		return fmt.Errorf("resolving profile dir %q: %w", profileDir, err)
	}
	if err := os.MkdirAll(absProfileDir, 0o755); err != nil {
		return fmt.Errorf("creating profile dir %q: %w", absProfileDir, err)
	}

	cmd := exec.Command("google-chrome",
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--user-data-dir="+absProfileDir,
		"--no-first-run",
		"--no-default-browser-check",
		url,
	)
	// Fully detach: a new session/process group so this Chrome survives
	// after the launching command exits, and isn't killed if this program
	// is later interrupted.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("launching chrome: %w", err)
	}
	return nil
}

// ConnectExisting attaches to an already-running Chrome via its
// remote-debugging port (see LaunchManualChrome) and returns its existing
// browser context — the same one the user is already looking at and
// authenticated in. Close() on the returned Session only disconnects; the
// real browser window and its session keep running untouched, which is the
// whole point: re-launching a fresh browser process would force this
// workspace's SSO to re-authenticate (see README "Known limitations").
func ConnectExisting(cdpURL string) (*Session, error) {
	pw, err := playwright.Run()
	if err != nil {
		return nil, fmt.Errorf("starting playwright driver: %w", err)
	}

	browser, err := pw.Chromium.ConnectOverCDP(cdpURL)
	if err != nil {
		pw.Stop()
		return nil, fmt.Errorf("connecting to chrome at %s: %w", cdpURL, err)
	}

	contexts := browser.Contexts()
	if len(contexts) == 0 {
		pw.Stop()
		return nil, fmt.Errorf("connected to chrome at %s but it has no open browser context (is a page loaded?)", cdpURL)
	}

	return &Session{pw: pw, Ctx: contexts[0], attached: true}, nil
}

// Close releases this Session. For an attached Session (ConnectExisting)
// this only disconnects our Playwright driver — the real Chrome window and
// its login session keep running. Only a Session that launched its own
// browser context would have that context closed too, but nothing in this
// package launches browsers anymore (see ConnectExisting).
func (s *Session) Close() {
	if !s.attached && s.Ctx != nil {
		_ = s.Ctx.Close()
	}
	if s.pw != nil {
		_ = s.pw.Stop()
	}
}

func (s *Session) Page() (playwright.Page, error) {
	pages := s.Ctx.Pages()
	if len(pages) > 0 {
		return pages[0], nil
	}
	return s.Ctx.NewPage()
}

type RawMessage struct {
	Text   string `json:"text"`
	Author string `json:"author"`
	Ts     string `json:"ts"`
	Tier   int    `json:"tier"`
}

type ExtractResult struct {
	Messages  []RawMessage `json:"messages"`
	Tier      int          `json:"tier"`
	SignedOut bool         `json:"signedOut"`
}

// ChannelResult is what ScanChannel returns: extracted messages plus enough
// state for the caller to log a clear, actionable outcome.
type ChannelResult struct {
	Messages   []RawMessage
	SignedOut  bool
	Tier       int
	Screenshot string // path to a saved screenshot, set only on failure/empty extraction
}

// Goto navigates to a channel URL and waits for the page to settle into a
// recognizable state (message list or sign-in form). It does not error out
// on a slow/empty render — extraction afterwards decides whether the result
// is usable, so a single flaky wait doesn't abort the whole scan.
func Goto(page playwright.Page, url string) error {
	_, err := page.Goto(url, playwright.PageGotoOptions{
		Timeout:   playwright.Float(45000),
		WaitUntil: playwright.WaitUntilStateDomcontentloaded,
	})
	if err != nil {
		return fmt.Errorf("navigating to %s: %w", url, err)
	}
	_, _ = page.WaitForSelector(waitSelectors, playwright.PageWaitForSelectorOptions{
		Timeout: playwright.Float(20000),
	})
	// Slack's virtualized message list keeps painting briefly after the
	// first matching node appears; give it a moment before reading the DOM.
	page.WaitForTimeout(1500)
	return nil
}

// Extract pulls visible messages out of the current page using a tiered
// selector strategy (see extractJS), so a Slack front-end update that
// renames one class doesn't take down the whole scanner.
func Extract(page playwright.Page) (ExtractResult, error) {
	raw, err := page.Evaluate(extractJS)
	if err != nil {
		return ExtractResult{}, fmt.Errorf("evaluating extraction script: %w", err)
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return ExtractResult{}, fmt.Errorf("marshaling extraction result: %w", err)
	}
	var res ExtractResult
	if err := json.Unmarshal(b, &res); err != nil {
		return ExtractResult{}, fmt.Errorf("decoding extraction result: %w", err)
	}
	return res, nil
}

// ScanChannel navigates to the channel URL, extracts messages, and saves a
// debug screenshot whenever nothing usable came back (signed out or zero
// messages found by every selector tier). Callers should treat a non-nil
// error or a SignedOut result as "skip this channel, log loudly, move on" —
// never as a reason to crash the whole run.
func ScanChannel(page playwright.Page, channelName, url, artifactsDir string, logger *slog.Logger) (ChannelResult, error) {
	if err := Goto(page, url); err != nil {
		shot := saveFailureScreenshot(page, artifactsDir, channelName, "navigate-failed", logger)
		return ChannelResult{Screenshot: shot}, err
	}

	res, err := Extract(page)
	if err != nil {
		shot := saveFailureScreenshot(page, artifactsDir, channelName, "extract-failed", logger)
		return ChannelResult{Screenshot: shot}, err
	}

	result := ChannelResult{Messages: res.Messages, SignedOut: res.SignedOut, Tier: res.Tier}
	if res.SignedOut || len(res.Messages) == 0 {
		result.Screenshot = saveFailureScreenshot(page, artifactsDir, channelName, "empty-or-signed-out", logger)
	}
	return result, nil
}

func saveFailureScreenshot(page playwright.Page, artifactsDir, channelName, reason string, logger *slog.Logger) string {
	if err := os.MkdirAll(artifactsDir, 0o755); err != nil {
		if logger != nil {
			logger.Warn("could not create artifacts dir", "error", err)
		}
		return ""
	}
	stamp := time.Now().UTC().Format("20060102T150405Z")
	name := fmt.Sprintf("%s_%s_%s.png", stamp, sanitize(channelName), reason)
	path := filepath.Join(artifactsDir, name)

	if _, err := page.Screenshot(playwright.PageScreenshotOptions{Path: playwright.String(path), FullPage: playwright.Bool(true)}); err != nil {
		if logger != nil {
			logger.Warn("failed to save debug screenshot", "error", err)
		}
		return ""
	}
	return path
}

func sanitize(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			out = append(out, r)
		default:
			out = append(out, '-')
		}
	}
	return string(out)
}

// extractJS reads the currently rendered Slack channel page and returns
// {messages, tier, signedOut}. It tries three selector strategies in order
// of specificity because Slack has shipped at least two different message
// DOM structures historically, and either can be active depending on
// rollout: data-qa attributes (older/stable) and class-based message_kit
// (newer). Tier 3 is a last-resort generic listitem scrape used only if
// both known structures are absent, so the scanner degrades instead of
// returning nothing.
const extractJS = `() => {
  function textOf(el) {
    if (!el) return '';
    return (el.innerText || el.textContent || '').trim();
  }

  let containers = Array.from(document.querySelectorAll('[data-qa="message_container"]'));
  let tier = 1;

  if (containers.length === 0) {
    containers = Array.from(document.querySelectorAll('[class*="c-message_kit__background"]'));
    tier = 2;
  }

  if (containers.length === 0) {
    const pane = document.querySelector('[data-qa="message_pane"], [data-qa="slack_kit_list"], [role="main"]');
    if (pane) {
      containers = Array.from(pane.querySelectorAll('[role="listitem"]'));
    }
    tier = 3;
  }

  const messages = [];
  for (const el of containers) {
    const textEl = el.querySelector('[data-qa="message-text"], .p-rich_text_section');
    const text = textEl ? textOf(textEl) : textOf(el);
    if (!text) continue;

    let author = '';
    const authorEl = el.querySelector('[data-qa="message_sender_name"], .c-message__sender_button, .c-message_kit__sender');
    if (authorEl) author = textOf(authorEl);

    let ts = '';
    const tsLink = el.querySelector('a[data-qa="timestamp"], a.c-timestamp');
    if (tsLink && tsLink.href) {
      const m = tsLink.href.match(/\/p(\d{10})(\d{3,6})$/);
      if (m) ts = m[1] + '.' + m[2];
    }
    if (!ts) {
      const dataTs = el.getAttribute('data-ts') || (tsLink && tsLink.getAttribute('data-ts'));
      if (dataTs) ts = dataTs;
    }

    messages.push({ text, author, ts, tier });
  }

  const signedOut = !!document.querySelector('[data-qa="signin_form"], input[name="email"], button[data-qa="signin_button"]');

  return { messages, tier, signedOut };
}`
