#!/usr/bin/env python3
"""Prints a markdown table from load-test reports: summary.py label=report.json ..."""
import json
import sys

print("| run | people | requests/s | p50 ms | p95 ms | p99 ms | errors | non-2xx | sign-in p95 ms | websockets opened/dropped/events | peak RSS MiB | CPU s |")
print("|---|---|---|---|---|---|---|---|---|---|---|---|")
for arg in sys.argv[1:]:
    label, path = arg.split("=", 1)
    with open(path, encoding="utf-8") as f:
        r = json.load(f)
    ws = r.get("websockets")
    ws = f'{ws["opened"]}/{ws["closedByServer"]}/{ws["events"]}' if ws else "-"
    srv = {}
    try:
        with open(path + ".server", encoding="utf-8") as f:
            srv = dict(line.split("=", 1) for line in f.read().split())
    except OSError:
        pass
    login = r.get("login") or {}
    print(f'| {label} | {r["users"]} | {r["requestsPerSecond"]:.0f} | {r["p50ms"]:.0f} | {r["p95ms"]:.0f} | {r["p99ms"]:.0f} | '
          f'{r["errors"]} | {r["non2xx"]} | {login.get("p95ms", 0):.0f} | {ws} | {srv.get("rss_mib", "-")} | {srv.get("cpu_s", "-")} |')
