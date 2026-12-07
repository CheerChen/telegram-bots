#!/usr/bin/env python3
"""Draft lock files from probe-defaults.sh output: every live field that
differs from the blank server's default. Review before deploying.

    python3 draft-lock.py dump.json   # writes emby.lock.yaml, jellyfin.lock.yaml
"""
import json
import sys

# Not settings: empty-vs-missing noise, and plugin management (out of scope).
EXCLUDE = {"CachePath", "MetadataNetworkPath", "WanDdns", "UninstalledPlugins", "PluginRepositories"}


def j(v):
    return json.dumps(v, ensure_ascii=False)


def draft(app, df, pr):
    out = [
        f"# {app} settings lock: only fields that differ from {app} {df['version']} defaults.",
        "# Edit here, not in the UI: in enforce mode UI changes to these fields are reverted.",
        f"flavor: {app}", "url: http://localhost:8096", "mode: dry-run", "interval: 1h",
        "report:", "  url: http://192.168.0.110:8089/api/v1/events", f"  source: {app}-settings-lock",
        "system:",
    ]
    for k in sorted(pr["system"]):
        v = pr["system"][k]
        if k in EXCLUDE or (k not in df["system"] and v in ("", None, [])):
            continue
        if df["system"].get(k, "<absent>") != v:
            out.append(f"  {k}: {j(v)}")
    out.append("users:")
    dp = df["users"][0]["Policy"]  # the blank server's admin
    for u in pr["users"]:
        out.append(f"  {u['Name']}:")
        for k in sorted(u["Policy"]):
            if dp.get(k, "<absent>") != u["Policy"][k]:
                out.append(f"    {k}: {j(u['Policy'][k])}")
    out.append("tasks:")
    # Only tasks the blank server has: plugin tasks have no known default.
    for k in sorted(pr["tasks"]):
        if k in df["tasks"] and df["tasks"][k]["Triggers"] != pr["tasks"][k]["Triggers"]:
            out.append(f"  {k}: {j(pr['tasks'][k]['Triggers'])}  # {pr['tasks'][k]['Name']}")
    return "\n".join(out) + "\n"


def main():
    d = json.load(open(sys.argv[1]))
    for app in ("emby", "jellyfin"):
        with open(f"{app}.lock.yaml", "w") as f:
            f.write(draft(app, d[app]["default"], d[app]["prod"]))
        print(f"wrote {app}.lock.yaml")


if __name__ == "__main__":
    main()
