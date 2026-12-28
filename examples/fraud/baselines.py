"""Baseline competitors for 5-way comparison in examples/fraud.

1. `aliyun_gdb_raw_jaccard`: reproduces Alibaba Cloud GDB tutorial §6.0
   unpruned common-neighbor / Jaccard similarity across ALL shared attributes
   (including public supernodes like country 87.0, zip 315.0, ProductCD W, gmail).
2. `naive_amount_velocity`: same-budget prefix-only amount-tier + velocity
   threshold baseline.
"""
from __future__ import annotations

import time
from collections import Counter, defaultdict


def run_aliyun_gdb_raw_jaccard(
    rows: list[dict],
    eval_start: int,
    budget: int | None = None,
    jaccard_min: float = 0.35,
) -> tuple[list[dict], dict]:
    """Unpruned common-neighbor Jaccard similarity on raw attribute graph."""
    t0 = time.perf_counter()
    kinds: dict[str, set[str]] = defaultdict(set)
    acct_attrs: dict[str, set[str]] = defaultdict(set)
    attr_accts: dict[str, set[str]] = defaultdict(set)
    tx_to_acct: dict[str, str] = {}
    tx_time: dict[str, int] = {}
    eval_txs: list[tuple[int, str, str]] = []

    for r in rows:
        if r["op"] == "kind":
            kinds[r["x"]].add(r["y"])
        elif r["op"] == "edge":
            x, rel, y = r["x"], r["r"], r["y"]
            if rel == "sends" and kinds[y] == {"tx"}:
                tx_to_acct[y] = x
                tx_time[y] = r["k"]
                if r["k"] >= eval_start:
                    eval_txs.append((r["k"], y, x))
            elif rel in ("at", "uses") and kinds[x] == {"account"}:
                acct_attrs[x].add(y)
                attr_accts[y].add(x)
            elif rel in ("part_of", "depends_on", "receives") and x in tx_to_acct:
                a = tx_to_acct[x]
                acct_attrs[a].add(y)
                attr_accts[y].add(a)

    # Count unpruned neighbor-pair blowup (exact work Alibaba GDB §6.0 pays without supernode pruning)
    total_raw_pairs = sum(len(s) * (len(s) - 1) // 2 for s in attr_accts.values())

    # Score each eval tx by max Jaccard of its account against any other account sharing >= 2 attributes
    scored: list[tuple[float, int, str, str]] = []
    acct_max_j: dict[str, float] = {}
    for t, tx, acct in eval_txs:
        if acct not in acct_max_j:
            a_set = acct_attrs.get(acct, set())
            best = 0.0
            if len(a_set) >= 2:
                overlap_cnt: Counter[str] = Counter()
                for attr in a_set:
                    for peer in attr_accts.get(attr, ()):
                        if peer != acct:
                            overlap_cnt[peer] += 1
                for peer, inter in overlap_cnt.items():
                    if inter >= 2:
                        union = len(a_set) + len(acct_attrs[peer]) - inter
                        j = inter / union if union else 0.0
                        if j > best:
                            best = j
            acct_max_j[acct] = best
        if acct_max_j[acct] >= jaccard_min:
            scored.append((acct_max_j[acct], t, tx, acct))

    scored.sort(key=lambda item: (-item[0], item[1], item[2]))
    if budget is not None and budget > 0:
        scored = scored[:budget]

    trace = [
        dict(
            known=t,
            held=[],
            wake=[dict(path="raw_jaccard", anchors=(acct,), txs=[tx], accounts=[acct], score=round(sc, 4))],
        )
        for sc, t, tx, acct in scored
    ]
    took_ms = round((time.perf_counter() - t0) * 1000.0, 2)
    return trace, dict(
        unpruned_common_neighbor_pairs=total_raw_pairs,
        flagged_txs=len(scored),
        eval_ms=took_ms,
    )


def run_naive_amount_velocity(
    rows: list[dict],
    eval_start: int,
    budget: int,
) -> list[dict]:
    """Prefix-only naive baseline: ranks eval txs by account velocity + rare/high state."""
    kinds: dict[str, set[str]] = defaultdict(set)
    acct_counts: Counter[str] = Counter()
    state_counts: Counter[str] = Counter()
    tx_states: dict[str, set[str]] = defaultdict(set)
    eval_txs: list[tuple[int, str, str]] = []

    for r in rows:
        if r["op"] == "kind":
            kinds[r["x"]].add(r["y"])
        elif r["op"] == "edge":
            x, rel, y = r["x"], r["r"], r["y"]
            if rel == "sends" and kinds[y] == {"tx"}:
                acct_counts[x] += 1
                if r["k"] >= eval_start:
                    eval_txs.append((r["k"], y, x))
            elif rel == "state" and kinds[x] == {"tx"} and r["source"] == "src_payment_switch":
                tx_states[x].add(y)
                if r["k"] < eval_start:
                    state_counts[y] += 1

    # Score = account velocity + inverse state frequency (higher = rarer amount/state + higher velocity)
    scored = []
    for t, tx, acct in eval_txs:
        min_st = min((state_counts[s] for s in tx_states.get(tx, ())), default=999999)
        rarity_bonus = 1000.0 / (min_st + 1.0)
        score = acct_counts[acct] + rarity_bonus
        scored.append((score, t, tx, acct))

    scored.sort(key=lambda item: (-item[0], item[1], item[2]))
    chosen = scored[: max(0, budget)]
    return [
        dict(
            known=t,
            held=[],
            wake=[dict(path="naive_velocity", anchors=(acct,), txs=[tx], accounts=[acct], score=round(sc, 3))],
        )
        for sc, t, tx, acct in chosen
    ]
