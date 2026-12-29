"""Baseline competitors for 5-way comparison in examples/sec.

1. `raw_bipartite_shared_hub`: unpruned 2-hop common-neighbor graph query across
   all shared shareholders / directors / agents (without `private_hub` supernode
   pruning), illustrating mega-institution (BlackRock/Vanguard) false-alarm blowup.
2. `naive_insider_net_sell`: same-budget prefix-only single-dimension insider
   selling + NT/8-K filing count baseline.
"""
from __future__ import annotations

import time
from collections import Counter, defaultdict


def run_raw_bipartite_shared_hub(
    rows: list[dict],
    eval_start: int,
    budget: int | None = None,
) -> tuple[list[dict], dict]:
    """Unpruned 2-hop shared-hub alerting (no mega-institution supernode pruning)."""
    t0 = time.perf_counter()
    kinds: dict[str, set[str]] = defaultdict(set)
    hub_issuers: dict[str, set[str]] = defaultdict(set)
    issuer_hubs: dict[str, set[str]] = defaultdict(set)
    filing_issuer: dict[str, str] = {}
    filing_sender: dict[str, str] = {}
    issuer_first_eval: dict[str, int] = {}

    for r in rows:
        if r["op"] == "kind":
            kinds[r["x"]].add(r["y"])
        elif r["op"] == "edge":
            x, rel, y = r["x"], r["r"], r["y"]
            if rel == "at" and kinds[x] == {"filing"} and kinds[y] == {"issuer"}:
                filing_issuer[x] = y
                if r["k"] >= eval_start and y not in issuer_first_eval:
                    issuer_first_eval[y] = r["k"]
                if x in filing_sender:
                    sender = filing_sender[x]
                    if sender != y:
                        hub_issuers[sender].add(y)
                        issuer_hubs[y].add(sender)
            elif rel == "sends" and kinds[y] == {"filing"}:
                filing_sender[y] = x
                if y in filing_issuer and x != filing_issuer[y]:
                    iss = filing_issuer[y]
                    hub_issuers[x].add(iss)
                    issuer_hubs[iss].add(x)
            elif rel in ("part_of", "member_of") and kinds[y] == {"issuer"}:
                hub_issuers[x].add(y)
                issuer_hubs[y].add(x)
            elif rel in ("uses", "at") and kinds[x] == {"issuer"}:
                hub_issuers[y].add(x)
                issuer_hubs[x].add(y)

    total_raw_pairs = sum(len(s) * (len(s) - 1) // 2 for s in hub_issuers.values())

    scored: list[tuple[int, int, str]] = []
    for iss, t_first in issuer_first_eval.items():
        # Unpruned: any issuer sharing >= 1 hub with another issuer gets flagged
        shared_peers: set[str] = set()
        for h in issuer_hubs.get(iss, ()):
            if len(hub_issuers[h]) >= 2:
                shared_peers.update(hub_issuers[h])
        shared_peers.discard(iss)
        if shared_peers:
            scored.append((len(shared_peers), t_first, iss))

    scored.sort(key=lambda item: (-item[0], item[1], item[2]))
    if budget is not None and budget > 0:
        scored = scored[:budget]

    trace = [
        dict(
            known=t_first,
            held=[],
            held_issuers=[],
            wake=[dict(path="raw_bipartite_shared_hub", anchors=(iss,), issuers=[iss], score=deg)],
        )
        for deg, t_first, iss in scored
    ]
    took_ms = round((time.perf_counter() - t0) * 1000.0, 2)
    return trace, dict(
        unpruned_common_neighbor_pairs=total_raw_pairs,
        flagged_issuers=len(scored),
        eval_ms=took_ms,
    )


def run_naive_insider_net_sell(
    rows: list[dict],
    eval_start: int,
    budget: int,
) -> list[dict]:
    """Same-budget prefix-only single-dimension insider + filing count baseline."""
    kinds: dict[str, set[str]] = defaultdict(set)
    filing_issuer: dict[str, str] = {}
    issuer_insider_filings: Counter[str] = Counter()
    issuer_corp_filings: Counter[str] = Counter()
    issuer_first_eval: dict[str, int] = {}

    for r in rows:
        if r["op"] == "kind":
            kinds[r["x"]].add(r["y"])
        elif r["op"] == "edge":
            x, rel, y = r["x"], r["r"], r["y"]
            if rel == "at" and kinds[x] == {"filing"} and kinds[y] == {"issuer"}:
                filing_issuer[x] = y
                if r["k"] >= eval_start:
                    if y not in issuer_first_eval:
                        issuer_first_eval[y] = r["k"]
                    if r["source"] == "src_section16_insider":
                        issuer_insider_filings[y] += 1
                    elif r["source"] == "src_corporate_8k_nt":
                        issuer_corp_filings[y] += 1

    scored: list[tuple[float, int, str]] = []
    for iss, t_first in issuer_first_eval.items():
        score = issuer_insider_filings[iss] + 2.0 * issuer_corp_filings[iss]
        if score > 0:
            scored.append((score, t_first, iss))

    scored.sort(key=lambda item: (-item[0], item[1], item[2]))
    chosen = scored[: max(1, budget)] if budget > 0 else []
    return [
        dict(
            known=t_first,
            held=[],
            held_issuers=[],
            wake=[dict(path="naive_insider_net_sell", anchors=(iss,), issuers=[iss], score=round(sc, 2))],
        )
        for sc, t_first, iss in chosen
    ]
