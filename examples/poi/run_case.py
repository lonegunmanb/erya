"""Per-episode isolated experiment runner for Erya-POI-Lab-v1.

Manages isolated directories under `cases/<test_id>/`, validates ingested sensor
streams, runs the unmodified `lab.py` (with optional native Go `--erya` check),
grades against `sealed-gold.csv`, and computes a prefix-frequency baseline plus
noise/latency diagnostics so results can be compared across episodes.
"""
from __future__ import annotations

import argparse
import csv
import json
import shutil
import statistics
import subprocess
import sys
from collections import Counter
from datetime import datetime, timezone
from pathlib import Path

from engine import read
from grade import grade
from lab import fingerprint
from lab_v2 import fingerprint_v2
from schema import ROOT

CASES_DIR = ROOT / "cases"
TEMPLATES_DIR = ROOT / "templates"


def git_short_head(repo: Path | None) -> str | None:
    if not repo:
        return None
    try:
        out = subprocess.check_output(
            ["git", "rev-parse", "--short", "HEAD"],
            cwd=repo,
            stderr=subprocess.DEVNULL,
            text=True,
        ).strip()
        return out or None
    except Exception:
        return None


def cmd_init(args: argparse.Namespace) -> int:
    test_id = args.test_id.strip()
    if not test_id or Path(test_id).name != test_id or "/" in test_id or "\\" in test_id:
        raise ValueError(f"invalid test_id: {test_id!r} (use a simple folder name like poi-s01e02)")
    case_dir = CASES_DIR / test_id
    if case_dir.exists() and not args.force:
        raise FileExistsError(f"{case_dir} already exists (pass --force to overwrite templates)")
    (case_dir / "out").mkdir(parents=True, exist_ok=True)

    for fname in ("contract.csv", "entities.csv", "episode.csv", "notes.csv"):
        shutil.copyfile(TEMPLATES_DIR / fname, case_dir / fname)
    shutil.copyfile(TEMPLATES_DIR / "gold.csv", case_dir / "sealed-gold.csv")

    meta = {
        "test_id": test_id,
        "title": args.title or "",
        "created_at": datetime.now(timezone.utc).isoformat(),
        "design_fingerprint": fingerprint(),
        "erya_repo": str(args.erya.resolve()) if args.erya else "",
        "erya_commit": git_short_head(args.erya) if args.erya else "",
    }
    (case_dir / "case_meta.json").write_text(
        json.dumps(meta, ensure_ascii=False, indent=2) + "\n", encoding="utf8"
    )
    print(f"Initialized isolated case directory: {case_dir}")
    print(f"  design_fingerprint : {meta['design_fingerprint']}")
    if meta["erya_commit"]:
        print(f"  erya_commit        : {meta['erya_commit']}")
    print("Next steps:")
    print(f"  1. Give AGENT_INGEST_PROMPT.md + test_id={test_id} to an isolated ingest agent.")
    print(f"  2. Run: python run_case.py run {test_id} --erya d:\\project\\erya")
    return 0


def validate_case(case_dir: Path, csv_name: str) -> tuple[list, dict]:
    csv_path = case_dir / csv_name
    if not csv_path.exists():
        raise FileNotFoundError(f"missing event stream: {csv_path}")
    rows = read(csv_path)
    if not rows:
        raise ValueError(f"empty event stream: {csv_path}")

    contract_path = case_dir / "contract.csv"
    allowed_sources: set[str] = set()
    if contract_path.exists():
        with open(contract_path, encoding="utf-8-sig", newline="") as f:
            for r in csv.DictReader(f):
                sf = (r.get("source_family") or "").strip()
                if sf:
                    allowed_sources.add(sf)

    unknown_sources = sorted(
        {
            r["source"]
            for r in rows
            if allowed_sources
            and r["source"]
            and r["source"] != "unknown"
            and r["source"] not in allowed_sources
        }
    )
    stats = {
        "csv": csv_name,
        "total_rows": len(rows),
        "known_min": rows[0]["k"],
        "known_max": rows[-1]["k"],
        "duration_minutes": max(0, rows[-1]["k"] - rows[0]["k"]),
        "distinct_sources": sorted({r["source"] for r in rows if r["source"]}),
        "unregistered_sources": unknown_sources,
        "op_counts": dict(sorted(Counter(r["op"] for r in rows).items())),
    }
    return rows, stats


