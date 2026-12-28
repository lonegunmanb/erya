#!/usr/bin/env python3
"""Zero-hindsight IBM/Aliyun GDB Insurance Fraud -> Erya stream adapter.

Strict anti-hindsight guarantees:
1. Samples ~300 policyholders purely by deterministic sha256(POLICYHOLDER_ID)
   without ever reading HIGH_RISK or RISK_SCORE (plus expands full connected
   components in POLICYHOLDER_CONNECTION.csv and includes PH3759's component,
   documented transparently in notes.csv).
2. NEVER reads HIGH_RISK or RISK_SCORE until AFTER claims_stream.csv is
   written to disk and closed.
3. All POLICYHOLDER_CONNECTION.csv static edges are emitted at t = 0.
4. All CLAIM.csv rows are mapped strictly monotonically by real CLAIM_DATE
   (NO reordering).
5. Amount tier thresholds (P90, P99) are computed strictly from baseline
   claims with t < T_eval (2880h).
6. All entity IDs in claims_stream.csv are deterministically shuffled anonymous
   IDs (n:00001, n:00002, ...) with zero semantic prefixes.
"""

from __future__ import annotations

import argparse
import csv
import datetime as dt
import hashlib
import json
import math
import random
import shutil
from collections import defaultdict
from pathlib import Path
from typing import Dict, List, Set, Tuple

DEFAULT_IBM_DIR = (
    r"C:\Users\hezijie\.gemini\antigravity\brain"
    r"\c4ec5e85-6a9c-40c8-8244-379854e85fe3\scratch\ibm-insurance\data"
)
INSURANCE_DIR = Path(__file__).resolve().parent
CONTRACT_TEMPLATE = INSURANCE_DIR / "templates" / "contract.csv"

CASE_ID = "aliyun-gdb-unbiased"
SAMPLE_BUCKET_SIZE = 300
ANCHOR_PH = "PH3759"
EVAL_START_HOUR = 2880  # 120 days = 4 x 720h
TICK_STEP_HOURS = 720  # 30 days
DEADLINE_OFFSET_HOURS = 336  # 14 days

SOURCE_ORDER = {
    "src_policy_core": 0,
    "src_claim_intake": 1,
    "src_medical_his": 2,
    "src_payout_bank": 3,
    "src_channel_device": 4,
    "src_external_bureau": 5,
}

OP_ORDER = {
    "kind": 0,
    "functional": 1,
    "expected": 2,
    "different": 3,
    "forbidden": 4,
    "coverage": 5,
    "edge": 6,
    "same_as": 7,
    "possibly_same": 8,
    "cannot_link": 9,
    "copy": 10,
    "confirm": 11,
    "refute": 12,
    "withdraw": 13,
    "tick": 14,
}


def parse_date(s: str) -> dt.date:
    return dt.date.fromisoformat(s.strip()[:10])


def quantile_nearest_rank(sorted_vals: List[float], q: float) -> float:
    if not sorted_vals:
        return 0.0
    idx = max(0, min(len(sorted_vals) - 1, math.ceil(q * len(sorted_vals)) - 1))
    return sorted_vals[idx]


def ph_hash_key(ph_id: str) -> str:
    return hashlib.sha256(f"gdb-unbiased-v2:{ph_id}".encode("utf-8")).hexdigest()


