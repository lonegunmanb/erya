"""Per-case runner & 5-way comparison CLI for Erya Financial Fraud Lab v2."""
from __future__ import annotations

import argparse
import csv
import json
import subprocess
import sys
from collections import Counter
from pathlib import Path

from baselines import run_aliyun_gdb_raw_jaccard, run_naive_amount_velocity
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
    contract_path = case_dir / "contract.csv"
    if contract_path.exists():
        with open(contract_path, encoding="utf-8-sig", newline="") as f:
            for r in csv.DictReader(f):
                sf = (r.get("source_family") or "").strip()
                if sf:
                    allowed_sources.add(sf)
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

    # Auto-detect 10-day IEEE-CIS timescale (W=2880m = 2 days, eval_start=11520m = Day 8)
    if args.window is not None:
        w = args.window
    elif stats["known_max"] >= 10000:
        w = 2880
    elif stats["known_max"] >= 3000:
        w = 720
    else:
        w = W
    w_sal = 2 * w if w >= 720 else 3 * w
    eval_start = args.eval_start if args.eval_start is not None else (4 * w)
    on_tick_only = w >= 720 and any(r["op"] == "tick" for r in rows)

    # 1. insurance_v2_zeroshot (open mode, 38 frozen rules)
    tr_open, packet = replay(rows, w=w, w_sal=w_sal, on_tick_only=on_tick_only, strict_no_twin=False)
    if args.erya:
        native(args.erya, packet)

    # 2. insurance_v2_strict_no_twin (hard-evidence only, same 38 frozen rules)
    tr_strict, _ = replay(rows, w=w, w_sal=w_sal, on_tick_only=on_tick_only, strict_no_twin=True)

    # 3. fraud_v3 (generic financial pure-topology rules_v3.mg, open & strict)
    tr_v3_open, packet_v3 = replay(rows, w=w, w_sal=w_sal, on_tick_only=on_tick_only, strict_no_twin=False, use_v3=True)
    tr_v3_strict, _ = replay(rows, w=w, w_sal=w_sal, on_tick_only=on_tick_only, strict_no_twin=True, use_v3=True)
    if args.erya and args.v3:
        native(args.erya, packet_v3)

    g_open = grade_trace(tr_open, gold_path, entities_path, rows, eval_start=eval_start)
    g_strict = grade_trace(tr_strict, gold_path, entities_path, rows, eval_start=eval_start)
    g_v3_open = grade_trace(tr_v3_open, gold_path, entities_path, rows, eval_start=eval_start)
    g_v3_strict = grade_trace(tr_v3_strict, gold_path, entities_path, rows, eval_start=eval_start)

    report: dict = {
        "test_id": args.test_id,
        "window": w,
        "eval_start": eval_start,
        "go_checked": bool(args.erya),
        "design_fingerprint": fingerprint(),
        "stream_stats": stats,
        "insurance_v2_zeroshot": g_open,
        "insurance_v2_strict_no_twin": g_strict,
        "fraud_v3_open": g_v3_open,
        "fraud_v3_strict": g_v3_strict,
    }

    if args.compare:
        budget = max(1, g_open["overall"]["alerted_unique_txs"])
        tr_poi = replay_poi_zeroshot(rows, w=w, w_sal=w_sal, on_tick_only=on_tick_only)
        tr_gdb, gdb_meta = run_aliyun_gdb_raw_jaccard(rows, eval_start=eval_start, budget=None)
        tr_naive = run_naive_amount_velocity(rows, eval_start=eval_start, budget=budget)

        report["poi_v2_zeroshot"] = {
            "poi_rules_sha256": poi_rules_fingerprint(),
            **grade_trace(tr_poi, gold_path, entities_path, rows, eval_start=eval_start),
        }
        report["aliyun_gdb_raw_jaccard"] = {
            **gdb_meta,
            **grade_trace(tr_gdb, gold_path, entities_path, rows, eval_start=eval_start),
        }
        report["naive_amount_velocity"] = {
            "budget": budget,
            **grade_trace(tr_naive, gold_path, entities_path, rows, eval_start=eval_start),
        }

    (out_dir / "report.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf8")
    print(json.dumps(report, ensure_ascii=False, indent=2))
    return 0


def main() -> int:
    p = argparse.ArgumentParser(description="Erya Financial Fraud Lab v2 runner.")
    sub = p.add_subparsers(dest="cmd", required=True)

    p_val = sub.add_parser("validate")
    p_val.add_argument("test_id")
    p_val.add_argument("--csv", default="tx_stream.csv")
    p_val.set_defaults(func=cmd_validate)

    p_run = sub.add_parser("run")
    p_run.add_argument("test_id")
    p_run.add_argument("--csv", default="tx_stream.csv")
    p_run.add_argument("--gold", default="sealed-gold.csv")
    p_run.add_argument("--window", type=int, default=None)
    p_run.add_argument("--eval-start", type=int, default=None)
    p_run.add_argument("--erya", type=Path)
    p_run.add_argument("--v3", action="store_true", help="also verify fraud_v3 on Go kernel when --erya is set")
    p_run.add_argument("--compare", action="store_true", help="run all 5 competitors side by side")
    p_run.set_defaults(func=cmd_run)

    args = p.parse_args()
    return args.func(args)


if __name__ == "__main__":
    raise SystemExit(main())
