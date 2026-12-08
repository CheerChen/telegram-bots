# opsbot Event Schema Specification

## Overview

All alert sources (services reporting over HTTP) must produce events
conforming to this unified schema. The alert center **never interprets service
semantics** — it relies on `source` and `fingerprint` provided by the origin
for aggregation and suppression.

## Schema

```jsonc
{
  "source": "konakore-worker",          // required: service identifier
  "event_id": "cf_clearance_expired",   // required: event type
  "severity": "error",                  // required: info | warning | error | critical
  "fingerprint": "konakore:cf_clearance:konachan.com",  // required: aggregation key
  "status": "firing",                   // required: firing | resolved
  "message": "konachan.com status 403, cf_clearance may be expired",  // required
  "context": {                          // optional: free-form metadata
    "task": "range-backfill",
    "url": "konachan.com/post.json"
  },
  "timestamp": "2026-08-29T07:15:46Z"   // required: RFC3339
}
```

## Field Details

### `source` (required)
Service identifier. Examples: `konakore-worker`, `ehstash-scraper`, `bark-server`.

### `event_id` (required)
Event type within the source. Examples: `cf_clearance_expired`, `db_connection_lost`.

### `severity` (required)
One of: `info`, `warning`, `error`, `critical`.
Maps to bark sound and interruption level, and Slack attachment color.

### `fingerprint` (required)
**The aggregation key. This is the most important field.**

The source must compute this so that repeated instances of the *same logical
fault* share the same fingerprint. The center uses it to:
- Group events for suppression
- Track firing → resolved state transitions
- Count backoff iterations

Convention: `source:category:identifier`
Example: `konakore:cf_clearance:konachan.com`

If the source cannot determine a stable fingerprint, it should hash the
stable parts of the error, for example:
`source + event_id + sha1(error_message[:80])`

### `status` (required)
- `firing` — the problem is active
- `resolved` — the problem has cleared

The source **must** send a `resolved` event when a previously-firing condition
clears. Without this, the center cannot send recovery notifications.

### `message` (required)
Human-readable summary. Shown in bark title/body and Slack attachment text.

### `context` (optional)
Free-form JSON object. Stored and returned by `GET /api/v1/history`.
Use for debugging: task names, URLs, error codes, stack traces, etc.

### `timestamp` (required)
RFC3339 timestamp of when the event occurred (not when it was received).
If omitted in the HTTP request, the center defaults to current UTC time.

## Ingestion

```
POST /api/v1/events
Content-Type: application/json

{ ... event ... }
```

Response: `202 Accepted`
```json
{ "pushed": true, "fingerprint": "..." }
```

`pushed: false` means the event was stored but suppressed (within backoff window).

## Suppression Behavior

For events with the same fingerprint:

| Event # | Delay before next push |
|---------|----------------------|
| 1st firing | immediate |
| 2nd | 5 min |
| 3rd | 15 min |
| 4th | 30 min |
| 5th+ | 60 min (cap) |

A `resolved` event is **always** pushed immediately (if a prior firing exists),
then the state is cleared. The next firing starts backoff from scratch.

## Browsing

- `GET /healthz` — `{status, last_collect, last_report, firing}`; 503 with `status: stale` when no collection window finished in two `COLLECT_INTERVAL`s
- `GET /api/v1/firing` — JSON list of currently firing alerts
- `GET /api/v1/history?source=&severity=&fingerprint=&limit=&offset=` — JSON paginated event history
