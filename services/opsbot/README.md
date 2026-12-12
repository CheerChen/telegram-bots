# opsbot

The Pi's ops service, speaking through the Telegram bot `@cc_pi_ops_bot`:
an event store with real-time alerts, an hourly host and container
collector, and a daily report that says which services are not doing
their job.

## Why

Uptime monitors only tell you if a service responds; they can't detect
"online but broken". A scraper can return 200 OK while its Cloudflare
clearance has expired and every upstream request silently fails. opsbot
takes **semantic-level failure events** from services, and once a day
reads every container's logs to judge whether it is actually working.

## Architecture

```
┌─────────────┐  POST /api/v1/events   ┌───────────────┐  critical  ┌───────────┐
│  Services   │ ─────────────────────► │               │ ─────────► │ bark/Slack│
└─────────────┘                        │    opsbot     │            └───────────┘
┌─────────────┐  hourly: docker logs,  │ (Go + SQLite) │  daily     ┌───────────┐
│  Collector  │  journal, SMART, df ─► │   snapshots   │ ─────────► │ Telegram  │
│ (in-process)│                        └───────────────┘   report   └───────────┘
└─────────────┘
```

There is no web page: the daily report is the human view. `GET /healthz`
is the homepage status probe (see Deploy), and the JSON endpoints below are for
curl or an agent digging for evidence.

## Deploy

Built on the Mac (linux/arm64), pushed to the Pi's registry:

```bash
make release-sha    # pushes 192.168.0.110:5000/opsbot:<sha> and :latest
```

The Pi stack `/opt/stacks/opsbot` holds a copy of `deploy/dockge/compose.yaml`
with the real drive ids, `opsbot.env` (secrets, from the template here) and
`known.yaml`. Set the image tag to the sha, then `docker compose up -d`.
Host port 8089; callers post to `http://192.168.0.110:8089/api/v1/events`.

Smoke test:

```bash
curl -X POST http://192.168.0.110:8089/api/v1/events -H 'Content-Type: application/json' -d '{
  "source": "test", "event_id": "manual_test", "severity": "error",
  "fingerprint": "test:manual:1", "status": "firing",
  "message": "Hello from curl", "timestamp": "2026-08-29T12:00:00Z"
}'
curl -X POST 'http://192.168.0.110:8089/api/v1/report?send=0'
```

The homepage tile's status dot probes `/healthz`:
`siteMonitor: http://192.168.0.110:8089/healthz`.

## Event Schema

See [docs/spec.md](docs/spec.md) for the full specification.

Minimal example:
```json
{
  "source": "my-service",
  "event_id": "db_down",
  "severity": "critical",
  "fingerprint": "my-service:db:primary",
  "status": "firing",
  "message": "Cannot connect to primary database",
  "timestamp": "2026-08-29T12:00:00Z"
}
```

## Routing

Every event is stored. Only `critical` events push to bark / Slack in real
time (with the suppression below); `info`, `warning` and `error` only show up
in the next daily report, which lists the event groups that fired in its
window.

## Suppression

Same-fingerprint events follow exponential backoff:
`immediate → 5m → 15m → 30m → 60m (cap)`.

A `resolved` event is always pushed immediately and resets the backoff.

## Collector

Every hour (`COLLECT_INTERVAL`, `0` disables) opsbot stores a compressed
snapshot of the window since the previous run, kept for `COLLECT_RETENTION`
(default 14 days). The raw sources don't keep a day of history on the Pi:
re-creating a container drops its docker logs, and journald rotates within a
day once its 500M cap is full.

| kind | subject | content |
|---|---|---|
| `container` | container name | state, exit code, restart count, `doctor.*` labels, log digest |
| `journal` | `kernel` / `system` | kernel `-p 4` (minus "callbacks suppressed"); everything else `-p 3` |
| `boots` | `host` | boots that started in the window |
| `disks` | `host` | SMART identity, health and key attributes per drive, with its current `sdX` |
| `filesystems` | `host` | usage per `DISK_PATHS` entry (`label=path`) |
| `thermal` | `host` | SoC temperature |
| `events` | `opsbot` | opsbot events grouped by source / event / severity |