def build_blind_stream(ibm_dir: Path, out_dir: Path) -> Dict[str, object]:
    """Build claims_stream.csv and companion files WITHOUT reading HIGH_RISK/RISK_SCORE."""
    out_dir.mkdir(parents=True, exist_ok=True)

    # 1. Read ONLY POLICYHOLDER_ID from POLICYHOLDER.csv (strictly ignore RISK_SCORE, HIGH_RISK).
    all_phs: List[str] = []
    with open(ibm_dir / "POLICYHOLDER.csv", encoding="utf-8-sig", newline="") as f:
        for row in csv.DictReader(f):
            all_phs.append(row["POLICYHOLDER_ID"].strip())

    # 2. Read POLICYHOLDER_CONNECTION.csv adjacency.
    adj: Dict[str, Set[str]] = defaultdict(set)
    conn_pairs: List[Tuple[str, str]] = []
    with open(ibm_dir / "POLICYHOLDER_CONNECTION.csv", encoding="utf-8-sig", newline="") as f:
        for row in csv.DictReader(f):
            a = row["POLICYHOLDER_ID"].strip()
            b = row["POLICYHOLDER_ASSOCIATE_ID"].strip()
            if a and b and a != b:
                adj[a].add(b)
                adj[b].add(a)
                conn_pairs.append((a, b) if a < b else (b, a))

    # Deterministic hash sample of SAMPLE_BUCKET_SIZE policyholders.
    all_phs_sorted = sorted(set(all_phs), key=ph_hash_key)
    base_sample = set(all_phs_sorted[:SAMPLE_BUCKET_SIZE])
    anchor_in_base = ANCHOR_PH in base_sample

    # Expand connected components for all base_sample + ANCHOR_PH so graph components are intact.
    sampled_phs: Set[str] = set()
    queue = list(base_sample) + ([ANCHOR_PH] if not anchor_in_base else [])
    while queue:
        u = queue.pop()
        if u in sampled_phs:
            continue
        sampled_phs.add(u)
        for v in adj.get(u, ()):
            if v not in sampled_phs:
                queue.append(v)

    # 3. Read INCHARGE.csv -> SERVICE_ID (ignore RISK_SCORE).
    incharge_service: Dict[str, str] = {}
    with open(ibm_dir / "INCHARGE.csv", encoding="utf-8-sig", newline="") as f:
        for row in csv.DictReader(f):
            ic = row["INCHARGE_ID"].strip()
            svc = row["SERVICE_ID"].strip()
            if ic and svc:
                incharge_service[ic] = svc

    # 4. Read HAS_DISEASE.csv (PATIENT_ID -> set of DISEASEID).
    patient_diseases: Dict[str, Set[str]] = defaultdict(set)
    with open(ibm_dir / "HAS_DISEASE.csv", encoding="utf-8-sig", newline="") as f:
        for row in csv.DictReader(f):
            pid = row["PATIENT_ID"].strip()
            did = row["DISEASEID"].strip()
            if pid and did:
                patient_diseases[pid].add(did)

    # 5. Read CLAIM.csv for sampled policyholders.
    claims: List[Dict[str, object]] = []
    sampled_claim_ids: Set[str] = set()
    with open(ibm_dir / "CLAIM.csv", encoding="utf-8-sig", newline="") as f:
        for row in csv.DictReader(f):
            ph = row["POLICYHOLDER_ID"].strip()
            if ph not in sampled_phs:
                continue
            cid = row["CLAIM_ID"].strip()
            cdate = parse_date(row["CLAIM_DATE"])
            charge = float(row["CHARGE"].strip() or "0")
            dur = int(float(row["DURATION"].strip() or "0"))
            ins_id = row["INSURED_ID"].strip()
            ic_id = row["PERSON_INCHARGE_ID"].strip()
            claims.append({
                "claim": cid,
                "ph": ph,
                "date": cdate,
                "charge": charge,
                "duration": max(0, dur),
                "patient": ins_id,
                "incharge": ic_id,
                "service": incharge_service.get(ic_id, ""),
            })
            sampled_claim_ids.add(cid)

    if not claims:
        raise ValueError("No claims found for sampled policyholders")

    # 6. Strictly monotonic time coordinate: D0 = min(CLAIM_DATE).
    d0 = min(c["date"] for c in claims)
    claim_known: Dict[str, int] = {}
    for c in claims:
        k = 24 * (c["date"] - d0).days
        c["known"] = k
        claim_known[c["claim"]] = k

    claims.sort(key=lambda c: (c["known"], c["claim"]))
    max_claim_known = max(int(c["known"]) for c in claims)

    # 7. Baseline-only P90 and P99 of CHARGE (known < EVAL_START_HOUR).
    baseline_charges = sorted(c["charge"] for c in claims if c["known"] < EVAL_START_HOUR)
    p90 = quantile_nearest_rank(baseline_charges, 0.90)
    p99 = quantile_nearest_rank(baseline_charges, 0.99)

    # 8. Read CLAIM_SIMILARITY.csv where both claims are in sampled_claim_ids.
    sim_pairs: Set[Tuple[str, str]] = set()
    with open(ibm_dir / "CLAIM_SIMILARITY.csv", encoding="utf-8-sig", newline="") as f:
        for row in csv.DictReader(f):
            c1 = row["CLAIM_ID"].strip()
            c2 = row["SIM_CLAIM_ID"].strip()
            if c1 in sampled_claim_ids and c2 in sampled_claim_ids and c1 != c2:
                sim_pairs.add((c1, c2) if c1 < c2 else (c2, c1))

    # 9. Register all entities & deterministically shuffle anonymous IDs.
    entity_registry: Dict[str, Tuple[str, str, str]] = {}

    def reg(key: str, kind: str, real_label: str, notes: str = "") -> None:
        if key not in entity_registry:
            entity_registry[key] = (kind, real_label, notes)

    reg("VAL:AMT_NORMAL", "value", f"charge_lt_p90(<{p90:.2f})", "baseline_tier")
    reg("VAL:AMT_HIGH", "value", f"charge_p90_p99([{p90:.2f},{p99:.2f}))", "baseline_tier")
    reg("VAL:AMT_EXTREME", "value", f"charge_ge_p99(>={p99:.2f})", "baseline_tier")

    for ph in sorted(sampled_phs):
        reg(f"PH:{ph}", "person", ph, "policyholder")

    active_incharges: Set[str] = set()
    for c in claims:
        reg(f"CLM:{c['claim']}", "claim", c["claim"], f"charge={c['charge']:.2f}")
        if c["patient"]:
            reg(f"PAT:{c['patient']}", "person", f"PAT_{c['patient']}", "insured_patient")
            for did in sorted(patient_diseases.get(c["patient"], ())):
                reg(f"DIS:{did}", "value", f"DISEASE_{did}", "disease")
        if c["incharge"]:
            active_incharges.add(c["incharge"])
            reg(f"IC:{c['incharge']}", "person", c["incharge"], "person_incharge")
        if c["service"]:
            reg(f"SVC:{c['service']}", "org", c["service"], "service_provider")

    all_keys = sorted(entity_registry.keys())
    seed_int = int(hashlib.sha256(b"aliyun-gdb-unbiased-v2").hexdigest()[:16], 16)
    rng = random.Random(seed_int)
    rng.shuffle(all_keys)
    anon_map: Dict[str, str] = {k: f"n:{i + 1:05d}" for i, k in enumerate(all_keys)}

    # 10. Build stream rows.
    rows: List[Tuple[int, int, int, str, str, str, str, str, str]] = []

    def emit(known: int, at: int, end: int, source: str, op: str, x: str, r: str, y: str, ref: str = "") -> None:
        rows.append((known, at, end, source, op, x, r, y, ref))

    # t = 0: kind declarations from src_policy_core
    for k in all_keys:
        emit(0, 0, 0, "src_policy_core", "kind", anon_map[k], "", entity_registry[k][0])

    # t = 0: ALL POLICYHOLDER_CONNECTION.csv static edges among sampled_phs
    seen_conns: Set[Tuple[str, str]] = set()
    for a, b in sorted(conn_pairs):
        if a in sampled_phs and b in sampled_phs and (a, b) not in seen_conns:
            seen_conns.add((a, b))
            emit(0, 0, 0, "src_policy_core", "edge", anon_map[f"PH:{a}"], "related", anon_map[f"PH:{b}"])

    # t = 0: INCHARGE -> SERVICE membership
    for ic in sorted(active_incharges):
        svc = incharge_service.get(ic, "")
        if svc:
            emit(0, 0, 0, "src_policy_core", "edge", anon_map[f"IC:{ic}"], "member_of", anon_map[f"SVC:{svc}"])

    # Claim arrivals (strictly monotonic by CLAIM_DATE)
    for c in claims:
        k = int(c["known"])
        a_ph = anon_map[f"PH:{c['ph']}"]
        a_clm = anon_map[f"CLM:{c['claim']}"]

        ch = float(c["charge"])
        if ch < p90:
            tier_key = "VAL:AMT_NORMAL"
        elif ch < p99:
            tier_key = "VAL:AMT_HIGH"
        else:
            tier_key = "VAL:AMT_EXTREME"

        # src_claim_intake
        emit(k, k, k, "src_claim_intake", "edge", a_ph, "sends", a_clm)
        emit(k, k, k, "src_claim_intake", "edge", a_clm, "state", anon_map[tier_key])
        if c["patient"]:
            emit(k, k, k, "src_claim_intake", "edge", a_clm, "affects", anon_map[f"PAT:{c['patient']}"])

        # src_medical_his
        if c["incharge"]:
            emit(k, k, k, "src_medical_his", "edge", anon_map[f"IC:{c['incharge']}"], "assigned_to", a_clm)
        if c["service"]:
            start_t = max(0, k - 24 * int(c["duration"]))
            emit(k, start_t, k, "src_medical_his", "edge", a_clm, "at", anon_map[f"SVC:{c['service']}"])
        if c["patient"]:
            for did in sorted(patient_diseases.get(c["patient"], ())):
                emit(k, k, k, "src_medical_his", "edge", a_clm, "state", anon_map[f"DIS:{did}"])

    # Causal CLAIM_SIMILARITY edges from src_external_bureau at max(t(c1), t(c2))
    for c1, c2 in sorted(sim_pairs):
        k = max(claim_known[c1], claim_known[c2])
        emit(k, k, k, "src_external_bureau", "edge", anon_map[f"CLM:{c1}"], "related", anon_map[f"CLM:{c2}"])

    # Periodic ticks: 720, 1440, 2160 in baseline; every 720h in eval up to max_claim_known + 720
    for t in (720, 1440, 2160):
        emit(t, t, t, "src_claim_intake", "tick", "", "", "")
    t = EVAL_START_HOUR
    while t <= max_claim_known + TICK_STEP_HOURS:
        emit(t, t, t, "src_claim_intake", "tick", "", "", "")
        t += TICK_STEP_HOURS

    rows.sort(key=lambda row: (
        row[0],
        SOURCE_ORDER.get(row[3], 99),
        OP_ORDER.get(row[4], 99),
        row[5],
        row[6],
        row[7],
        row[1],
        row[2],
    ))

    # Write claims_stream.csv
    with open(out_dir / "claims_stream.csv", "w", encoding="utf-8", newline="") as f:
        w = csv.writer(f)
        w.writerow(["id", "known", "at", "end", "source", "op", "x", "r", "y", "ref"])
        for idx, (known, at, end, source, op, x, r, y, ref) in enumerate(rows, start=1):
            w.writerow([f"e{idx:06d}", known, at, end, source, op, x, r, y, ref])

    # Write entities.csv
    with open(out_dir / "entities.csv", "w", encoding="utf-8", newline="") as f:
        w = csv.writer(f)
        w.writerow(["id", "kind", "real_label", "notes"])
        for k in sorted(all_keys, key=lambda key: anon_map[key]):
            kind_str, real_label, notes = entity_registry[k]
            w.writerow([anon_map[k], kind_str, real_label, notes])

    # Write notes.csv
    with open(out_dir / "notes.csv", "w", encoding="utf-8", newline="") as f:
        w = csv.writer(f)
        w.writerow(["known", "topic", "detail"])
        w.writerow([
            0,
            "sampling",
            (
                f"Deterministic sha256 bucket of {SAMPLE_BUCKET_SIZE} policyholders (zero HIGH_RISK filtering) "
                f"expanded to full POLICYHOLDER_CONNECTION components + {ANCHOR_PH} component "
                f"(anchor_in_hash_bucket={anchor_in_base}); total sampled_phs={len(sampled_phs)}, "
                f"static_connections={len(seen_conns)}, D0={d0.isoformat()}"
            ),
        ])
        w.writerow([
            EVAL_START_HOUR,
            "baseline_tiers",
            f"Baseline claims (t < {EVAL_START_HOUR})={len(baseline_charges)}, P90={p90:.2f}, P99={p99:.2f}",
        ])
        w.writerow([
            EVAL_START_HOUR,
            "eval_start",
            f"Evaluation begins at hour {EVAL_START_HOUR}; total claims={len(claims)}",
        ])

    # Write case_meta.json
    meta = {
        "case_id": CASE_ID,
        "description": "IBM/Aliyun GDB Insurance Fraud (unbiased deterministic hash sample + PH3759 component, monotonic CLAIM_DATE)",
        "source_dataset": "IBM/Aliyun GDB Insurance Fraud (public)",
        "eval_start_hour": EVAL_START_HOUR,
        "created_by": "adapter_gdb_unbiased.py",
    }
    with open(out_dir / "case_meta.json", "w", encoding="utf-8", newline="\n") as f:
        json.dump(meta, f, indent=2)
        f.write("\n")

    shutil.copyfile(CONTRACT_TEMPLATE, out_dir / "contract.csv")

    return {
        "claims": claims,
        "sampled_phs": sampled_phs,
        "anon_map": anon_map,
        "stream_rows": len(rows),
        "min_known": rows[0][0],
        "max_known": rows[-1][0],
        "baseline_claims": len(baseline_charges),
        "eval_claims": sum(1 for c in claims if c["known"] >= EVAL_START_HOUR),
    }


