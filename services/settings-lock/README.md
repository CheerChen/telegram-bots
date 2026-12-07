# settings-lock

Keeps the custom settings of the Pi's Emby and Jellyfin servers pinned. A
sidecar in each media server's stack compares the fields in a lock file with
the live ones every hour and, in enforce mode, writes them back. What it did
goes to opsbot and shows up in the daily report.

## Why

Both servers follow floating image tags (`:beta`, `:latest`), so every
recreate can pull a new version, and an upgrade or recreate can reset
settings: recreating Emby resets its scheduled-task triggers. The settings
were tightened by hand (UPnP, auto update, remote control, transcoding,
Live TV, unneeded scheduled tasks off). Before settings-lock, two audit
scripts in the Pi's home directory checked a handful of these fields once a
day and fixed nothing.

## How it works

1. The lock lists only the fields that differ from the server's defaults
   (see "Building a lock"). Fields not listed are never touched.
2. Each pass reads `/System/Configuration`, the locked users' policies and
   the locked scheduled tasks, and compares the locked fields as canonical
   JSON.
3. In enforce mode it writes each changed object back whole (the API
   replaces whole objects), with only the locked fields replaced, then
   re-reads. Up to 3 attempts; whatever still differs is `apply_failed`.
4. A locked field missing from the live object is written too: Emby leaves
   null fields out, so a blank server has no `ServerName`. If it is still
   missing after the write, the server version does not have it:
   `unknown_field`, and later passes skip it.
5. A pass runs at start and then every `interval`. If the server does not
   answer for 10 minutes the sidecar reports `unreachable` and exits: after
   a server restart the shared network namespace is gone, and only a restart
   of the sidecar joins the new one.

In the UI, the locked fields are effectively read-only in enforce mode:
change them in the lock file.

## Events

Source `<flavor>-settings-lock`, fingerprint `<source>:<event_id>`. A firing
condition is sent on every pass; `resolved` is sent once per event id when
the sidecar starts, then only when a condition clears.

| event_id | severity | firing when |
|---|---|---|
| `drift` | warning | locked fields differed (dry-run: would change; enforce: corrected) |
| `apply_failed` | error | fields still differ after enforce |
| `unknown_field` | error | a locked field, user or task does not exist on this server |
| `api_error` | error | an API read failed (e.g. revoked token) |
| `unreachable` | error | no answer from the server for 10 minutes |

## Building a lock

Defaults come from a blank server, not from documentation: a throwaway
container from the production image id, config on tmpfs.

```bash
# On the Pi; tokens are the production API keys.
EMBY_TOKEN=… JF_TOKEN=… bash tools/probe-defaults.sh > dump.json
python3 tools/draft-lock.py dump.json   # emby.lock.yaml, jellyfin.lock.yaml
```

`draft-lock.py` skips empty-vs-missing noise and plugin management
(`UninstalledPlugins`, `PluginRepositories`), and only locks scheduled tasks
the blank server has (plugin tasks have no known default). Review the draft,
then check it with a dry run against production: `0 drift` means the lock
matches what is live.

```bash
docker run --rm --network container:emby -e MEDIA_TOKEN=… \
  -v ./settings-lock.yaml:/etc/settings-lock/lock.yaml:ro \
  192.168.0.110:5000/settings-lock:<sha> -once
```

## Deploy

Built on the Mac (linux/arm64), pushed to the Pi's registry:

```bash
make release-sha    # pushes 192.168.0.110:5000/settings-lock:<sha> and :latest
```

Per media server stack on the Pi (`/opt/stacks/embyserver_arm64v8`,
`/opt/stacks/jellyfin`): add the service from
[deploy/compose.snippet.yaml](deploy/compose.snippet.yaml), put the lock in
`settings-lock.yaml` (format: [deploy/settings-lock.yaml](deploy/settings-lock.yaml))
and `SETTINGS_LOCK_TOKEN` in `.env`, then `docker compose up -d settings-lock`.
Start with `mode: dry-run`; switch to `enforce` once the daily reports show
no unexpected drift.
