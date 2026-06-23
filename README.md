# slackjobalert

Scans configured Slack channels in the Slack web app for senior backend /
distributed systems job posts, and sends matches to Telegram. Single Go
binary, no servers, no databases beyond a local SQLite file.

## How it works

1. `login` launches a plain, non-automated Google Chrome window (your real
   system Chrome, with a remote-debugging port open) and tells you to log
   into Slack yourself in it — this tool never sees or handles your
   password/MFA. It then polls automatically until it detects you're in.
2. That Chrome window **stays running**. `scan` and `daemon` don't launch
   their own browser — they attach to this same already-open, already
   logged-in window over Chrome's remote-debugging port, navigate it to each
   configured channel, and extract visible messages from the DOM.
3. Each message is scored against keyword lists from `config.json`. New
   matches are sent to Telegram. Everything (matching or not) is recorded in
   a local SQLite file so nothing is ever sent twice.
4. `daemon` just runs `scan` on a loop, every `SCAN_INTERVAL_SECONDS`.

**Why one long-running window instead of relaunching per scan:** that was
the original design, but in testing, some Slack workspaces enforce SSO
(e.g. "Sign in with Google") with a session policy that requires
re-authenticating on *every new browser process* — even a completely manual
one with zero automation involved. Relaunching a browser for every scan
would mean re-doing full interactive SSO login every cycle, which defeats
the point of a daemon. Keeping one browser process alive for as long as
possible sidesteps that entirely: nothing about *using* an already-open,
already-authenticated tab triggers re-auth, only starting a fresh process
does. If this Chrome window is ever closed, re-run `login` to start a new
one and re-authenticate once.

## Setup

```bash
go build -o slackjobalert .

cp .env.example .env
cp config.example.json config.json
```

