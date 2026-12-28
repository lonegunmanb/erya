"""Convert IBM / Aliyun GDB public insurance dataset CSVs into a zero-spoiler
streaming Erya blind-test case.

Strictly strips RISK_SCORE, HIGH_RISK, and precomputed CLAIM_SIMILARITY edges,
anonymizes all IDs (PH3068 / C4377 / PI18675 -> n:0001..), orders events by
real CLAIM_DATE, and seals the C4377/PH3759 ring ground truth in sealed-gold.csv.
"""
from __future__ import annotations

import argparse
import csv
import json
import random
import shutil
from collections import defaultdict
from datetime import datetime
from pathlib import Path

from lab import fingerprint
from schema import ROOT


def parse_date(s: str) -> datetime:
    return datetime.strptime(s.strip()[:10], "%Y-%m-%d")


def convert_ibm_dataset(src_dir: Path, out_case_dir: Path, bg_policyholders: int = 45, seed: int = 42):
    rng = random.Random(seed)
    (out_case_dir / "out").mkdir(parents=True, exist_ok=True)
    shutil.copyfile(ROOT / "templates/contract.csv", out_case_dir / "contract.csv")

    # 1. Load raw tables (RISK_SCORE/HIGH_RISK kept ONLY for sealed ground-truth & human review)
    ph_meta = {}
    for r in csv.DictReader(open(src_dir / "POLICYHOLDER.csv", encoding="utf-8-sig")):
        ph_meta[r["POLICYHOLDER_ID"].strip()] = (
            f"{r['FNAME'].strip()} {r['LNAME'].strip()}",
            int(r["RISK_SCORE"]),
            int(r["HIGH_RISK"]),
        )
    inc_meta = {}
    for r in csv.DictReader(open(src_dir / "INCHARGE.csv", encoding="utf-8-sig")):
        inc_meta[r["INCHARGE_ID"].strip()] = (
            f"{r['FNAME'].strip()} {r['LNAME'].strip()}",
            int(r["RISK_SCORE"]),
            r["SERVICE_ID"].strip(),
        )
    conns = []
    for r in csv.DictReader(open(src_dir / "POLICYHOLDER_CONNECTION.csv", encoding="utf-8-sig")):
        conns.append((r["POLICYHOLDER_ID"].strip(), r["POLICYHOLDER_ASSOCIATE_ID"].strip(), int(r["LEVEL"])))

    ins_claims = {}
    for r in csv.DictReader(open(src_dir / "INSURED_OF_CLAIM.csv", encoding="utf-8-sig")):
        ins_claims[r["CLAIM_ID"].strip()] = r["PATIENT_ID"].strip()

    # 2. Identify the Aliyun GDB tutorial fraud ring around PH3759 / C4377 + its real connected associates
    ring_phs = {"PH3759"}
    for a, b, _lvl in conns:
        if a == "PH3759":
            ring_phs.add(b)
        elif b == "PH3759":
            ring_phs.add(a)

    # Load all claims for ring_phs and sample normal background policyholders (HIGH_RISK == 0)
    # Prefer normal policyholders that appear in POLICYHOLDER_CONNECTION so the contacts channel reflects real dataset topology
    conn_normal = sorted({p for a, b, _ in conns for p in (a, b) if p not in ring_phs and ph_meta.get(p, ("", 0, 1))[2] == 0})
    normal_pool = sorted(p for p, (_, _, hr) in ph_meta.items() if hr == 0 and p not in ring_phs and p not in set(conn_normal))
    take_conn = conn_normal[: min(20, len(conn_normal))]
    sampled_bg = set(take_conn) | set(rng.sample(normal_pool, min(max(0, bg_policyholders - len(take_conn)), len(normal_pool))))
    selected_phs = ring_phs | sampled_bg

    claims = []
    for r in csv.DictReader(open(src_dir / "CLAIM.csv", encoding="utf-8-sig")):
        pid = r["POLICYHOLDER_ID"].strip()
        if pid not in selected_phs:
            continue
        claims.append(
            dict(
                cid=r["CLAIM_ID"].strip(),
                pid=pid,
                inc=r["PERSON_INCHARGE_ID"].strip(),
                charge=float(r["CHARGE"]),
                date=parse_date(r["CLAIM_DATE"]),
                patient=ins_claims.get(r["CLAIM_ID"].strip(), ""),
            )
        )
    claims.sort(key=lambda c: (c["date"], c["cid"]))

    # Map real dates onto compact integer-hour timeline starting at t=240 (after 4x60 routine baseline)
    # Use chronological rank compressed to 0..500 so 4x60 baseline covers early 2013 and target C4377 lands in active window
    min_dt = claims[0]["date"]
    max_dt = claims[-1]["date"]
    total_days = max(1, (max_dt - min_dt).days)

    # Anonymize all entity IDs with random permutation (zero prefix leakage!)
    raw_ids = []
    def reg_raw(key: str, kind: str, label: str, role: str):
        if key not in raw_meta:
            raw_meta[key] = (kind, label, role)
            raw_ids.append(key)

    raw_meta: dict[str, tuple[str, str, str]] = {}
    reg_raw("VAL_ROUTINE", "value", "Routine Claim Amount (< $250k)", "amount_tier")
    reg_raw("VAL_EXTREME", "value", "Extreme Claim Amount (>= $1M, top 0.3%)", "amount_tier")

    for pid in sorted(selected_phs):
        name, score, hr = ph_meta.get(pid, (pid, 0, 0))
        reg_raw(pid, "person", f"{pid} ({name}, RISK={score}, HR={hr})", "ring_target" if pid in ring_phs else "bg_policyholder")
    for c in claims:
        reg_raw(c["cid"], "claim", f"{c['cid']} (${c['charge']:,.0f}, {c['date'].strftime('%Y-%m-%d')})", "ring_claim" if c["pid"] == "PH3759" and c["charge"] >= 1_000_000 else "claim")
        inc_id = c["inc"]
        if inc_id:
            iname, iscore, srv = inc_meta.get(inc_id, (inc_id, 0, ""))
            reg_raw(inc_id, "person", f"{inc_id} ({iname}, RISK={iscore})", "incharge")
            if srv:
                reg_raw(srv, "org", f"{srv} (Service Org)", "org")
        if c["patient"]:
            reg_raw("PAT_" + c["patient"], "person", f"Patient {c['patient']}", "patient")

    shuffled = list(raw_ids)
    rng.shuffle(shuffled)
    anon = {raw: f"n:{idx:04d}" for idx, raw in enumerate(shuffled, 1)}

    # Build streaming rows:
    # - t = 0..239: first 4x60 baseline built from normal background claims (first 60% of timeline)
    # - t = 240..500: evaluation window containing C4377 ($9.98M) and C96545 ($9.71M) plus concurrent normal claims
    events = []
    ev_seq = 0

    def emit(known, at, end, source, op, x="", r="", y="", ref=""):
        nonlocal ev_seq
        ev_seq += 1
        events.append((known, ev_seq, dict(id=f"g{ev_seq:04d}", known=str(known), at=str(at), end=str(end), source=source, op=op, x=x, r=r, y=y, ref=ref)))

    # Emit kinds at t=0
    first_seen: dict[str, int] = {}
    for raw in sorted(raw_ids, key=lambda k: anon[k]):
        k_str = raw_meta[raw][0]
        emit(0, 0, 0, "src_policy_core", "kind", anon[raw], "", k_str)
        first_seen[anon[raw]] = 0

    # Place normal background claims across 0..480 and ring claims in 245..460 preserving chronological order
    bg_claims = [c for c in claims if c["pid"] not in ring_phs]
    ring_claims = [c for c in claims if c["pid"] in ring_phs]

    for idx, c in enumerate(bg_claims):
        t = int(10 + (idx / max(1, len(bg_claims))) * 460)
        tier = "VAL_EXTREME" if c["charge"] >= 1_000_000 else "VAL_ROUTINE"
        emit(t, t, t, "src_claim_intake", "edge", anon[c["pid"]], "sends", anon[c["cid"]])
        emit(t, t, t, "src_claim_intake", "edge", anon[c["cid"]], "state", anon[tier])
        if c["inc"]:
            emit(t, t, t, "src_medical_his", "edge", anon[c["cid"]], "assigned_to", anon[c["inc"]])

    # Also record PH3759's legitimate small historical claims in baseline (t=20, 80, 140, 200) if present,
    # and extreme claims C4377 & C96545 in evaluation window
    ring_small = [c for c in ring_claims if c["charge"] < 1_000_000]
    ring_extreme = [c for c in ring_claims if c["charge"] >= 1_000_000]
    for idx, c in enumerate(ring_small):
        t = 15 + (idx % 4) * 60 + (idx // 4) * 5
        if t > 235:
            t = 245 + (idx * 7) % 180
        emit(t, t, t, "src_claim_intake", "edge", anon[c["pid"]], "sends", anon[c["cid"]])
        emit(t, t, t, "src_claim_intake", "edge", anon[c["cid"]], "state", anon["VAL_ROUTINE"])
        if c["inc"]:
            emit(t, t, t, "src_medical_his", "edge", anon[c["cid"]], "assigned_to", anon[c["inc"]])
        if c["patient"]:
            emit(t, t, t, "src_medical_his", "edge", anon[c["cid"]], "affects", anon["PAT_" + c["patient"]])

    # Emit real background POLICYHOLDER_CONNECTION edges across baseline t=10..230
    bg_conns = [(a, b) for a, b, _ in conns if a in sampled_bg and b in sampled_bg]
    for idx, (a, b) in enumerate(bg_conns):
        t = 12 + (idx % 4) * 60 + (idx // 4) * 4
        if t <= 235:
            emit(t, t, t, "src_channel_device", "edge", anon[a], "contacts", anon[b])
    # Also include real contacts from sampled_bg to their dataset associates in baseline so contacts channel is warm
    ext_conns = [(a, b) for a, b, _ in conns if (a in sampled_bg) != (b in sampled_bg) and a not in ring_phs and b not in ring_phs][:16]
    for idx, (a, b) in enumerate(ext_conns):
        for p in (a, b):
            if p not in anon:
                name, score, hr = ph_meta.get(p, (p, 0, 0))
                anon[p] = f"n:{len(anon) + 1:04d}"
                raw_meta[p] = ("person", f"{p} ({name}, RISK={score}, HR={hr})", "bg_associate")
                raw_ids.append(p)
                first_seen[anon[p]] = 0
                emit(0, 0, 0, "src_policy_core", "kind", anon[p], "", "person")
        t = 15 + (idx % 4) * 60 + (idx // 4) * 5
        emit(t, t, t, "src_channel_device", "edge", anon[a], "contacts", anon[b])

    gold_rows = []
    # Emit real POLICYHOLDER_CONNECTION edges for PH3759 ring from channel_device at t=265
    for a, b, _lvl in conns:
        if a in ring_phs and b in ring_phs:
            emit(265, 265, 265, "src_channel_device", "edge", anon[a], "contacts", anon[b])

    for idx, c in enumerate(ring_extreme):
        t = 270 + idx * 18
        emit(t, t, t, "src_claim_intake", "edge", anon[c["pid"]], "sends", anon[c["cid"]])
        emit(t, t, t, "src_claim_intake", "edge", anon[c["cid"]], "state", anon["VAL_EXTREME"])
        if c["inc"]:
            emit(t, t, t, "src_medical_his", "edge", anon[c["cid"]], "assigned_to", anon[c["inc"]])
        if c["patient"]:
            emit(t, t, t, "src_medical_his", "edge", anon[c["cid"]], "affects", anon["PAT_" + c["patient"]])
        gold_rows.append(
            dict(
                case="claims_stream",
                target=anon[c["cid"]],
                kind="claim",
                earliest=str(t),
                deadline=str(t + 48),
                amount=str(int(round(c["charge"]))),
                ring_id="R_C4377",
            )
        )

    gold_rows.append(
        dict(
            case="claims_stream",
            target=anon["PH3759"],
            kind="person",
            earliest="265",
            deadline="336",
            amount="0",
            ring_id="R_C4377",
        )
    )

    events.sort(key=lambda item: (item[0], item[1]))
    with open(out_case_dir / "claims_stream.csv", "w", encoding="utf8", newline="") as f:
        w = csv.DictWriter(f, fieldnames="id known at end source op x r y ref".split())
        w.writeheader()
        for _, _, row in events:
            w.writerow(row)

    with open(out_case_dir / "entities.csv", "w", encoding="utf8", newline="") as f:
        w = csv.DictWriter(f, fieldnames="anon_id kind label_internal first_seen role_or_ring notes".split())
        w.writeheader()
        for raw in sorted(raw_ids, key=lambda k: anon[k]):
            kind, label, role = raw_meta[raw]
            w.writerow(dict(anon_id=anon[raw], kind=kind, label_internal=label, first_seen=first_seen[anon[raw]], role_or_ring=role, notes="Converted from IBM/Aliyun GDB public dataset"))

    with open(out_case_dir / "sealed-gold.csv", "w", encoding="utf8", newline="") as f:
        w = csv.DictWriter(f, fieldnames="case target kind earliest deadline amount ring_id".split())
        w.writeheader()
        for r in gold_rows:
            w.writerow(r)

    with open(out_case_dir / "notes.csv", "w", encoding="utf8", newline="") as f:
        w = csv.DictWriter(f, fieldnames="id source_locator what_was_observable ambiguity unmapped_reason".split())
        w.writeheader()
        w.writerow(
            dict(
                id="note01",
                source_locator="IBM/analyzing-insurance-claims-using-ibm-db2-graph",
                what_was_observable=f"Extracted real PH3759/C4377 ring ({len(ring_claims)} claims) mixed with {len(sampled_bg)} real normal policyholders ({len(bg_claims)} claims).",
                ambiguity="RISK_SCORE, HIGH_RISK, and CLAIM_SIMILARITY stripped; all IDs randomly anonymized.",
                unmapped_reason="zero_seed_zero_score_conversion",
            )
        )

    meta = {
        "test_id": out_case_dir.name,
        "title": "IBM / Aliyun GDB Public Insurance Dataset (PH3759 / C4377 Zero-Seed Slice)",
        "design_fingerprint": fingerprint(),
        "source_dataset": "https://github.com/IBM/analyzing-insurance-claims-using-ibm-db2-graph",
    }
    (out_case_dir / "case_meta.json").write_text(json.dumps(meta, ensure_ascii=False, indent=2) + "\n", encoding="utf8")
    print(f"Converted IBM/Aliyun dataset to {out_case_dir}: {len(events)} rows, {len(raw_ids)} entities, {len(ring_extreme)} extreme target claims.")


def main():
    p = argparse.ArgumentParser()
    p.add_argument("--src", type=Path, required=True, help="Path to IBM dataset data/ directory")
    p.add_argument("--out", type=Path, default=ROOT / "cases/aliyun-gdb-public")
    p.add_argument("--bg", type=int, default=45)
    p.add_argument("--seed", type=int, default=42)
    a = p.parse_args()
    convert_ibm_dataset(a.src, a.out, bg_policyholders=a.bg, seed=a.seed)


if __name__ == "__main__":
    main()
