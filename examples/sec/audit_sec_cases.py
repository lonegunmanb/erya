#!/usr/bin/env python3
"""Strict self-audit validator for all cases under examples/sec/cases/.

Verifies:
  1. Valid case_meta.json, contract.csv, tx_stream.csv, entities.csv, sealed-gold.csv
  2. Zero 4.02 / 1.03 / 3.01 blowup leakage in tx_stream.csv or entities.csv
  3. Zero known < at or end < at violations
  4. 100% entities.csv coverage of all n:... IDs in tx_stream.csv
  5. Strict controlled vocabulary for source, op, r, kind, and anonymized n:... IDs
  6. Zero company/ticker/CIK leaks
  7. Prints ONLY aggregate counts (never entity IDs, company names, or tickers).
"""

from __future__ import annotations

import csv
import json
import re
import sys
from collections import Counter
from pathlib import Path

ROOT = Path(__file__).resolve().parent
CASES_DIR = ROOT / "cases"

VALID_SOURCES = {
    "src_section16_insider",
    "src_corporate_8k_nt",
    "src_blockholder_13d_13f",
    "src_filer_audit_xbrl",
}
VALID_OPS = {
    "kind",
    "edge",
    "expected",
    "forbidden",
    "different",
    "same_as",
    "cannot_link",
    "copy",
    "confirm",
    "withdraw",
    "refute",
    "coverage",
    "tick",
    "functional",
}
VALID_RELATIONS = {
    "at",
    "part_of",
    "uses",
    "controls",
    "assigned_to",
    "sends",
    "receives",
    "accesses",
    "affects",
    "related",
    "state",
    "owned_by",
    "member_of",
    "reports_to",
}
VALID_KINDS = {"issuer", "insider", "institution", "filing", "hub", "value"}
VALID_EVENTS = {"4.02_restatement", "1.03_bankruptcy", "3.01_delisting"}

NID_RE = re.compile(r"^n:[0-9a-f]{5,12}$")
SID_RE = re.compile(r"^s\d{6,}$")
FORBIDDEN_BLOWUP_RE = re.compile(r"(4\.02|1\.03|3\.01|restatement|bankruptcy|delisting)", re.IGNORECASE)
LEAK_NOTE_RE = re.compile(r"(\b\d{10}\b|\bCIK\b|\bINC\b|\bCORP\b|\bLLC\b|\bLTD\b)", re.IGNORECASE)


