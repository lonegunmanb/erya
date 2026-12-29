"""Per-case runner & 5-way comparison CLI for Erya SEC Early-Warning Lab."""
from __future__ import annotations

import argparse
import csv
import json
from collections import Counter
from pathlib import Path

from baselines import run_naive_insider_net_sell, run_raw_bipartite_shared_hub
from engine import read, replay
from grade import grade_trace
from lab import fingerprint, native
from schema import ROOT, W
from zeroshot import poi_rules_fingerprint, replay_poi_zeroshot

CASES_DIR = ROOT / "cases"


def validate_case(case_dir: Path, csv_name: str = "tx_stream.csv") -> tuple[list[dict], dict]:
    csv_path = case_dir / csv_name
    rows = read(csv_path)
    allowed_sources: set[str] = set()
    for cp in (case_dir / "contract.csv", ROOT / "contract.csv"):
        if cp.exists():
            with open(cp, encoding="utf-8-sig", newline="") as f:
                for r in csv.DictReader(f):
                    sf = (r.get("source_family") or "").strip()
                    if sf:
                        allowed_sources.add(sf)
            break
    unknown_sources = sorted(
        {r["source"] for r in rows if allowed_sources and r["source"] not in allowed_sources and r["source"] != "unknown"}
    )
    stats = {
        "csv": csv_name,
        "total_rows": len(rows),
        "known_min": rows[0]["k"],
        "known_max": rows[-1]["k"],
        "distinct_sources": sorted({r["source"] for r in rows}),
        "unregistered_sources": unknown_sources,
        "op_counts": dict(sorted(Counter(r["op"] for r in rows).items())),
    }
    return rows, stats


def cmd_validate(args: argparse.Namespace) -> int:
    _, stats = validate_case(CASES_DIR / args.test_id, args.csv)
    print(json.dumps(stats, ensure_ascii=False, indent=2))
    return 0