Edit `.env`:
- `TELEGRAM_BOT_TOKEN` — create a bot with [@BotFather](https://t.me/BotFather), it gives you this token.
- `TELEGRAM_CHAT_ID` — message your bot once, then visit
  `https://api.telegram.org/bot<token>/getUpdates` and read `chat.id` from
  the response. (Or message [@userinfobot](https://t.me/userinfobot) for your own user id.)
- Leave `DRY_RUN=true` for your first run so you can verify everything
  works before any real Telegram message is sent.

Edit `config.json` — start with **one channel**:
```json
{
  "channels": [
    { "name": "jobs-backend", "url": "https://app.slack.com/client/TXXXXXXXX/CXXXXXXXX", "workspace": "your-workspace-name" }
  ],
  "positive_keywords": ["golang", "backend engineer", "remote", "..."],
  "negative_keywords": ["internship", "junior", "unpaid", "trainee"],
  "location_exclude_keywords": ["us citizens only", "uk based", "est timezone"],
  "match_threshold": 1
}
```

To get a real channel URL: open the channel in Slack web/desktop, click the
channel name → copy link (or just copy the URL from your browser's address
bar while viewing the channel in `app.slack.com`). Add more entries to
`channels` once the first one is confirmed working.

## First run: authenticate

```bash
./slackjobalert login
```

A visible, plain Chrome window opens (profile dir from
`PLAYWRIGHT_PROFILE_DIR`, debug port from `PLAYWRIGHT_DEBUG_PORT`). Log into
Slack yourself in that window (including any MFA/SSO). The tool polls
automatically every few seconds (up to 10 minutes) and detects on its own
once messages are visible — no key presses needed.

**Leave that Chrome window open after login succeeds.** `scan`/`daemon`
attach to it rather than opening a new one — closing it ends the session
(see "How it works" for why). If you run `login` again while it's still
open, it reuses that same window instead of starting another.

## Run a scan

```bash
./slackjobalert scan
```

With `DRY_RUN=true`, matches are logged to stdout and `logs/app.log` but
never sent to Telegram — use this to sanity-check keyword matching against
real messages first. Check `artifacts/` for a screenshot if a channel scan
comes back empty or signed-out — it captures exactly what the browser saw,
which is the fastest way to debug a selector or login problem.

Once a dry run looks right, set `DRY_RUN=false` in `.env` and run again —
real matches will go to Telegram. Run it once more right after: it should
log `new_messages=0` for everything already seen, proving deduplication
works.

## Run continuously

```bash
./slackjobalert daemon
```

Loops `scan` every `SCAN_INTERVAL_SECONDS` (default 120), attaching to the
already-running Chrome window each cycle (see "How it works") rather than
launching a new browser. A panic in one cycle is caught and logged; the
daemon keeps running. If the Chrome window gets closed or crashes, each
cycle logs a clear error ("chrome isn't running with the debug port open")
and keeps retrying — run `login` again to bring it back, no daemon restart
needed.

To keep it running across terminal sessions/reboots, use a process manager
appropriate for your setup (`systemd --user`, `tmux`, `nohup ... &`, etc.) —
intentionally left out of this MVP to keep the moving parts minimal.

## Daily digest

```bash
./slackjobalert digest
```

Sends one Telegram message summarizing everything first seen *today*: how
many new posts were scanned, how many matched and were sent, and a breakdown
of why the rest were excluded — specifically separating posts excluded for
being **location-locked** (e.g. "US citizens only") from other exclusions
(junior/intern/unpaid) and from posts that just didn't hit enough positive
keywords. Location-locked posts are listed individually (channel + preview)
so you can review what's being filtered out for that reason specifically.
Not scheduled automatically — run it manually, or wire it into `cron`/a
`systemd` timer alongside however you're already running `daemon`.

## Configuration reference

| Variable | Purpose |
|---|---|
| `TELEGRAM_BOT_TOKEN` | Bot API token from @BotFather |
| `TELEGRAM_CHAT_ID` | Where alerts are sent |
| `PLAYWRIGHT_PROFILE_DIR` | Chrome profile dir (cookies/session) used by `login` |
| `PLAYWRIGHT_DEBUG_PORT` | Chrome remote-debugging port `login` opens and `scan`/`daemon` attach to |
| `SCAN_INTERVAL_SECONDS` | Daemon loop interval |
| `DRY_RUN` | `true` to log matches instead of sending them |
| `ANTHROPIC_API_KEY` | Optional. Summarizes matched posts (role/location/salary/notable) via Claude Haiku before sending. Unset = raw message text. |

`config.json`: `channels` (name + explicit Slack URL + optional `workspace`
label, shown as its own line in the Telegram alert — useful once you're
monitoring channels across more than one Slack workspace; no
auto-discovery), `positive_keywords`, `negative_keywords` (any hit here
vetoes a match outright, regardless of positive hits),
`location_exclude_keywords` (same veto behavior, tracked separately so the
daily digest can report location-locked exclusions on their own line),
`match_threshold` (minimum positive keyword hits required).

## Architecture

```
main.go            subcommands: login, scan, daemon; wires everything together
internal/config    .env + config.json loading/validation
internal/scanner   Playwright browser control + defensive DOM extraction
internal/matcher   keyword scoring (no AI/LLM — plain substring rules)
internal/store     SQLite dedup (fingerprint -> seen/matched/notified)
internal/summarizer Claude Haiku call, matched posts only — raw text -> role/location/salary/notable (optional, needs ANTHROPIC_API_KEY)
internal/telegram  Bot API sendMessage, plain text, one retry
```

Single Go binary using the community `playwright-go` binding, which drives
the same browser-automation protocol as official Playwright — but only to
*attach* to an already-running Chrome (`ConnectOverCDP`), never to launch
one itself (see "How it works" for why). No Slack API, no webhooks/polling
on the Telegram side (outbound `sendMessage` only), no Docker/database
server — everything is local files (SQLite, a Chrome profile directory, log
files, screenshot artifacts).

**Dedup design:** each extracted message gets a fingerprint (Slack message
timestamp if found in the DOM, else a hash of channel+text) and a row in
SQLite with a `notified` flag. A message is only re-evaluated on a later
scan if `notified` is still `0` — which happens for messages that failed to
send to Telegram (so a Telegram outage is retried on the next cycle)
non-matches are marked `notified=1` immediately so they're never rescored.

**Selector strategy:** Slack's web client DOM has shipped at least two
different message-markup generations. The extraction script
(`internal/scanner/scanner.go`, `extractJS`) tries three selector tiers in
order of specificity and falls back automatically; if all three come back
empty, or a sign-in form is detected, the channel is logged as failed and
the scan continues to the next channel — it never crashes the whole run.

## Known limitations

- **The Chrome window opened by `login` must stay open and logged in.**
  This tool never launches its own browser for scanning — only attaches to
  that one. If it's closed (or the machine reboots), `scan`/`daemon` will
  log a connection error every cycle until you run `login` again.
- **SSO-enforced Slack workspaces re-authenticate per browser process, not
  per cookie expiry.** This was discovered empirically (see "How it works")
  — even a fully manual, non-automated Chrome relaunch on the same profile
  hit a fresh sign-in screen. The one-long-lived-window architecture exists
  specifically to work around this.
- **Slack's DOM is undocumented and can change.** If a channel repeatedly
  extracts 0 messages, check the screenshot in `artifacts/` first — it's
  almost always either a login/session problem (re-run `login`) or a
  selector that needs updating in `extractJS`.
- **This machine's Ubuntu release (26.04) isn't yet recognized by
  Playwright's own Chromium installer.** Doesn't matter in practice here
  since this tool never has Playwright launch a browser at all — `login`
  starts your real system Google Chrome directly, and `scan`/`daemon`
  attach to it.
- No retry queue beyond "try again next scan" — a message that fails to
  send to Telegram is retried on the next cycle, not immediately.
- Sequential channel scanning only (by design, for simplicity/rate-limit
  friendliness) — scan time grows linearly with channel count.
- No automatic channel discovery — channel URLs are configured explicitly.

## Suggested next improvements (not in MVP scope)

- Smarter dedup fingerprinting if Slack's timestamp markup ever changes.
- A `--config` flag instead of (only) the `SLACKJOBS_CONFIG` env var.
- systemd unit file / launchd plist for daemon mode, if this becomes a
  permanent fixture rather than something run ad hoc.
- Periodic cleanup of old rows in `seen_messages` (currently grows
  unbounded, though at plain-text-row sizes this is many years before it
  matters).
