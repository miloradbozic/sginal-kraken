// Package summarizer turns a raw Slack job-post message into a short
// structured summary via Claude, so Telegram alerts are scannable instead of
// a wall of pasted text. It is the one deliberate exception to this
// project's "no AI" rule: matching itself stays pure keyword rules, this
// only reformats a message that already matched.
package summarizer

import (
	"context"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

type Client struct {
	anthropic anthropic.Client
}

func New(apiKey string) *Client {
	return &Client{anthropic: anthropic.NewClient(option.WithAPIKey(apiKey))}
}

const promptTemplate = `Extract structured info from this Slack job posting so it can be scanned at a glance. Output only the fields below that are actually mentioned in the message - omit a field entirely rather than writing "not specified" or similar.

Role: <job title>
Company: <company name, if mentioned>
Location: <city/region, or Remote/Hybrid/Onsite>
Salary: <compensation, if mentioned>
Notable: <up to 2 short points on anything else worth knowing - tech stack, seniority, contract length, how to apply, deadline>
Summary: <1-2 plain-language sentences on what the role and company actually are>

Message:
%s`

// Summarize asks Claude Haiku to extract role/location/salary/notable
// details from a raw job post. Returns an error (never a partial/garbled
// result) so the caller can fall back to the raw message text.
func (c *Client) Summarize(ctx context.Context, text string) (string, error) {
	resp, err := c.anthropic.Messages.New(ctx, anthropic.MessageNewParams{
		Model:     anthropic.ModelClaudeHaiku4_5_20251001,
		MaxTokens: 300,
		Messages: []anthropic.MessageParam{
			anthropic.NewUserMessage(anthropic.NewTextBlock(fmt.Sprintf(promptTemplate, text))),
		},
	})
	if err != nil {
		return "", fmt.Errorf("anthropic summarize request: %w", err)
	}

	var b strings.Builder
	for _, block := range resp.Content {
		if tb, ok := block.AsAny().(anthropic.TextBlock); ok {
			b.WriteString(tb.Text)
		}
	}
	summary := strings.TrimSpace(b.String())
	if summary == "" {
		return "", fmt.Errorf("anthropic summarize: empty response")
	}
	return summary, nil
}
