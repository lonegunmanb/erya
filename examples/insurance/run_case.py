"""Per-case isolated experiment runner for Erya Insurance Anti-Fraud Lab v2."""
from __future__ import annotations

import argparse
import csv
import json
import shutil
import subprocess
import sys
from collections import Counter
from datetime import datetime, timezone
from pathlib import Path

from engine import read
from grade import grade
from lab import fingerprint
from schema import ROOT, W
from zeroshot import run_zeroshot_case

CASES_DIR = ROOT / "cases"
TEMPLATES_DIR = ROOT / "templates"


def git_short_head(repo: Path | None) -> str | None:
    if not repo:
        return None
    try:
        return subprocess.check_output(
            ["git", "rev-parse", "--short", "HEAD"], cwd=repo, stderr=subprocess.DEVNULL, text=True
        ).strip() or None
    except Exception:
        return None


def cmd_init(args: argparse.Namespace) -> int:
    test_id = args.test_id.strip()
    if not test_id or Path(test_id).name != test_id or "/" in test_id or "\\" in test_id:
        raise ValueError(f"invalid test_id: {test_id!r}")
    case_dir = CASES_DIR / test_id
    if case_dir.exists() and not args.force:
        raise FileExistsError(f"{case_dir} already exists (pass --force to overwrite)")
    (case_dir / "out").mkdir(parents=True, exist_ok=True)
    for fname in ("contract.csv", "entities.csv", "claims_stream.csv", "notes.csv"):
        shutil.copyfile(TEMPLATES_DIR / fname, case_dir / fname)
    shutil.copyfile(TEMPLATES_DIR / "gold.csv", case_dir / "sealed-gold.csv")
    meta = {
        "test_id": test_id,
        "title": args.title or "",
        "created_at": datetime.now(timezone.utc).isoformat(),
        "design_fingerprint": fingerprint(),
        "erya_commit": git_short_head(args.erya) if args.erya else "",
    }
    (case_dir / "case_meta.json").write_text(json.dumps(meta, ensure_ascii=False, indent=2) + "\n", encoding="utf8")
    print(f"Initialized isolated insurance case: {case_dir}")
    return 0


def validate_case(case_dir: Path, csv_name: str) -> tuple[list[dict], dict]:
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


def naive_frequency_baseline(rows: list[dict], gold_rows: list[dict], budget: int, target_kind: str = "person") -> dict:
    """Prefix-only naive baseline: alerts on highest-frequency submitters within budget."""
    targets = [d for d in gold_rows if d["kind"] == target_kind]
    if budget <= 0:
        return {"target_kind": target_kind, "budget": 0, "alerts": [], "matched": 0, "recall": 0.0 if targets else None}
    kinds: dict[str, set[str]] = {}
    counts: Counter[str] = Counter()
    alerted: set[str] = set()
    alerts: list[tuple[int, str]] = []
    i, n = 0, len(rows)
    while i < n and len(alerts) < budget:
        t = rows[i]["k"]
        while i < n and rows[i]["k"] == t:
            r = rows[i]
            if r["op"] == "kind":
                kinds.setdefault(r["x"], set()).add(r["y"])
            elif r["op"] == "edge" and r["r"] == "sends":
                counts[r["x"]] += 1
            i += 1
        cands = [(counts[u], u) for u, ks in kinds.items() if ks == {target_kind} and counts[u] >= 2 and u not in alerted]
        cands.sort(key=lambda p: (-p[0], p[1]))
        for _, u in cands:
            if len(alerts) >= budget:
                break
            alerted.add(u)
            alerts.append((t, u))
    used = set()
    for d in targets:
        a, b = int(d["earliest"]), int(d["deadline"])
        hits = [idx for idx, (ts, u) in enumerate(alerts) if u == d["target"] and a <= ts <= b]
        if hits:
            used.add(hits[0])
    return {
        "target_kind": target_kind,
        "budget": budget,
        "alerts": alerts,
        "matched": len(used),
        "recall": (len(used) / len(targets)) if targets else None,
        "precision": (len(used) / len(alerts)) if alerts else None,
    }


