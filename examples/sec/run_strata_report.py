"""Fast stratified evaluator (hard 4.02+1.03 vs 3.01-only) for examples/sec.

Evaluates 4 queues across sec-2023h2-dev, sec-2024h2-holdout, sec-2025h2-holdout,
and the pooled 2024+2025 holdout (N=1,600) with exact one-sided hypergeometric p-values:
  1. naive_insider_net_sell (same-budget baseline)
  2. exp_a_unpolarized_wake (exact sliding-window unpolarized hub+state wake)
  3. exp_b_polarity_v4_wake (exact 90d sliding-window dual-source adverse convergence)
  4. exp_b_corp_distress_held (corporate statutory distress held queue: NT/4.01/2.04/1.02/10-K/Q-A)
"""
from __future__ import annotations

import csv
import hashlib
import json
from collections import defaultdict
from pathlib import Path

from baselines import run_naive_insider_net_sell
from engine import read
from grade import grade_sec_strata, load_active_issuers, pool_strata_counts
from schema import ROOT

SLICES = [
    ("sec-2023h2-dev", "erya-sec-2023h2-dev-v1"),
    ("sec-2024h2-holdout", "erya-sec-2024h2-holdout-v1"),
    ("sec-2025h2-holdout", "erya-sec-2025h2-holdout-v1"),
]

CORP_DISTRESS_STATES = {
    "NT_10K",
    "NT_10Q",
    "Item_4_01",
    "Item_2_04",
    "Item_1_02",
    "Form_10KA",
    "Form_10QA",
}
ALL_ADVERSE_STATES = CORP_DISTRESS_STATES | {"Late_Form4", "SC_13D_A"}


def _val_id(salt: str, state_name: str) -> str:
    return "n:" + hashlib.sha256(f"{salt}:val:{state_name}".encode("utf-8")).hexdigest()[:8]


def load_gold_strata(path: Path) -> dict[str, dict]:
    out = {}
    with open(path, encoding="utf-8-sig", newline="") as f:
        for r in csv.DictReader(f):
            out[r["entity_id"]] = dict(
                stratum=r["stratum"],
                hard_deadline=int(r["hard_deadline"]) if r["hard_deadline"] else None,
                soft_301_deadline=int(r["soft_301_deadline"]) if r["soft_301_deadline"] else None,
                any_deadline=int(r["any_deadline"]),
                all_types=r["all_types"],
            )
    return out


def extract_exp_b_alerts(rows: list[dict], salt: str, eval_start: int, w_sal: int):
    """Exact sliding-window dual-source adverse wake + corporate-distress held pool."""
    adv_ids = {_val_id(salt, s) for s in ALL_ADVERSE_STATES}
    corp_ids = {_val_id(salt, s) for s in CORP_DISTRESS_STATES}

    doc_at: dict[str, str] = {}
    for r in rows:
        if r["op"] == "edge" and r["r"] == "at":
            doc_at[r["x"]] = r["y"]

    # Collect (t, source, val_id) per issuer for adverse events
    iss_events: dict[str, list[tuple[int, str, str]]] = defaultdict(list)
    first_corp_held: dict[str, int] = {}
    for r in rows:
        if r["op"] == "edge" and r["r"] == "state" and r["y"] in adv_ids:
            iss = doc_at.get(r["x"])
            if not iss:
                continue
            t = r["k"]
            src = r["source"]
            iss_events[iss].append((t, src, r["y"]))
            if t >= eval_start and r["y"] in corp_ids and iss not in first_corp_held:
                first_corp_held[iss] = t

    # Dual-source wake: >= 2 disjoint sources within w_sal, evaluated at ticks >= eval_start
    first_dual_wake: dict[str, int] = {}
    for iss, evs in iss_events.items():
        evs.sort(key=lambda x: x[0])
        for i, (t2, s2, _v2) in enumerate(evs):
            if t2 < eval_start:
                continue
            # Check if any earlier/coincident event from a disjoint source is within [t2 - w_sal + 1, t2]
            if any(s1 != s2 and (t2 - t1) < w_sal for t1, s1, _v1 in evs[:i]):
                first_dual_wake[iss] = t2
                break
    return first_dual_wake, first_corp_held


def main():
    per_slice = {}
    for case_name, salt in SLICES:
        case_dir = ROOT / "cases" / case_name
        rows = read(case_dir / "tx_stream.csv")
        meta = json.loads((case_dir / "case_meta.json").read_text(encoding="utf8"))
        eval_start = int(meta["baseline_end"])
        w = min(int(meta["window_hours"]), eval_start // 4)
        w_sal = 2 * w

        all_issuers = load_active_issuers(case_dir / "entities.csv", rows, eval_start)
        gold = load_gold_strata(case_dir / "sealed-gold-strata.csv")

        dual_wake, corp_held = extract_exp_b_alerts(rows, salt, eval_start, w_sal)

        # Same-budget naive insider baseline
        budget = max(1, len(dual_wake))
        tr_naive = run_naive_insider_net_sell(rows, eval_start=eval_start, budget=budget)
        naive_alerts: dict[str, int] = {}
        for step in tr_naive:
            for wk in step["wake"]:
                for iss in wk["issuers"]:
                    naive_alerts.setdefault(iss, step["known"])

        per_slice[case_name] = {
            "naive_insider_net_sell": grade_sec_strata(all_issuers, naive_alerts, gold),
            "exp_b_polarity_v4_wake": grade_sec_strata(all_issuers, dual_wake, gold),
            "exp_b_corp_distress_held": grade_sec_strata(all_issuers, corp_held, gold),
        }

    # Pool 2024 + 2025 holdouts (N = 1,600)
    pooled = {}
    for method in ("naive_insider_net_sell", "exp_b_polarity_v4_wake", "exp_b_corp_distress_held"):
        pooled[method] = {}
        for stratum in ("all_blowups", "hard_402_103", "hard_402_restatement", "hard_103_bankruptcy", "delisting_301_only"):
            pooled[method][stratum] = pool_strata_counts(
                [per_slice["sec-2024h2-holdout"][method][stratum], per_slice["sec-2025h2-holdout"][method][stratum]]
            )

    summary = {"per_slice": per_slice, "holdout_2024_2025_pooled": pooled}
    print(json.dumps(summary, ensure_ascii=False, indent=2))


if __name__ == "__main__":
    main()