def frequency_baseline(rows: list, gold_rows: list[dict], budget: int) -> dict:
    """Prefix-only frequency baseline with the same total person-alert budget.

    At each tick, tracks confirmed `person` nodes and cumulative edge mentions
    strictly from the visible prefix up to that `known` minute, emitting the
    highest-frequency unalerted person whenever budget remains once a node
    reaches >= 2 mentions.
    """
    person_targets = [
        d for d in gold_rows if d["kind"] == "person"
    ]
    if budget <= 0:
        return {
            "budget": 0,
            "alerts": [],
            "matched": 0,
            "recall": 0.0 if person_targets else None,
            "precision": None,
        }

    kinds: dict[str, set[str]] = {}
    counts: Counter[str] = Counter()
    alerted: set[str] = set()
    alerts: list[tuple[int, str]] = []

    i = 0
    n = len(rows)
    while i < n and len(alerts) < budget:
        t = rows[i]["k"]
        while i < n and rows[i]["k"] == t:
            r = rows[i]
            if r["op"] == "kind":
                kinds.setdefault(r["x"], set()).add(r["y"])
            elif r["op"] == "edge":
                counts[r["x"]] += 1
                counts[r["y"]] += 1
            i += 1
        candidates = [
            (counts[node], node)
            for node, ks in kinds.items()
            if ks == {"person"} and counts[node] >= 2 and node not in alerted
        ]
        candidates.sort(key=lambda pair: (-pair[0], pair[1]))
        for _, node in candidates:
            if len(alerts) >= budget:
                break
            alerted.add(node)
            alerts.append((t, node))

    used: set[int] = set()
    details = []
    for d in person_targets:
        x = d["target"]
        a, b = int(d["earliest"]), int(d["deadline"])
        hits = [(idx, ts) for idx, (ts, node) in enumerate(alerts) if node == x and a <= ts <= b]
        first = hits[0][1] if hits else None
        if hits:
            used.add(hits[0][0])
        details.append({"target": x, "first": first, "lead_minutes": None if first is None else b - first})

    return {
        "budget": budget,
        "alerts": alerts,
        "matched": len(used),
        "recall": (len(used) / len(person_targets)) if person_targets else None,
        "precision": (len(used) / len(alerts)) if alerts else None,
        "targets": details,
    }


def load_gold(gold_path: Path) -> list[dict]:
    if not gold_path.exists():
        return []
    with open(gold_path, encoding="utf-8-sig", newline="") as f:
        return [r for r in csv.DictReader(f) if any((v or "").strip() for v in r.values())]


def cmd_validate(args: argparse.Namespace) -> int:
    case_dir = CASES_DIR / args.test_id
    _, stats = validate_case(case_dir, args.csv)
    print(json.dumps(stats, ensure_ascii=False, indent=2))
    if stats["unregistered_sources"]:
        print(
            f"WARNING: sources not listed in contract.csv source_family: {stats['unregistered_sources']}",
            file=sys.stderr,
        )
    return 0


