#!/usr/bin/env python3
"""Experiment 7: tables and charts from run.sh's CSVs.

    python3 experiments/07-scaling/analyze.py          # results/aws/
    python3 experiments/07-scaling/analyze.py --dry    # results/aws-dryrun/ (local check of the scripts)

Prints the RESULTS.md tables, writes partB_events.csv and the PNGs next to the data.
Chart style comes from experiments/tools/charts.py (imported, not changed).
"""
import csv
import datetime as dt
import gzip
import json
import os
import sys
from collections import defaultdict

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(HERE, "..", "tools"))
import charts  # noqa: E402  (sets the shared matplotlib style)
from charts import AQUA, BLUE, GRID, ORANGE, TEXT2, label_end, plt, save  # noqa: E402

D = os.path.join(HERE, "results", "aws-dryrun" if "--dry" in sys.argv else "aws")
WHERE = " · local dry run" if "--dry" in sys.argv else " · AWS"
BUCKET_S = 10


def read(name):
    with open(os.path.join(D, name)) as f:
        return list(csv.DictReader(f))


def config(name):
    with open(os.path.join(D, name)) as f:
        return dict(line.rstrip("\n").split("=", 1) for line in f if "=" in line)


def pct(values, q):
    if not values:
        return 0.0
    values = sorted(values)
    return values[int(q * (len(values) - 1))]


# ---------------------------------------------------------------- Part A
def part_a():
    steps, cap, cfg = read("partA_steps.csv"), read("partA_capacity.csv"), config("partA_config.txt")
    p99_max = float(cfg["p99_max_ms"])
    c1 = float(cap[0]["max_sustainable_rps"]) if cap and cap[0]["nodes"] == "1" else None
    print(f"\n## Part A: maximum sustainable throughput (errors <= {cfg['err_max_pct']}%, p99 <= {p99_max:.0f} ms, "
          f"{cfg['step_s']} s per step)\n")
    print("| Nodes | Max sustainable | Per node | vs N x 1 node | p50 | p99 | First failing step "
          "| Gateway CPU: average / busiest task | Redis CPU | Mock CPU |")
    print("|---|---|---|---|---|---|---|---|---|---|")
    for c in cap:
        n, best = int(c["nodes"]), float(c["max_sustainable_rps"])
        at = next((s for s in steps if s["nodes"] == c["nodes"] and float(s["offered_rps"]) == best), None)
        ok_rps = float(at["ok_rps"]) if at else 0
        eff = f"{100 * best / (n * c1):.0f}%" if c1 else "–"
        p = lambda k: f"{c[k]}%" if c.get(k) else "–"  # noqa: E731
        cpu = f"{p('cpu_gateway_avg')} / {p('cpu_gateway_busiest_task')} | {p('cpu_redis_max')} | {p('cpu_mock_max')}"
        never_failed = c["first_failing_rps"] in ("-", "")
        ge = "≥ " if never_failed else ""  # every step passed: the real maximum is higher
        print(f"| {n} | {ge}{best:.0f} rps ({ok_rps:.0f} ok/s) | {ge}{best / n:.0f} rps | {ge}{eff} | "
              f"{at['p50_ms'] if at else '–'} ms | {at['p99_ms'] if at else '–'} ms | "
              f"{'none' if never_failed else c['first_failing_rps'] + ' rps'} | {cpu} |")
    short = [s for s in steps if float(s["achieved_rps"]) < 0.95 * float(s["offered_rps"])]
    for s in short:  # the load generator itself could not keep up: that step measured the client, not the gateways
        print(f"WARNING: {s['nodes']} node(s) at {s['offered_rps']} rps: the load generator only sent "
              f"{s['achieved_rps']} rps")

    # Chart 1: throughput vs nodes, against perfect linear scaling
    fig, ax = plt.subplots(figsize=(5.2, 3.4))
    ns = [int(c["nodes"]) for c in cap]
    best = [float(c["max_sustainable_rps"]) for c in cap]
    if c1:
        ax.plot(ns, [n * c1 for n in ns], color=GRID, linestyle="--", linewidth=1.5, marker=None)
        label_end(ax, ns[-1], ns[-1] * c1, "perfectly linear")
    ax.plot(ns, best, color=BLUE, marker="o")
    for n, b in zip(ns, best):
        ax.annotate(f"{b:.0f}", (n, b), xytext=(0, -13), textcoords="offset points", ha="center", fontsize=8, color=TEXT2)
    label_end(ax, ns[-1], best[-1], "measured")
    ax.set_xticks(ns)
    ax.set_xlabel("gateway tasks")
    ax.set_ylabel("max sustainable requests/s")
    ax.set_title("Throughput vs gateway nodes" + WHERE)
    ax.set_ylim(bottom=0)
    save(fig, os.path.join(D, "scaling.png"))

    # Chart 2: p99 vs offered load, one line per node count
    fig, ax = plt.subplots(figsize=(5.6, 3.4))
    by_n = defaultdict(list)
    for s in steps:
        by_n[int(s["nodes"])].append((float(s["offered_rps"]), float(s["p99_ms"]), s["verdict"]))
    styles = ["-", "--", "-.", ":"]
    colors = [BLUE, ORANGE, AQUA, TEXT2]
    markers = ["o", "s", "^", "D"]
    for i, n in enumerate(sorted(by_n)):
        pts = sorted(by_n[n])
        x, y = [p[0] for p in pts], [p[1] for p in pts]
        ax.plot(x, y, color=colors[i % 4], linestyle=styles[i % 4], marker=markers[i % 4], markersize=4)
        label_end(ax, x[-1], y[-1], f"{n} node{'s' if n > 1 else ''}")
    ax.axhline(p99_max, color=GRID, linewidth=1)
    ax.annotate(f"p99 limit {p99_max:.0f} ms", (0, p99_max), xytext=(4, 4), textcoords="offset points",
                fontsize=8, color=TEXT2, xycoords=("axes fraction", "data"))
    ax.set_xlabel("offered load (requests/s)")
    ax.set_ylabel("p99 latency (ms, successful requests)")
    ax.set_yscale("log")
    ax.set_title("Tail latency as load rises" + WHERE)
    save(fig, os.path.join(D, "partA_p99.png"))