A log digest folds lines into templates (numbers, hashes, timestamps and URLs
masked; JSON lines reduced to level + message + error): count, first and last
time, one raw sample. Error and warning templates come first. A line's level
is the one it states (`level=`, `"level":`, or a leading `INF` / `WRN` / `ERR` /
`[INFO]` token after any timestamp), so an info line with an `error=` field
is not an error; only lines without a stated level are matched by keyword.

```bash
curl -X POST http://192.168.0.110:8089/api/v1/collect            # collect now
curl http://192.168.0.110:8089/api/v1/collect/runs               # runs of the last 24h
curl 'http://192.168.0.110:8089/api/v1/snapshots?kind=disks'     # ?hours=N&kind=&subject=
```

Mounts and permissions are in `deploy/dockge/docker-compose.yml`: read-only
docker socket, journal and data disk; the two drives passed by
`/dev/disk/by-id`; `SYS_RAWIO` for smartctl; host gids for journal, disk and
docker. No privileged mode.

Not collected yet: CPU throttling (the Pi 5 needs `vcgencmd` and `/dev/vcio`).

## Daily report

`POST /api/v1/report` builds a coarse screening of the last 24h from the
snapshots and sends it to Telegram (`TELEGRAM_BOT_TOKEN`, `TELEGRAM_CHAT_ID`) as one HTML message: services, host, and events & collection, each a few summary lines plus a collapsed 详情 block; empty sections are left out, and an all-clear day is one silent line.
`?send=0` returns it without sending; `?hours=N` narrows the window for tests.
Each report is stored in the `reports` table.

Each container gets one verdict: 挂了 / 出错 / 没干活 / 正常 (plus 已停止 for
containers with restart policy `no`). Rules decide first: a stopped container
is down or stopped by its restart policy; a running one with no
`doctor.expect` label, no error lines, no restarts and not unhealthy is
normal. The rest go to the LLM (`LLM_BASE_URL`, `LLM_API_KEY`, `LLM_MODEL`,
default `free-llm`) with their merged log digest and return a verdict plus
one line of evidence. Host signals get one LLM call that lists problems,
naming disks by model. No root-cause analysis: the report only points at
what needs a look.

It runs by itself every day at `REPORT_AT` (default `17:30`, in `REPORT_TZ`,
default `Asia/Tokyo`; empty disables), right after a fresh collection so the
window ends at send time. Problems not in the previous sent report are marked
🆕, and what that report flagged but is fine now is listed as 已恢复. If the
slot was missed (opsbot down at the time), the report goes out on start.
After each run it pings `HEALTHCHECK_PING_URL` (healthchecks.io), with `/fail`
appended when the report failed; a failure is also posted to the chat.

SMART is checked by rule, not by the model: pending / reallocated /
uncorrectable / CRC counters above zero, a FAILED health check, or a drive
above 55°C. Errors that stopped at least 6h before the window end count as
over.

### Known problems

`known.yaml` (mounted at `/etc/opsbot/known.yaml`, re-read on every
report) lists acknowledged problems. A listed problem does not appear in the
report at all while its value stays at or below `max` and `until` has not
passed; when it gets worse or expires it is reported again, marked 已知问题恶化
or 已知问题已到期. `until` is required and at most 90 days ahead, so nothing
stays hidden forever. Keys: `smart:<serial>:<attribute>` and
`service:<name>:<verdict>`. Example: `deploy/dockge/known.yaml`.

A job-type service describes its expected work in a compose label; without
it, a service that is alive but idle looks normal:

```yaml
labels:
  doctor.expect: >-
    Syncs posts every 48 minutes ("recent sync completed"); idle lines are normal.
```

## Future

- [ ] Alert SDK for Go services (active reporting path)
- [ ] CF Worker heartbeat (pi offline detection)