def cmd_run(args: argparse.Namespace) -> int:
    case_dir = CASES_DIR / args.test_id
    version = args.version
    out_dir = case_dir / ("out" if version == "v1" else f"out-{version}")
    out_dir.mkdir(parents=True, exist_ok=True)
    rows, stats = validate_case(case_dir, args.csv)
    csv_path = case_dir / args.csv

    runner_script = "lab.py" if version == "v1" else "lab_v2.py"
    cmd = [sys.executable, str(ROOT / runner_script), str(csv_path), "--out", str(out_dir)]
    if args.erya:
        cmd.extend(["--erya", str(args.erya)])
    if args.packet:
        cmd.append("--packet")

    print("Running:", " ".join(cmd))
    subprocess.run(cmd, check=True, cwd=ROOT)

    mode = "checked" if args.erya else "reference"
    trace_path = out_dir / f"{csv_path.stem}.{mode}.jsonl"
    trace = [json.loads(line) for line in trace_path.read_text(encoding="utf8").splitlines() if line.strip()]
    total_wakes = sum(len(step["wake"]) for step in trace)
    total_person_alerts = sum(len(w["people"]) for step in trace for w in step["wake"])

    report: dict = {
        "test_id": args.test_id,
        "version": version,
        "mode": mode,
        "design_fingerprint": fingerprint() if version == "v1" else fingerprint_v2(),
        "erya_commit": git_short_head(args.erya) if args.erya else None,
        "stream_stats": stats,
        "density_metrics": {
            "total_ticks": len(trace),
            "wake_calls": total_wakes,
            "person_alerts": total_person_alerts,
            "wakes_per_1k_rows": round(total_wakes * 1000.0 / max(1, stats["total_rows"]), 3),
            "wakes_per_hour": round(total_wakes * 60.0 / max(1, stats["duration_minutes"]), 3)
            if stats["duration_minutes"] > 0
            else None,
        },
    }

    gold_path = case_dir / args.gold
    gold_rows = load_gold(gold_path)
    if gold_rows:
        scores = grade(gold_path, out_dir, mode)
        (out_dir / "score.json").write_text(
            json.dumps(scores, ensure_ascii=False, indent=2) + "\n", encoding="utf8"
        )
        score = scores[0]
        person_targets = [t for t in score["targets"] if t["kind"] == "person"]
        clue_targets = [t for t in score["targets"] if t["kind"] == "clue"]
        leads_min = [t["lead_minutes"] for t in person_targets if t["lead_minutes"] is not None]
        is_none_case = any(r["kind"] == "none" for r in gold_rows)

        report["grade"] = score
        report["summary_metrics"] = {
            "is_negative_control": is_none_case,
            "person_recall": (score["matched_person_alerts"] / len(person_targets)) if person_targets else None,
            "person_precision": (score["matched_person_alerts"] / score["person_alerts"])
            if score["person_alerts"] > 0
            else (1.0 if is_none_case else None),
            "median_person_lead_minutes": statistics.median(leads_min) if leads_min else None,
            "clue_hits": sum(1 for t in clue_targets if t["first"] is not None),
            "clue_total": len(clue_targets),
        }
        report["frequency_baseline"] = frequency_baseline(rows, gold_rows, max(1, score["person_alerts"]))
    else:
        report["grade"] = None
        report["note"] = f"{gold_path.name} is empty; skipped grading."

    report_path = out_dir / "report.json"
    report_path.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf8")
    print("\n=== Experiment Report ===")
    print(json.dumps(report, ensure_ascii=False, indent=2))
    print(f"\nSaved report to: {report_path}")
    return 0


def main() -> int:
    p = argparse.ArgumentParser(description="Manage isolated /<test_id> Erya POI lab cases.")
    sub = p.add_subparsers(dest="cmd", required=True)

    p_init = sub.add_parser("init", help="Create an isolated cases/<test_id>/ directory.")
    p_init.add_argument("test_id", help="Unique experiment folder name (e.g. poi-s01e02)")
    p_init.add_argument("--title", default="", help="Optional episode title")
    p_init.add_argument("--erya", type=Path, default=ROOT.parent.parent, help="Erya repo path for commit recording")
    p_init.add_argument("--force", action="store_true", help="Overwrite existing templates")
    p_init.set_defaults(func=cmd_init)

    p_val = sub.add_parser("validate", help="Validate cases/<test_id>/episode.csv without running Erya.")
    p_val.add_argument("test_id")
    p_val.add_argument("--csv", default="episode.csv")
    p_val.set_defaults(func=cmd_validate)

    p_run = sub.add_parser("run", help="Run Erya differential check + grade + frequency baseline on a case.")
    p_run.add_argument("test_id")
    p_run.add_argument("--version", choices=("v1", "v2"), default="v1", help="Rule/engine version to run")
    p_run.add_argument("--csv", default="episode.csv")
    p_run.add_argument("--gold", default="sealed-gold.csv")
    p_run.add_argument("--erya", type=Path, help="Erya Go checkout (omit for Python reference only)")
    p_run.add_argument("--packet", action="store_true", help="Also write full verification packet JSON")
    p_run.set_defaults(func=cmd_run)

    args = p.parse_args()
    return args.func(args)


if __name__ == "__main__":
    raise SystemExit(main())
