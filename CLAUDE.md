# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

A single Go binary that scans configured Slack channels (via the Slack web
client in a real Chrome browser) for senior backend/distributed-systems job
posts and forwards matches to Telegram. No servers, no database beyond a
local SQLite file, no Slack API, no AI/LLM matching — see README.md for the
full design rationale and known limitations before changing architecture.
One deliberate exception: an already-matched post is optionally summarized
via Claude Haiku before sending (see Summarization below) — matching itself
stays pure keyword rules.

## Commands

```bash
go build -o slackjobalert .       # build
go test ./...                     # run all tests
go test ./internal/matcher/ -run TestScore -v   # run a single test
```

Runtime commands (require `.env` + `config.json`, see README.md for setup):

```bash
./slackjobalert login    # one-time: opens a real Chrome window for manual Slack login
./slackjobalert scan     # one scan pass over all configured channels, then exit
./slackjobalert daemon   # loops `scan` every SCAN_INTERVAL_SECONDS
./slackjobalert digest   # one Telegram message: today's scanned/matched/excluded counts
```

There is no lint config in this repo; `go vet ./...` / `gofmt -l .` are the
only checks available.

## Architecture

**Command flow** (`main.go`): `login`/`scan`/`daemon` all call
`config.Load()` then drive the same `internal/` packages. `daemon` just loops
`runOnce` (used by `scan` too) with panic recovery per cycle so one bad cycle
never kills the process. `runOnce` is intentionally never-erroring: every
failure (browser not running, one channel's extraction, a Telegram send) is
logged and execution moves on to the next channel/cycle rather than aborting.

**Browser model — the one non-obvious thing in this codebase**
(`internal/scanner/scanner.go`): this tool never launches its own automated
browser for scanning. `login` shells out to the **system** `google-chrome`
binary directly (`LaunchManualChrome`) with `--remote-debugging-port`, *not*
through Playwright's launcher — a Playwright-launched browser carries
`navigator.webdriver=true`, which Google's OAuth blocks for Slack SSO logins.
The user logs in manually in that real, visible window. `scan`/`daemon` then
attach to that same already-running, already-authenticated Chrome process via
CDP (`ConnectExisting` → `playwright.Chromium.ConnectOverCDP`), navigate it
between channels, and read the DOM — they never own or close that browser
context. This window must stay open between scans: relaunching a fresh
browser process forces this Slack workspace's SSO to re-authenticate, even
with a persisted profile dir, which is why the architecture is "one
long-lived window" rather than "launch fresh each scan." Don't try to
simplify this back to a normal Playwright-launched browser without re-reading
README.md ("How it works" / "Known limitations") first.

**DOM extraction** (`extractJS` in `scanner.go`): tries three selector tiers
in order of specificity (`data-qa="message_container"` → class-based
`c-message_kit__background` → generic `role="listitem"`) because Slack's web
client has shipped multiple DOM generations. Falls back tier by tier rather
than failing outright; if a channel still comes back signed-out or empty, a
full-page screenshot is saved to `artifacts/` for debugging instead of just
logging an error.

**Dedup** (`internal/store`): each message is fingerprinted — Slack's own
message timestamp if extracted, else a hash of channel+normalized text — and
upserted into a `seen_messages` SQLite row with a `notified` flag. A message
is only re-evaluated on a later scan if `notified` is still 0, which happens
specifically when a Telegram send failed (so outages self-heal next cycle);
non-matches are marked `notified=1` immediately so they're never rescored.

**Matching** (`internal/matcher`): plain substring keyword scoring, no
fuzzing/AI. A hit in *either* `negative_keywords` or
`location_exclude_keywords` vetoes a match outright regardless of positive
hits — they're tracked as separate fields on `matcher.Result`
(`Negative`/`LocationExclude`) purely so callers can report *why* a message
was excluded; otherwise it matches once positive hit count reaches
`match_threshold` from `config.json`.

**Config** (`internal/config`): `.env`-style file parsed manually (not a
library) into process env vars, real env vars always take precedence over the
file. `config.json` (or `$SLACKJOBS_CONFIG`) holds channels (each with an
optional `workspace` label, surfaced as its own line in Telegram alerts) +
keyword lists and is validated (non-empty channels, names/URLs present)
before any command runs.

**Categorized dedup + digest** (`internal/store`): every `seen_messages` row
carries a `category` column (`matched` / `location_excluded` /
`negative_excluded` / `below_threshold`), set when `MarkHandled` is called.
`Store.Digest(since)` aggregates rows by category for `cmdDigest` in
`main.go` — the `digest` subcommand sends one Telegram message summarizing
today's counts plus a list of every location-excluded post (channel +
preview) so the user can review what's being filtered out specifically for
location reasons. `category` was added via an `ALTER TABLE` in `migrate()`
(checked with `PRAGMA table_info` first, since SQLite's `ADD COLUMN` isn't
idempotent) — rows written before this existed keep `category=''` and are
counted in a digest's total but not in any specific bucket.

**Summarization** (`internal/summarizer`): only runs on messages that already
passed `matcher.Score` — never used for matching/ranking itself. If
`ANTHROPIC_API_KEY` is unset, `runOnce` skips creating a `summarizer.Client`
entirely and the raw (length-capped) message text is sent instead; a failed
API call falls back the same way per-message rather than dropping the alert.
Uses the official `anthropic-sdk-go`, Claude Haiku (`claude-haiku-4-5-20251001`)
— cheap/fast is the right call here since volume is bounded by "messages that
already matched keywords," not "every scanned message."

## Constraints carried over from the original design brief

This project was deliberately built to optimize for a working MVP over
completeness or elegance. When asked to extend it, default to the
simplest/most robust option and avoid scope creep in these directions unless
explicitly asked: Docker/Kubernetes/microservices, Redis/RabbitMQ/Postgres,
cloud deployment, any web UI, the official Slack API, AI/LLM/embeddings-based
*matching*. Outbound Telegram only (no bot commands/webhooks/polling). The
original brief also banned AI/LLM use project-wide; that was deliberately
relaxed once, narrowly, for post-match summarization only (see Summarization
above) — don't read that as an opening to add AI elsewhere (ranking, semantic
search, auto-replies) without the same explicit user sign-off.