# ---------------------------------------------------------------- Part B
def first(rows, pred):
    return next((r for r in rows if pred(r)), None)


def part_b():
    cfg = config("partB_config.txt")
    up, down = int(cfg["step_up_at_s"]), int(cfg["step_down_at_s"])
    t0 = float(cfg["t0_epoch"])
    end = down + int(cfg["drop_s"])

    buckets = defaultdict(lambda: {"ok": 0, "err": 0, "lat": []})
    with gzip.open(os.path.join(D, "raw", "B-autoscaling.csv.gz"), "rt") as f:
        for r in csv.DictReader(f):
            b = buckets[int(r["start_ms"]) // 1000 // BUCKET_S * BUCKET_S]
            if r["status"] == "200":
                b["ok"] += 1
                b["lat"].append(float(r["latency_ms"]))
            else:
                b["err"] += 1
    ts = sorted(buckets)
    series = [(t, buckets[t]["ok"] / BUCKET_S, buckets[t]["err"] / BUCKET_S, pct(buckets[t]["lat"], 0.99)) for t in ts]

    tasks = [{k: (int(v) if v not in ("", None) else None) for k, v in r.items()} for r in read("partB_tasks.csv")]
    base = first(tasks, lambda r: r["t_s"] >= up - 15) or tasks[0]
    d0, r0, h0 = base["desired"], base["running"], base["healthy_targets"]

    def after(t, pred):
        r = first([x for x in tasks if x["t_s"] >= t], pred)
        return r["t_s"] - t if r else None

    peak = max((r["desired"] or 0) for r in tasks)
    ev = {
        "desired_up_s": after(up, lambda r: (r["desired"] or 0) > (d0 or 0)),
        "running_up_s": after(up, lambda r: (r["running"] or 0) > (r0 or 0)),
        "healthy_up_s": after(up, lambda r: (r["healthy_targets"] or 0) > (h0 or 0)),
        "desired_peak": peak,
        "desired_peak_s": after(up, lambda r: r["desired"] == peak),
        "desired_down_s": after(down, lambda r: r["desired"] is not None and r["desired"] < peak),
        "back_to_min_s": after(down, lambda r: r["desired"] == d0),
    }
    # First task actually stopped: running falls below what was running when the desired count
    # was first lowered (not below the peak: at the drop the late scale-out may still be starting).
    ev["running_down_s"] = None
    if ev["desired_down_s"] is not None:
        t_dec = down + ev["desired_down_s"]
        at_dec = first([x for x in tasks if x["t_s"] >= t_dec], lambda r: True)
        if at_dec and at_dec["running"] is not None:
            ev["running_down_s"] = after(t_dec, lambda r: r["running"] is not None and r["running"] < at_dec["running"])
            if ev["running_down_s"] is not None:
                ev["running_down_s"] += ev["desired_down_s"]
    # Recovered: first moment after the step-up from which 3 buckets in a row have < 1% errors.
    rec = None
    after_up = [s for s in series if s[0] >= up and s[0] < down]
    for i in range(len(after_up) - 2):
        if all(e <= 0.01 * (o + e) for _, o, e, _ in after_up[i:i + 3]):
            rec = after_up[i][0] - up
            break
    ev["errors_ok_again_s"] = rec
    window = [s for s in series if up <= s[0] < up + (rec if rec is not None else down - up)]
    ev["errors_in_transition"] = round(sum(e for _, _, e, _ in window) * BUCKET_S)
    sent_in_window = sum(o + e for _, o, e, _ in window) * BUCKET_S
    ev["errors_in_transition_pct"] = round(100 * ev["errors_in_transition"] / sent_in_window, 1) if sent_in_window else None
    # What the single overloaded task actually served before new tasks took traffic (goodput),
    # averaged over that window: requests are bucketed by when they were sent, so single
    # buckets swing between 0 (all timed out) and well above capacity (an old backlog finishing).
    before_new = [o for t, o, _, _ in series if up + 20 <= t < up + (ev["healthy_up_s"] or 0)]
    ev["ok_rps_overloaded_avg"] = round(sum(before_new) / len(before_new)) if before_new else None
    ev["worst_p99_in_transition_ms"] = round(max((p for *_, p in window), default=0))
    steady = [s for s in series if up + (rec or 0) + 60 <= s[0] < down]
    ev["p99_steady_high_ms"] = round(pct([p for *_, p in steady], 0.5)) if steady else None

    with open(os.path.join(D, "partB_events.csv"), "w") as f:
        w = csv.writer(f)
        w.writerow(["event", "value"])
        for k, v in ev.items():
            w.writerow([k, "" if v is None else v])

    print("\n## Part B: autoscaling\n")
    print(f"Load: {cfg['low_rps']} rps, then {cfg['high_rps']} rps at t = {up} s, back to {cfg['low_rps']} rps at "
          f"t = {down} s. Target {cfg['requests_per_target_per_min']} requests/min per task.\n")
    fmt = lambda v: "–" if v is None else f"{v} s"  # noqa: E731
    window_left = int(cfg["drop_s"])
    print("| Event | Time |\n|---|---|")
    print(f"| Desired count first raised | {fmt(ev['desired_up_s'])} after the load step |")
    print(f"| First new task running | {fmt(ev['running_up_s'])} after the load step |")
    print(f"| First new task serving traffic (healthy in the ALB) | {fmt(ev['healthy_up_s'])} after the load step |")
    print(f"| Errors back under 1% | {fmt(ev['errors_ok_again_s'])} after the load step |")
    print(f"| Desired count at its peak ({peak} tasks) | {fmt(ev['desired_peak_s'])} after the load step |")
    print(f"| Desired count first lowered | {fmt(ev['desired_down_s'])} after the load drop |")
    print(f"| First task stopped | {fmt(ev['running_down_s'])} after the load drop |")
    back = fmt(ev["back_to_min_s"]) + " after the load drop" if ev["back_to_min_s"] is not None else \
        f"not within the {window_left // 60} min after the drop"
    print(f"| Back to {d0} task(s) | {back} |")
    print(f"\nBefore new tasks took traffic, the one overloaded task served {ev['ok_rps_overloaded_avg']} ok "
          f"requests/s on average (its capacity at p99 <= 1 s is {cfg['c1_rps']} rps).")
    print(f"During the scale-out: {ev['errors_in_transition']} failed requests ({ev['errors_in_transition_pct']}% "
          f"of those sent), worst 10 s p99 {ev['worst_p99_in_transition_ms']} ms; once scaled, median 10 s p99 "
          f"{ev['p99_steady_high_ms']} ms.")

    act = os.path.join(D, "partB_activities.json")
    if os.path.exists(act):
        print("\nScaling activities (AWS), seconds after the run started:")
        for a in sorted(json.load(open(act)), key=lambda a: a["start"]):
            t = dt.datetime.fromisoformat(a["start"]).timestamp() - t0
            if t >= -60:
                print(f"  t = {t:6.0f} s  {a['status']:<12} {a['description']}")

    # Chart: throughput and errors (top), task counts (bottom)
    fig, (ax1, ax2) = plt.subplots(2, 1, figsize=(6.4, 4.6), sharex=True, gridspec_kw={"height_ratios": [3, 2]})
    # 30 s buckets for the picture: 10 s buckets (by send time) zig-zag between 0 and the offered
    # rate while requests time out in waves. The tables above keep the 10 s numbers.
    plot = defaultdict(lambda: [0.0, 0.0])
    for t, o, e, _ in series:
        plot[t // 30 * 30][0] += o * BUCKET_S / 30
        plot[t // 30 * 30][1] += e * BUCKET_S / 30
    x = sorted(plot)
    ok_s, err_s = [plot[t][0] for t in x], [plot[t][1] for t in x]
    ax1.step(x, ok_s, where="post", color=BLUE)
    ax1.step(x, err_s, where="post", color=ORANGE, linestyle="--")
    label_end(ax1, x[-1], ok_s[-1], "ok/s", dy=7)
    label_end(ax1, x[-1], err_s[-1], "errors/s", dy=-7)
    ax1.set_ylabel("requests/s")
    ax1.set_title("Autoscaling after a load step" + WHERE)
    tx = [r["t_s"] for r in tasks]
    for key, color, style in (("desired", TEXT2, ":"), ("running", BLUE, "-"), ("healthy_targets", AQUA, "--")):
        ax2.step(tx, [r[key] for r in tasks], where="post", color=color, linestyle=style)
        label_end(ax2, tx[-1], tasks[-1][key] or 0, key.replace("_targets", ""), dy={"desired": 7, "healthy_targets": -7}.get(key, 0))
    ax2.set_ylabel("gateway tasks")
    ax2.set_xlabel("seconds since start")
    ax2.set_ylim(bottom=0)
    for ax in (ax1, ax2):
        for t in (up, down):
            ax.axvline(t, color=GRID, linewidth=1)
        ax.set_xlim(0, end)
    top = ax1.get_ylim()[1]
    ax1.set_ylim(top=top * 1.12)  # room for the labels above the lines
    for t, text in ((up, f"load up to {cfg['high_rps']} rps"), (down, f"load down to {cfg['low_rps']} rps")):
        ax1.annotate(text, (t, top * 1.06), xytext=(3, 0), textcoords="offset points", fontsize=8, color=TEXT2,
                     va="center")
    save(fig, os.path.join(D, "partB_timeline.png"))


if __name__ == "__main__":
    if os.path.exists(os.path.join(D, "partA_capacity.csv")):
        part_a()
    if os.path.exists(os.path.join(D, "partB_config.txt")):
        part_b()
    _ = charts  # keep the import (style) explicit
