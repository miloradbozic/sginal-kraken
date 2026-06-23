package telegram

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// maxTelegramLen is the Bot API's limit on a sendMessage text body.
const maxTelegramLen = 4096

type Client struct {
	BotToken string
	ChatID   string
	HTTP     *http.Client
}

func New(botToken, chatID string) *Client {
	return &Client{
		BotToken: botToken,
		ChatID:   chatID,
		HTTP:     &http.Client{Timeout: 15 * time.Second},
	}
}

// Send posts a plain-text message via the Bot API sendMessage endpoint.
// Plain text (no parse_mode) is used deliberately: Markdown/HTML parse
// errors from unescaped job-post text are a common, silent way to lose
// alerts, and dedup state should never hinge on Telegram's formatting rules.
func (c *Client) Send(text string) error {
	endpoint := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", c.BotToken)
	form := url.Values{
		"chat_id": {c.ChatID},
		"text":    {text},
	}

	var lastErr error
	for attempt := 1; attempt <= 2; attempt++ {
		lastErr = c.post(endpoint, form)
		if lastErr == nil {
			return nil
		}
		if attempt < 2 {
			time.Sleep(2 * time.Second)
		}
	}
	return lastErr
}

func (c *Client) post(endpoint string, form url.Values) error {
	resp, err := c.HTTP.PostForm(endpoint, form)
	if err != nil {
		return fmt.Errorf("telegram request failed: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("telegram API returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil && !parsed.OK {
		return fmt.Errorf("telegram API error: %s", parsed.Description)
	}
	return nil
}

// FormatAlert builds the message body sent to Telegram for a matched job
// post. text is the full extracted message, truncated only as much as
// needed to stay under Telegram's maxTelegramLen — not an arbitrary preview
// cutoff. workspace is shown on its own line and omitted entirely if empty,
// since multiple configured channels can share a name across workspaces.
func FormatAlert(workspace, channel, text, ts string, keywords []string) string {
	var header strings.Builder
	fmt.Fprintf(&header, "Job match in #%s\n", channel)
	if workspace != "" {
		fmt.Fprintf(&header, "Workspace: %s\n", workspace)
	}
	if t := formatTimestamp(ts); t != "" {
		fmt.Fprintf(&header, "Time: %s\n", t)
	}
	if len(keywords) > 0 {
		fmt.Fprintf(&header, "Matched: %s\n", strings.Join(keywords, ", "))
	}
	header.WriteString("\n")

	return header.String() + CapLength(text, header.Len())
}

// CapLength truncates text to fit Telegram's sendMessage limit, leaving
// headerLen characters of budget for any prefix the caller will prepend.
func CapLength(text string, headerLen int) string {
	budget := maxTelegramLen - headerLen
	body := strings.TrimSpace(text)
	if r := []rune(body); len(r) > budget {
		return string(r[:budget-1]) + "…"
	}
	return body
}

// formatTimestamp converts a Slack message timestamp ("<epoch>.<fraction>",
// e.g. "1750701234.123456") into a human-readable UTC time. Returns "" if ts
// is empty or not parseable, so callers can omit the "Time:" line entirely.
func formatTimestamp(ts string) string {
	if ts == "" {
		return ""
	}
	sec, err := strconv.ParseFloat(ts, 64)
	if err != nil {
		return ""
	}
	return time.Unix(int64(sec), 0).UTC().Format("2006-01-02 15:04 MST")
}
