"""Experiment B: Statutory Adverse-Polarity Ingestion Study for examples/sec.

Tests the EXACT same frozen, zero-SEC-literal `rules_v4.mg` (49 pure-topology
rules) when the Speed-1 ingestion sensor separates statutory adverse disclosures
(delinquencies, defaults, auditor exits, NT delays, financial amendments, 13D/A)
from neutral/prosperity events (routine 13F holdings, high-dollar open-market
stock sales by thriving-company executives, routine 8-K Item 8.01/5.02).

ZERO hindsight: polarity is defined strictly by SEC statutory definitions,
frozen BEFORE evaluating any holdout slice, and uses ZERO SEC-specific Mangle rules.
"""
from __future__ import annotations

import hashlib
import json
from collections import Counter, defaultdict
from itertools import groupby
from pathlib import Path

from engine import PROGRAM_V4, adjudicate, evaluate, features, read, resolve_mentions, route
from grade import grade_trace
from schema import ROOT

SLICES = [
    ("sec-2023h2-dev", "erya-sec-2023h2-dev-v1"),
    ("sec-2024h2-holdout", "erya-sec-2024h2-holdout-v1"),
    ("sec-2025h2-holdout", "erya-sec-2025h2-holdout-v1"),
]

# Pure statutory adverse disclosures (zero data-mining, zero holdout peeking)
ADVERSE_STATUTORY_STATES = {
    "NT_10K",
    "NT_10Q",
    "Item_4_01",
    "Item_2_04",
    "Item_1_02",
    "Form_10KA",
    "Form_10QA",
    "Late_Form4",
    "SC_13D_A",
}


def _val_id(salt: str, state_name: str) -> str:
    return "n:" + hashlib.sha256(f"{salt}:val:{state_name}".encode("utf-8")).hexdigest()[:8]


def apply_statutory_polarity(rows: list[dict], salt: str) -> list[dict]:
    """Collapse neutral/prosperity state values into a single ROUTINE state node per source."""
    adverse_ids = {_val_id(salt, s) for s in ADVERSE_STATUTORY_STATES}
    routine_id = _val_id(salt, "Routine_Neutral")
    out = []
    seen_routine = False
    for r in rows:
        d = dict(r)
        if d["op"] == "edge" and d["r"] == "state":
            if d["y"] not in adverse_ids:
                d["y"] = routine_id
                d["fact"] = ("edge", ("e:" + d["id"], d["x"], "state", routine_id))
                if not seen_routine:
                    seen_routine = True
        out.append(d)
    # Register routine_id kind at t=0
    kind_row = {
        "id": "s_routine_kind",
        "known": "0",
        "at": "0",
        "end": "0",
        "source": "src_corporate_8k_nt",
        "op": "kind",
        "x": routine_id,
        "r": "",
        "y": "value",
        "ref": "",
        "k": 0,
        "a": 0,
        "b": 0,
        "fact": ("kind", (routine_id, "value")),
    }
    return [kind_row] + out


def run_slice_polarity(case_name: str, salt: str) -> dict:
    case_dir = ROOT / "cases" / case_name
    raw_rows = read(case_dir / "tx_stream.csv")
    rows = apply_statutory_polarity(raw_rows, salt)
    meta = json.loads((case_dir / "case_meta.json").read_text(encoding="utf8"))
    eval_start = int(meta["baseline_end"])
    w = min(int(meta["window_hours"]), eval_start // 4)
    w_sal = 2 * w

    # Run per-source rarity + frozen rules_v4.mg (strict: no hub_anomaly volume bursts)
    tr_dual = []
    prev_anc: set[tuple[str, ...]] = set()
    prev_iss: set[str] = set()

    # Fast exact streaming evaluation across eval ticks
    prefix: list[dict] = []
    grouped = [(t, list(g)) for t, g in groupby(rows, key=lambda d: d["k"])]
    for idx, (t, batch) in enumerate(grouped):
        prefix.extend(batch)
        if idx < len(grouped) - 1 and not any(r["op"] == "tick" for r in batch):
            continue
        if t < eval_start:
            continue
        can, _, _ = resolve_mentions(prefix)
        base, disp = adjudicate(prefix, can)
        feat, cov = features(t, prefix, base, disp, w=w, w_sal=w_sal)

        # Remove hub_anomaly / volume-only high_in noise in strict polarity mode
        # (dying companies go quiet; booming healthy companies trigger high_in)
        feat_clean = {k: v for k, v in feat.items() if k[0] not in ("high_in", "high_out")}
        db, _ = evaluate({**base, **feat_clean}, program=PROGRAM_V4)
        picks, held, held_issuers = route(db, base, prefix, {}, cov, strict_no_twin=True)
        keys = set(picks)
        wakes = []
        for ka in sorted(keys):
            pk = picks[ka]
            ni = sorted(set(pk["issuers"]) - prev_iss)
            if ka not in prev_anc:
                wakes.append(pk)
                prev_iss.update(pk["issuers"])
            elif ni:
                wakes.append(dict(pk, issuers=ni, insiders=[], institutions=[], filings=[], incremental=True))
                prev_iss.update(ni)
        tr_dual.append(dict(known=t, held=held, held_issuers=held_issuers, wake=wakes))
        prev_anc = keys

    g_dual = grade_trace(tr_dual, case_dir / "sealed-gold.csv", case_dir / "entities.csv", raw_rows, eval_start=eval_start)
    return {
        "case": case_name,
        "statutory_polarity_v4_strict": g_dual,
    }


def main():
    import sys
    wanted = set(sys.argv[1:])
    results = {}
    for case_name, salt in SLICES:
        if wanted and case_name not in wanted:
            continue
        res = run_slice_polarity(case_name, salt)
        results[case_name] = res
        print(json.dumps(res, ensure_ascii=False, indent=2), flush=True)
        out_path = ROOT / "cases" / case_name / "out" / "polarity_v4.json"
        out_path.parent.mkdir(parents=True, exist_ok=True)
        out_path.write_text(json.dumps(res, ensure_ascii=False, indent=2), encoding="utf8")


if __name__ == "__main__":
    main()
