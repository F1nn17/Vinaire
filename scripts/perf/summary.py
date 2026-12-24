#!/usr/bin/env python3
"""Prints a markdown table from load-test reports: summary.py label=report.json ...

After the table, one line per report that holds log streams, terminals or an identity provider's sign-in, and the
live-update counters Vinaire scraped beside it (<report>.json -> <report>.metrics, <report>.churn)."""
import json
import sys

print("| run | people | requests/s | p50 ms | p95 ms | p99 ms | errors | non-2xx | sign-in p95 ms | websockets opened/dropped/events/resyncs | peak RSS MiB | CPU s |")
print("|---|---|---|---|---|---|---|---|---|---|---|---|")
for arg in sys.argv[1:]:
    label, path = arg.split("=", 1)
    with open(path, encoding="utf-8") as f:
        r = json.load(f)
    ws = r.get("websockets")
    ws = f'{ws["opened"]}/{ws["closedByServer"]}/{ws["events"]}/{ws.get("resyncs", 0)}' if ws else "-"
    srv = {}
    try:
        with open(path + ".server", encoding="utf-8") as f:
            srv = dict(line.split("=", 1) for line in f.read().split())
    except OSError:
        pass
    login = r.get("login") or {}
    print(f'| {label} | {r["users"]} | {r["requestsPerSecond"]:.0f} | {r["p50ms"]:.0f} | {r["p95ms"]:.0f} | {r["p99ms"]:.0f} | '
          f'{r["errors"]} | {r["non2xx"]} | {login.get("p95ms", 0):.0f} | {ws} | {srv.get("rss_mib", "-")} | {srv.get("cpu_s", "-")} |')

for arg in sys.argv[1:]:
    label, path = arg.split("=", 1)
    with open(path, encoding="utf-8") as f:
        r = json.load(f)
    lines = []
    if r.get("logs"):
        l = r["logs"]
        lines.append(f'logs: {l["opened"]}/{l["wanted"]} opened, {l["closedByServer"]} closed by the server, {l["lines"]} lines, {l["errorLines"]} errors, first line p50 {l["firstLine"]["p50ms"]:.0f} ms p95 {l["firstLine"]["p95ms"]:.0f} ms')
    if r.get("exec"):
        e = r["exec"]
        lines.append(f'exec: {e["opened"]}/{e["wanted"]} opened, {e["closedByServer"]} closed by the server, {e["commands"]} commands answered, {e["failed"]} unanswered, answer p50 {e["answer"]["p50ms"]:.0f} ms p95 {e["answer"]["p95ms"]:.0f} ms')
    if r.get("oidc"):
        o = r["oidc"]
        lines.append("oidc sign-in p50/p95 ms: " + ", ".join(f'{n} {o[k]["p50ms"]:.0f}/{o[k]["p95ms"]:.0f}' for n, k in
                     (("vinaire login", "vinaireLogin"), ("provider", "provider"), ("vinaire callback", "vinaireCallback"))))
    if r.get("websockets") and r["websockets"].get("eventsByKind"):
        lines.append("events received by kind: " + json.dumps(r["websockets"]["eventsByKind"], sort_keys=True))
    stem = path[: -len(".json")]
    try:
        with open(stem + ".metrics", encoding="utf-8") as f:
            lines += ["server: " + x.strip() for x in f if x.startswith(("vinaire_stream_events_total{", "vinaire_stream_clients "))]
    except OSError:
        pass
    try:
        with open(stem + ".churn", encoding="utf-8") as f:
            words = f.read().split()
        lines.append(f'churn: {words.count("ok")} restarts accepted, {words.count("failed")} failed')
    except OSError:
        pass
    if lines:
        print(f"\n{label}:")
        print("\n".join("- " + x for x in lines))
