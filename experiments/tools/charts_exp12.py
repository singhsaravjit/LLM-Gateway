#!/usr/bin/env python3
"""Charts for Experiments 1 (caching) and 2 (coalescing) from the AWS runs.

    python3 experiments/tools/charts_exp12.py

Reads experiments/01-caching/results/aws_*/summary.json and
experiments/02-coalescing/results/aws_*_n200.json, writes:
    experiments/01-caching/results/aws_hit_rate_cost.png
    experiments/02-coalescing/results/aws_provider_calls.png
Same style as charts.py (validated categorical colors, direct labels).
"""
import json
import os

import matplotlib

matplotlib.use("Agg")
import matplotlib.pyplot as plt  # noqa: E402

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
BLUE, ORANGE, AQUA, GREY = "#257de0", "#f47230", "#00b894", "#9a9a9a"
TEXT, TEXT2, GRID = "#191919", "#666666", "#e7e7e7"
plt.rcParams.update({"font.size": 10, "axes.edgecolor": GRID, "axes.labelcolor": TEXT2,
                     "xtick.color": TEXT2, "ytick.color": TEXT2, "axes.titlecolor": TEXT})


def load(path):
    with open(os.path.join(ROOT, path)) as f:
        return json.load(f)


def exp1():
    runs = [  # (label, run folder, color)
        ("Off\n2 nodes", "aws_n2_cache_off", GREY),
        ("Per-node\n2 nodes", "aws_n2_memory_ttl300", ORANGE),
        ("Shared\n2 nodes", "aws_n2_redis_ttl300", BLUE),
        ("Per-node\n4 nodes", "aws_n4_memory_ttl300", ORANGE),
        ("Shared\n4 nodes", "aws_n4_redis_ttl300", BLUE),
        ("Shared 30 s\n2 nodes", "aws_n2_redis_ttl30", AQUA),
    ]
    s = [load(f"experiments/01-caching/results/{r}/summary.json") for _, r, _ in runs]
    fig, (a, b) = plt.subplots(1, 2, figsize=(10, 3.4))
    x = range(len(runs))
    labels = [l for l, _, _ in runs]
    colors = [c for _, _, c in runs]
    hits = [0 if r == "aws_n2_cache_off" else d["hit_rate"] * 100 for (_, r, _), d in zip(runs, s)]
    cost = [d["cost_per_1k_requests_usd"] for d in s]
    a.bar(x, hits, color=colors)
    for i, v in enumerate(hits):
        a.text(i, v + 1.5, "n/a" if runs[i][1] == "aws_n2_cache_off" else f"{v:.1f}%", ha="center", fontsize=9, color=TEXT)
    a.set_title("Cache hit rate", loc="left", fontweight="bold")
    a.set_ylim(0, 100)
    b.bar(x, cost, color=colors)
    for i, v in enumerate(cost):
        b.text(i, v + 0.006, f"${v:.3f}", ha="center", fontsize=9, color=TEXT)
    b.set_title("Cost per 1,000 requests (USD)", loc="left", fontweight="bold")
    b.set_ylim(0, max(cost) * 1.2)
    for ax in (a, b):
        ax.set_xticks(list(x), labels, fontsize=8)
        ax.grid(axis="y", color=GRID)
        ax.set_axisbelow(True)
        for sp in ("top", "right"):
            ax.spines[sp].set_visible(False)
    fig.suptitle("Exp 1 · Shared vs per-node cache, TTL 300 s unless marked (Locust, 20 users, 2 min per run) · AWS", x=0.01, ha="left",
                 fontweight="bold", color=TEXT)
    fig.tight_layout()
    out = os.path.join(ROOT, "experiments/01-caching/results/aws_hit_rate_cost.png")
    fig.savefig(out, dpi=160)
    print("wrote", os.path.relpath(out, ROOT))


def exp2():
    nodes = [1, 2, 4]
    modes = [("off", GREY, "o", "-"), ("local", ORANGE, "s", "--"), ("redis", BLUE, "^", "-")]
    fig, ax = plt.subplots(figsize=(6.2, 3.4))
    for mode, color, marker, ls in modes:
        calls = [load(f"experiments/02-coalescing/results/aws_{mode}_nodes{n}_n200.json")["provider_calls"] for n in nodes]
        ax.plot(nodes, calls, color=color, marker=marker, linestyle=ls, linewidth=2)
        ax.text(4.15, calls[-1], f"{mode}: {calls[-1]}", va="center", color=color, fontweight="bold")
    ax.set_yscale("log")
    ax.set_yticks([1, 2, 4, 10, 50, 200], ["1", "2", "4", "10", "50", "200"])
    ax.set_xticks(nodes)
    ax.set_xlim(0.8, 4.9)
    ax.set_xlabel("Gateway nodes")
    ax.set_ylabel("Provider calls (log scale)")
    ax.set_title("Exp 2 · Provider calls, 200 identical requests · AWS", loc="left", fontweight="bold", fontsize=10)
    ax.grid(color=GRID)
    for sp in ("top", "right"):
        ax.spines[sp].set_visible(False)
    fig.tight_layout()
    out = os.path.join(ROOT, "experiments/02-coalescing/results/aws_provider_calls.png")
    fig.savefig(out, dpi=160)
    print("wrote", os.path.relpath(out, ROOT))


if __name__ == "__main__":
    exp1()
    exp2()
