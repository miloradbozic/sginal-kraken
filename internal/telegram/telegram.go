package telegram

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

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

// FormatAlert builds the message body sent to Telegram for a matched job post.
func FormatAlert(channel, preview, ts string, keywords []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Job match in #%s\n", channel)
	if ts != "" {
		fmt.Fprintf(&b, "Time: %s\n", ts)
	}
	if len(keywords) > 0 {
		fmt.Fprintf(&b, "Matched: %s\n", strings.Join(keywords, ", "))
	}
	b.WriteString("\n")
	b.WriteString(preview)
	return b.String()
}
