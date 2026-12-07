# telegram-bots

Monorepo for personal bots and related services.

## Structure

`packages/shared/`
Shared helpers for Telegram, LINE, auth, sessions, and other reusable client logic.

`packages/ilink/`
WeChat bot protocol support used by the clawbot bridge.

`bots/katakana/`
Telegram bot for CN/EN word lookup into Japanese reading / Katakana output.

`bots/katakana-line/`
LINE version of the katakana lookup bot.

`bots/xvideo/`
Telegram bot for X/Twitter and Weibo video extraction and delivery.

`bots/xvideo-line/`
LINE version of the X/Twitter video bot.

`bots/linesticker/`
LINE sticker packs for use outside LINE: a Telegram sticker set, or (via clawbot) a WeChat page of forwardable GIFs. The Worker only routes; conversion runs on GitHub Actions. See [bots/linesticker/README.md](bots/linesticker/README.md).

`bots/stagewatch/`
Scheduled Worker that watches artist and event news pages, deduplicates updates in KV, and pushes new items to Telegram.

`bots/toho-ticket/`
On-demand Telegram bot for TOHO Cinemas: browse theater → date → movie to see live showtime status, and render any showtime's seat map as a PNG with per-row available counts. Both views refresh in place; no polling, no stored state beyond a weekly theater-list cache.

`bots/daily-checkin/`
Scheduled Worker that posts the daily work check-in to Slack (weekdays 09:55 JST, one in-run retry ~5 min later that alerts on failure): Outlook calendar via Graph API + Jira sprint tickets.

`bots/gmail-lifecycle/`
Scheduled Worker (daily, D1-backed) that manages domain-based Gmail labels: promotes busy domains, archives stale ones, wakes them on new mail, and eventually deletes them.

`services/clawbot/`
Long-running WeChat bridge service: multimodal LLM chat over ilink, plus relaying LINE sticker links to `bots/linesticker`. No access to work tools. Runs on the home Pi via Docker; deployed manually (`make release-sha` in the service dir, set `TAG=<sha>` in the Pi stack's `.env`, then `docker compose pull clawbot && docker compose up -d clawbot`).

`services/opsbot/`
The Pi's ops service (Go) behind `@cc_pi_ops_bot`: stores events posted by other services and pushes `critical` ones to bark in real time, collects hourly container and host snapshots, and sends a daily Telegram report on which services are down, erroring or idle. Deployed like clawbot (`make release-sha`, then the sha tag in the Pi stack). See [services/opsbot/README.md](services/opsbot/README.md).

`services/settings-lock/`
Sidecar (Go) in the Pi's Emby and Jellyfin stacks that pins their custom settings: compares a lock file of non-default fields with the live ones every hour, writes them back in enforce mode, and reports to opsbot. Deployed like opsbot. See [services/settings-lock/README.md](services/settings-lock/README.md).

## Archives

No longer deployed; kept for reference. Not part of the pnpm workspace.

`archives/ctxd/`
Telegram bot that summarized Slack / Jira / Confluence links. Retired: work-tool access stays on the local Mac `ctxd` CLI only, never in chat bots.

`archives/herdbot/`
Telegram agent bot that shelled out to the `ctxd` CLI and ran a Claude Agent SDK loop for multi-turn conversation.

`archives/stake-odds/`, `archives/stake-odds-callback/`
Stake soccer odds watcher and its callback_query Worker.

`archives/pokemon-stock/`
Pokémon Center Online stock monitor.