def audit_case(case_dir: Path) -> tuple[bool, list[str], dict[str, object]]:
    errors: list[str] = []
    case_name = case_dir.name

    meta_path = case_dir / "case_meta.json"
    tx_path = case_dir / "tx_stream.csv"
    ent_path = case_dir / "entities.csv"
    gold_path = case_dir / "sealed-gold.csv"

    for p in (meta_path, tx_path, ent_path, gold_path):
        if not p.exists():
            errors.append(f"missing required file: {p.name}")
    if errors:
        return False, errors, {}

    meta = json.loads(meta_path.read_text(encoding="utf-8"))
    if meta.get("case") != case_name:
        errors.append(f"case_meta.json case mismatch: {meta.get('case')} != {case_name}")
    if meta.get("domain") != "sec_edgar":
        errors.append(f"case_meta.json domain != sec_edgar")
    if meta.get("time_unit") != "hours":
        errors.append(f"case_meta.json time_unit != hours")
    baseline_end = int(meta["baseline_end"])
    eval_end = int(meta["eval_end"])
    if not (0 < baseline_end < eval_end):
        errors.append(f"invalid baseline_end/eval_end: {baseline_end}, {eval_end}")

    # Load entities.csv
    entities: dict[str, tuple[str, int, str]] = {}
    with ent_path.open("r", encoding="utf-8", newline="") as f:
        r = csv.reader(f)
        hdr = next(r, None)
        if hdr != ["entity_id", "kind", "first_seen", "note"]:
            errors.append(f"entities.csv bad header: {hdr}")
        for ln, row in enumerate(r, start=2):
            if len(row) != 4:
                errors.append(f"entities.csv line {ln}: expected 4 cols")
                continue
            eid, kind, fs_s, note = row
            if not NID_RE.match(eid):
                errors.append(f"entities.csv line {ln}: non-anonymized entity_id")
            if kind not in VALID_KINDS:
                errors.append(f"entities.csv line {ln}: invalid kind {kind}")
            try:
                fs = int(fs_s)
                if fs < 0:
                    errors.append(f"entities.csv line {ln}: negative first_seen")
            except ValueError:
                errors.append(f"entities.csv line {ln}: non-integer first_seen")
                fs = 0
            if FORBIDDEN_BLOWUP_RE.search(note):
                errors.append(f"entities.csv line {ln}: blowup keyword in note")
            if LEAK_NOTE_RE.search(note):
                errors.append(f"entities.csv line {ln}: possible identity leak in note")
            entities[eid] = (kind, fs, note)

    # Audit tx_stream.csv
    tx_nids: set[str] = set()
    seen_sids: set[str] = set()
    src_counts: Counter[str] = Counter()
    op_counts: Counter[str] = Counter()
    rel_counts: Counter[str] = Counter()
    base_ticks = 0
    eval_ticks = 0
    row_count = 0
    known_violations = 0
    blowup_leaks = 0
    non_anon = 0

    with tx_path.open("r", encoding="utf-8", newline="") as f:
        r = csv.reader(f)
        hdr = next(r, None)
        if hdr != ["id", "known", "at", "end", "source", "op", "x", "r", "y", "ref"]:
            errors.append(f"tx_stream.csv bad header: {hdr}")
        for ln, row in enumerate(r, start=2):
            if len(row) != 10:
                errors.append(f"tx_stream.csv line {ln}: expected 10 cols")
                continue
            row_count += 1
            sid, known_s, at_s, end_s, source, op, x, rel, y, ref = row
            if not SID_RE.match(sid) or sid in seen_sids:
                errors.append(f"tx_stream.csv line {ln}: invalid or duplicate id")
            seen_sids.add(sid)

            # Check blowup text leak
            raw_line = ",".join(row)
            if FORBIDDEN_BLOWUP_RE.search(raw_line):
                blowup_leaks += 1

            try:
                known = int(known_s)
                at = int(at_s)
                end = int(end_s)
            except ValueError:
                errors.append(f"tx_stream.csv line {ln}: non-integer timestamp")
                continue

            if known < 0 or at < 0 or end < at or known < at:
                known_violations += 1

            if source not in VALID_SOURCES:
                errors.append(f"tx_stream.csv line {ln}: invalid source {source}")
            src_counts[source] += 1

            if op not in VALID_OPS:
                errors.append(f"tx_stream.csv line {ln}: invalid op {op}")
            op_counts[op] += 1

            if op in ("edge", "expected", "forbidden"):
                if rel not in VALID_RELATIONS:
                    errors.append(f"tx_stream.csv line {ln}: invalid relation {rel}")
                rel_counts[rel] += 1

            if op == "tick":
                if known <= baseline_end:
                    base_ticks += 1
                elif known <= eval_end:
                    eval_ticks += 1
            else:
                if x:
                    if not NID_RE.match(x):
                        non_anon += 1
                    else:
                        tx_nids.add(x)
                if y:
                    if op == "kind":
                        if y not in VALID_KINDS:
                            errors.append(f"tx_stream.csv line {ln}: invalid kind value {y}")
                    else:
                        if not NID_RE.match(y):
                            non_anon += 1
                        else:
                            tx_nids.add(y)

    if known_violations:
        errors.append(f"known/at/end violations: {known_violations}")
    if blowup_leaks:
        errors.append(f"blowup leakage rows in tx_stream.csv: {blowup_leaks}")
    if non_anon:
        errors.append(f"non-anonymized IDs in tx_stream.csv: {non_anon}")
    if base_ticks < 4:
        errors.append(f"expected >=4 baseline ticks, got {base_ticks}")
    if eval_ticks < 1:
        errors.append(f"expected >=1 eval ticks, got {eval_ticks}")

    missing_ents = tx_nids - set(entities.keys())
    if missing_ents:
        errors.append(f"entities.csv missing {len(missing_ents)} IDs referenced in tx_stream.csv")

    # Audit sealed-gold.csv
    blowups = 0
    event_counts: Counter[str] = Counter()
    with gold_path.open("r", encoding="utf-8", newline="") as f:
        r = csv.reader(f)
        hdr = next(r, None)
        if hdr != ["case", "entity_id", "blowup_time", "earliest_precursor", "event_type", "kind"]:
            errors.append(f"sealed-gold.csv bad header: {hdr}")
        for ln, row in enumerate(r, start=2):
            if len(row) != 6:
                errors.append(f"sealed-gold.csv line {ln}: expected 6 cols")
                continue
            gcase, eid, bt_s, ep_s, ev, kind = row
            blowups += 1
            if gcase != case_name:
                errors.append(f"sealed-gold.csv line {ln}: case mismatch")
            if eid not in entities:
                errors.append(f"sealed-gold.csv line {ln}: entity not in entities.csv")
            elif entities[eid][0] != "issuer":
                errors.append(f"sealed-gold.csv line {ln}: entity kind is not issuer")
            if kind != "issuer":
                errors.append(f"sealed-gold.csv line {ln}: kind != issuer")
            if ev not in VALID_EVENTS:
                errors.append(f"sealed-gold.csv line {ln}: invalid event_type {ev}")
            event_counts[ev] += 1
            bt = int(bt_s)
            ep = int(ep_s)
            if bt <= baseline_end:
                errors.append(f"sealed-gold.csv line {ln}: blowup_time <= baseline_end")
            expected_ep = max(baseline_end, bt - 180 * 24)
            if ep != expected_ep:
                errors.append(f"sealed-gold.csv line {ln}: earliest_precursor {ep} != {expected_ep}")

    kind_counts = Counter(k for k, _, _ in entities.values())
    stats = {
        "case": case_name,
        "baseline_end": baseline_end,
        "eval_end": eval_end,
        "rows": row_count,
        "entities": len(entities),
        "issuers": kind_counts["issuer"],
        "insiders": kind_counts["insider"],
        "institutions": kind_counts["institution"],
        "filings": kind_counts["filing"],
        "hubs": kind_counts["hub"],
        "values": kind_counts["value"],
        "blowups": blowups,
        "blowup_breakdown": dict(event_counts),
        "sources": dict(src_counts),
        "ops": dict(op_counts),
        "base_ticks": base_ticks,
        "eval_ticks": eval_ticks,
    }
    return len(errors) == 0, errors[:20], stats


def main() -> int:
    if not CASES_DIR.exists():
        print("No cases directory found.")
        return 1
    case_dirs = sorted([p for p in CASES_DIR.iterdir() if p.is_dir()])
    all_ok = True
    for cd in case_dirs:
        ok, errs, stats = audit_case(cd)
        status = "PASS" if ok else "FAIL"
        print(f"[{status}] {cd.name}: {json.dumps(stats, sort_keys=True)}")
        if errs:
            all_ok = False
            for e in errs:
                print(f"  ERROR: {e}")
    return 0 if all_ok else 1


if __name__ == "__main__":
    sys.exit(main())