def cmd_validate(args: argparse.Namespace) -> int:
    _, stats = validate_case(CASES_DIR / args.test_id, args.csv)
    print(json.dumps(stats, ensure_ascii=False, indent=2))
    return 0


def cmd_run(args: argparse.Namespace) -> int:
    case_dir = CASES_DIR / args.test_id
    out_dir = case_dir / "out"
    out_dir.mkdir(parents=True, exist_ok=True)
    rows, stats = validate_case(case_dir, args.csv)
    csv_path = case_dir / args.csv

    # Auto-detect annual timescale if known_max >= 3000 and --window not explicitly passed
    w = args.window if args.window is not None else (720 if stats["known_max"] >= 3000 else W)

    cmd = [sys.executable, str(ROOT / "lab.py"), str(csv_path), "--out", str(out_dir), "--window", str(w)]
    if args.erya:
        cmd.extend(["--erya", str(args.erya)])
    if args.packet:
        cmd.append("--packet")
    subprocess.run(cmd, check=True, cwd=ROOT)

    mode = "checked" if args.erya else "reference"
    gold_path = case_dir / args.gold
    gold_rows = []
    if gold_path.exists():
        with open(gold_path, encoding="utf-8-sig", newline="") as f:
            gold_rows = [r for r in csv.DictReader(f) if any((v or "").strip() for v in r.values())]

    report: dict = {
        "test_id": args.test_id,
        "mode": mode,
        "window": w,
        "design_fingerprint": fingerprint(),
        "erya_commit": git_short_head(args.erya) if args.erya else None,
        "stream_stats": stats,
    }
    if gold_rows:
        scores = grade(gold_path, out_dir, mode)
        (out_dir / "score.json").write_text(json.dumps(scores, ensure_ascii=False, indent=2) + "\n", encoding="utf8")
        sc = scores[0]
        report["grade"] = sc
        has_orgs = any(d["kind"] == "org" for d in gold_rows)
        tk = "org" if has_orgs else "person"
        budget = max(1, sc["org_alerts"] if has_orgs else sc["person_alerts"])
        report["naive_baseline"] = naive_frequency_baseline(rows, gold_rows, budget, target_kind=tk)
    if args.zeroshot:
        report["poi_v2_zeroshot"] = run_zeroshot_case(csv_path, gold_path, out_dir, w=w)
    (out_dir / "report.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf8")
    print(json.dumps(report, ensure_ascii=False, indent=2))
    return 0


def main() -> int:
    p = argparse.ArgumentParser(description="Manage isolated Erya Insurance Anti-Fraud v2 cases.")
    sub = p.add_subparsers(dest="cmd", required=True)

    p_init = sub.add_parser("init")
    p_init.add_argument("test_id")
    p_init.add_argument("--title", default="")
    p_init.add_argument("--erya", type=Path, default=ROOT.parent.parent)
    p_init.add_argument("--force", action="store_true")
    p_init.set_defaults(func=cmd_init)

    p_val = sub.add_parser("validate")
    p_val.add_argument("test_id")
    p_val.add_argument("--csv", default="claims_stream.csv")
    p_val.set_defaults(func=cmd_validate)

    p_run = sub.add_parser("run")
    p_run.add_argument("test_id")
    p_run.add_argument("--csv", default="claims_stream.csv")
    p_run.add_argument("--gold", default="sealed-gold.csv")
    p_run.add_argument("--window", type=int, default=None)
    p_run.add_argument("--erya", type=Path)
    p_run.add_argument("--packet", action="store_true")
    p_run.add_argument("--zeroshot", action="store_true")
    p_run.set_defaults(func=cmd_run)

    args = p.parse_args()
    return args.func(args)


if __name__ == "__main__":
    raise SystemExit(main())