def cmd_run(args: argparse.Namespace) -> int:
    case_dir = CASES_DIR / args.test_id
    out_dir = case_dir / "out"
    out_dir.mkdir(parents=True, exist_ok=True)
    rows, stats = validate_case(case_dir, args.csv)
    gold_path = case_dir / args.gold
    entities_path = case_dir / "entities.csv"
    meta_path = case_dir / "case_meta.json"
    meta = json.loads(meta_path.read_text(encoding="utf8")) if meta_path.exists() else {}

    eval_start = args.eval_start if args.eval_start is not None else int(meta.get("baseline_end", 4 * W))
    if args.window is not None:
        w = args.window
    else:
        meta_w = int(meta.get("window_hours", W))
        w = min(meta_w, max(W, eval_start // 4)) if eval_start >= 4 * W else meta_w
    w_sal = 2 * w if w >= 480 else 3 * w
    on_tick_only = w >= 480 and any(r["op"] == "tick" for r in rows)

    from itertools import groupby
    from engine import PROGRAM, PROGRAM_V3, PROGRAM_V4, adjudicate, evaluate, features, resolve_mentions, route
    from zeroshot import evaluate_poi

    if args.erya:
        # Full Go-kernel differential verification path (uses exact replay packet)
        tr_v2_open, pkt_v2 = replay(rows, w=w, w_sal=w_sal, on_tick_only=on_tick_only, strict_no_twin=False, use_v3=False)
        tr_v2_strict, _ = replay(rows, w=w, w_sal=w_sal, on_tick_only=on_tick_only, strict_no_twin=True, use_v3=False)
        tr_v3_open, pkt_v3 = replay(rows, w=w, w_sal=w_sal, on_tick_only=on_tick_only, strict_no_twin=False, use_v3=True)
        tr_v3_strict, _ = replay(rows, w=w, w_sal=w_sal, on_tick_only=on_tick_only, strict_no_twin=True, use_v3=True)
        tr_v4_open, pkt_v4 = replay(rows, w=w, w_sal=w_sal, on_tick_only=on_tick_only, strict_no_twin=False, use_v4=True)
        tr_v4_strict, _ = replay(rows, w=w, w_sal=w_sal, on_tick_only=on_tick_only, strict_no_twin=True, use_v4=True)
        native(args.erya, pkt_v4 if args.v4 else (pkt_v3 if args.v3 else pkt_v2))
        tr_poi = replay_poi_zeroshot(rows, w=w, w_sal=w_sal, on_tick_only=on_tick_only) if args.compare else []
    else:
        # Shared-feature multi-ruleset replay (computes features() ONCE per tick across all models)
        tr_v2_open, tr_v2_strict, tr_v3_open, tr_v3_strict, tr_v4_open, tr_v4_strict, tr_poi = [], [], [], [], [], [], []
        prev = {k: (set(), set()) for k in ("v2o", "v2s", "v3o", "v3s", "v4o", "v4s", "poi")}

        def _emit(tr_list, key, t, picks, held, held_issuers):
            prev_anc, prev_iss = prev[key]
            keys = set(picks)
            wakes = []
            for k_anc in sorted(keys):
                pick = picks[k_anc]
                new_iss = sorted(set(pick["issuers"]) - prev_iss)
                if k_anc not in prev_anc:
                    wakes.append(pick)
                    prev_iss.update(pick["issuers"])
                elif new_iss:
                    wakes.append(dict(pick, issuers=new_iss, insiders=[], institutions=[], filings=[], incremental=True))
                    prev_iss.update(new_iss)
            tr_list.append(dict(known=t, held=held, held_issuers=held_issuers, wake=wakes))
            prev[key] = (keys, prev_iss)

        prefix: list[dict] = []
        grouped = [(t, list(g)) for t, g in groupby(rows, key=lambda d: d["k"])]
        for idx, (t, batch) in enumerate(grouped):
            prefix.extend(batch)
            if on_tick_only and idx < len(grouped) - 1 and not any(r["op"] == "tick" for r in batch):
                continue
            if t < eval_start:
                continue
            canonical, _conflicts, _ = resolve_mentions(prefix)
            base, disputes = adjudicate(prefix, canonical)
            feat, cov_witness_roots = features(t, prefix, base, disputes, w=w, w_sal=w_sal)
            facts = {**base, **feat}

            db_v2, _ = evaluate(facts, program=PROGRAM)
            p_v2o, h_v2o, hi_v2o = route(db_v2, base, prefix, {}, cov_witness_roots, strict_no_twin=False)
            p_v2s, h_v2s, hi_v2s = route(db_v2, base, prefix, {}, cov_witness_roots, strict_no_twin=True)
            _emit(tr_v2_open, "v2o", t, p_v2o, h_v2o, hi_v2o)
            _emit(tr_v2_strict, "v2s", t, p_v2s, h_v2s, hi_v2s)

            db_v3, _ = evaluate(facts, program=PROGRAM_V3)
            p_v3o, h_v3o, hi_v3o = route(db_v3, base, prefix, {}, cov_witness_roots, strict_no_twin=False)
            p_v3s, h_v3s, hi_v3s = route(db_v3, base, prefix, {}, cov_witness_roots, strict_no_twin=True)
            _emit(tr_v3_open, "v3o", t, p_v3o, h_v3o, hi_v3o)
            _emit(tr_v3_strict, "v3s", t, p_v3s, h_v3s, hi_v3s)

            db_v4, _ = evaluate(facts, program=PROGRAM_V4)
            p_v4o, h_v4o, hi_v4o = route(db_v4, base, prefix, {}, cov_witness_roots, strict_no_twin=False)
            p_v4s, h_v4s, hi_v4s = route(db_v4, base, prefix, {}, cov_witness_roots, strict_no_twin=True)
            _emit(tr_v4_open, "v4o", t, p_v4o, h_v4o, hi_v4o)
            _emit(tr_v4_strict, "v4s", t, p_v4s, h_v4s, hi_v4s)

            if args.compare:
                db_poi, _ = evaluate_poi(facts)
                p_poi, h_poi, hi_poi = route(db_poi, base, prefix, {}, cov_witness_roots, strict_no_twin=False)
                _emit(tr_poi, "poi", t, p_poi, h_poi, hi_poi)

    g_v2_open = grade_trace(tr_v2_open, gold_path, entities_path, rows, eval_start=eval_start)
    g_v2_strict = grade_trace(tr_v2_strict, gold_path, entities_path, rows, eval_start=eval_start)
    g_v3_open = grade_trace(tr_v3_open, gold_path, entities_path, rows, eval_start=eval_start)
    g_v3_strict = grade_trace(tr_v3_strict, gold_path, entities_path, rows, eval_start=eval_start)
    g_v4_open = grade_trace(tr_v4_open, gold_path, entities_path, rows, eval_start=eval_start)
    g_v4_strict = grade_trace(tr_v4_strict, gold_path, entities_path, rows, eval_start=eval_start)

    report: dict = {
        "test_id": args.test_id,
        "window_hours": w,
        "eval_start": eval_start,
        "go_checked": bool(args.erya),
        "design_fingerprint": fingerprint(),
        "stream_stats": stats,
        "insurance_v2_zeroshot": g_v2_open,
        "insurance_v2_strict": g_v2_strict,
        "fraud_v3_zeroshot": g_v3_open,
        "fraud_v3_strict": g_v3_strict,
        "universal_v4_open": g_v4_open,
        "universal_v4_strict": g_v4_strict,
    }

    if args.compare:
        budget = max(1, g_v4_open["woken_issuers"])
        tr_raw, raw_meta = run_raw_bipartite_shared_hub(rows, eval_start=eval_start, budget=None)
        tr_naive = run_naive_insider_net_sell(rows, eval_start=eval_start, budget=budget)

        report["poi_v2_zeroshot"] = {
            "poi_rules_sha256": poi_rules_fingerprint(),
            **grade_trace(tr_poi, gold_path, entities_path, rows, eval_start=eval_start),
        }
        report["raw_bipartite_shared_hub"] = {
            **raw_meta,
            **grade_trace(tr_raw, gold_path, entities_path, rows, eval_start=eval_start),
        }
        report["naive_insider_net_sell"] = {
            "budget": budget,
            **grade_trace(tr_naive, gold_path, entities_path, rows, eval_start=eval_start),
        }

    (out_dir / "report.json").write_text(json.dumps(report, ensure_ascii=False, indent=2), encoding="utf8")
    print(json.dumps(report, ensure_ascii=False, indent=2))
    return 0


def main() -> int:
    p = argparse.ArgumentParser(description="Erya SEC EDGAR Early-Warning Blind-Testing Runner")
    sub = p.add_subparsers(dest="cmd", required=True)

    pv = sub.add_parser("validate")
    pv.add_argument("test_id")
    pv.add_argument("--csv", default="tx_stream.csv")
    pv.set_defaults(func=cmd_validate)

    pr = sub.add_parser("run")
    pr.add_argument("test_id")
    pr.add_argument("--csv", default="tx_stream.csv")
    pr.add_argument("--gold", default="sealed-gold.csv")
    pr.add_argument("--erya", type=Path, default=None)
    pr.add_argument("--v3", action="store_true")
    pr.add_argument("--v4", action="store_true")
    pr.add_argument("--window", type=int, default=None)
    pr.add_argument("--eval-start", type=int, default=None)
    pr.add_argument("--compare", action="store_true")
    pr.set_defaults(func=cmd_run)

    args = p.parse_args()
    return args.func(args)


if __name__ == "__main__":
    raise SystemExit(main())