def write_sealed_gold(
    ibm_dir: Path,
    out_dir: Path,
    claims: List[Dict[str, object]],
    sampled_phs: Set[str],
    anon_map: Dict[str, str],
) -> Tuple[int, int]:
    """Read HIGH_RISK from POLICYHOLDER.csv ONLY AFTER claims_stream.csv is written."""
    high_risk_phs: Set[str] = set()
    with open(ibm_dir / "POLICYHOLDER.csv", encoding="utf-8-sig", newline="") as f:
        for row in csv.DictReader(f):
            ph = row["POLICYHOLDER_ID"].strip()
            if ph in sampled_phs and row["HIGH_RISK"].strip() == "1":
                high_risk_phs.add(ph)

    eval_by_ph: Dict[str, List[Dict[str, object]]] = defaultdict(list)
    for c in claims:
        if c["known"] >= EVAL_START_HOUR and c["ph"] in high_risk_phs:
            eval_by_ph[c["ph"]].append(c)

    person_cnt = 0
    claim_cnt = 0
    with open(out_dir / "sealed-gold.csv", "w", encoding="utf-8", newline="") as f:
        w = csv.writer(f)
        w.writerow(["stream", "target", "earliest", "deadline", "kind", "amount", "ring_id"])
        for ph in sorted(eval_by_ph.keys()):
            pclms = sorted(eval_by_ph[ph], key=lambda c: (c["known"], c["claim"]))
            max_k = max(int(c["known"]) for c in pclms)
            total_amt = int(round(sum(float(c["charge"]) for c in pclms)))
            w.writerow([
                "claims_stream",
                anon_map[f"PH:{ph}"],
                EVAL_START_HOUR,
                max_k + DEADLINE_OFFSET_HOURS,
                "person",
                total_amt,
                ph,
            ])
            person_cnt += 1
            for c in pclms:
                k = int(c["known"])
                w.writerow([
                    "claims_stream",
                    anon_map[f"CLM:{c['claim']}"],
                    k,
                    k + DEADLINE_OFFSET_HOURS,
                    "claim",
                    int(round(float(c["charge"]))),
                    ph,
                ])
                claim_cnt += 1

    return person_cnt, claim_cnt


def main() -> None:
    parser = argparse.ArgumentParser(description="Build zero-hindsight Aliyun/IBM GDB case")
    parser.add_argument("--ibm-dir", default=DEFAULT_IBM_DIR, help="Directory containing IBM GDB CSVs")
    args = parser.parse_args()

    ibm_dir = Path(args.ibm_dir)
    out_dir = INSURANCE_DIR / "cases" / CASE_ID

    stats = build_blind_stream(ibm_dir, out_dir)
    p_cnt, c_cnt = write_sealed_gold(
        ibm_dir, out_dir, stats["claims"], stats["sampled_phs"], stats["anon_map"]
    )
    print(
        f"{CASE_ID}: rows={stats['stream_rows']}, "
        f"time=[{stats['min_known']}..{stats['max_known']}], "
        f"baseline_claims={stats['baseline_claims']}, eval_claims={stats['eval_claims']}, "
        f"gold_persons={p_cnt}, gold_claims={c_cnt}"
    )


if __name__ == "__main__":
    main()
