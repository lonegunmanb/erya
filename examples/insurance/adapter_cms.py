#!/usr/bin/env python3
"""Zero-hindsight CMS Medicare Inpatient Fraud -> Erya stream adapter.

Strict anti-hindsight guarantees:
1. Slices blindly by Train_Beneficiary.csv `State` column (34, 39, 11).
2. NEVER reads banned annual summary columns:
   IPAnnualReimbursementAmt, IPAnnualDeductibleAmt,
   OPAnnualReimbursementAmt, OPAnnualDeductibleAmt.
3. NEVER opens Train_Label.csv until AFTER claims_stream.csv is written to disk.
4. Empirical Q90/Q98 amount tiers are computed strictly from baseline claims
   with t(DischargeDt) < 2880.
5. All entity IDs in claims_stream.csv are deterministically shuffled anonymous
   IDs (n:00001, n:00002, ...) with zero semantic prefixes.
"""

from __future__ import annotations

import argparse
import csv
import datetime as dt
import hashlib
import json
import math
import os
import random
import shutil
from collections import defaultdict
from pathlib import Path
from typing import Dict, List, Set, Tuple

DEFAULT_CMS_DIR = (
    r"C:\Users\hezijie\.gemini\antigravity\brain"
    r"\c4ec5e85-6a9c-40c8-8244-379854e85fe3\scratch\cms-data"
)
INSURANCE_DIR = Path(__file__).resolve().parent
CONTRACT_TEMPLATE = INSURANCE_DIR / "templates" / "contract.csv"

EVAL_START_HOUR = 2880  # 120 days = 4 x 720h
DEADLINE_OFFSET_HOURS = 336  # 14 days

BANNED_COLUMNS = frozenset({
    "IPAnnualReimbursementAmt",
    "IPAnnualDeductibleAmt",
    "OPAnnualReimbursementAmt",
    "OPAnnualDeductibleAmt",
})

STATE_CASES = [
    ("34", "cms-state34-dev", "CMS Medicare Inpatient Fraud (State 34 - dev slice)"),
    ("39", "cms-state39-holdout", "CMS Medicare Inpatient Fraud (State 39 - holdout slice)"),
    ("11", "cms-state11-holdout", "CMS Medicare Inpatient Fraud (State 11 - holdout slice)"),
]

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


def clean_opt(s: str) -> str:
    v = s.strip()
    if not v or v.upper() == "NA":
        return ""
    return v


def quantile_nearest_rank(sorted_vals: List[float], q: float) -> float:
    if not sorted_vals:
        return 0.0
    idx = max(0, min(len(sorted_vals) - 1, math.ceil(q * len(sorted_vals)) - 1))
    return sorted_vals[idx]


def build_blind_stream(
    cms_dir: Path,
    state_code: str,
    case_id: str,
    description: str,
    out_dir: Path,
) -> Dict[str, object]:
    """Build claims_stream.csv, entities.csv, notes.csv, case_meta.json, contract.csv.

    This function NEVER touches Train_Label.csv and NEVER reads BANNED_COLUMNS.
    """
    out_dir.mkdir(parents=True, exist_ok=True)

    # 1. Read Train_Beneficiary.csv (ONLY BeneID, State, DOD).
    bene_dod: Dict[str, str] = {}
    state_benes: Set[str] = set()
    with open(cms_dir / "Train_Beneficiary.csv", encoding="utf-8-sig", newline="") as f:
        reader = csv.DictReader(f)
        for row in reader:
            if row["State"].strip() != state_code:
                continue
            bid = row["BeneID"].strip()
            state_benes.add(bid)
            dod = clean_opt(row["DOD"])
            if dod:
                bene_dod[bid] = dod

    # 2. Read Train_Inpatient.csv for beneficiaries in this state.
    claims: List[Dict[str, object]] = []
    with open(cms_dir / "Train_Inpatient.csv", encoding="utf-8-sig", newline="") as f:
        reader = csv.DictReader(f)
        for row in reader:
            bid = row["BeneID"].strip()
            if bid not in state_benes:
                continue
            adm_d = parse_date(row["AdmissionDt"])
            dis_d = parse_date(row["DischargeDt"])
            amt = float(row["InscClaimAmtReimbursed"].strip() or "0")
            drg = clean_opt(row["DiagnosisGroupCode"])
            diag1 = clean_opt(row["ClmDiagnosisCode_1"])
            primary_diag = f"DRG:{drg}" if drg else (f"DIAG:{diag1}" if diag1 else "")
            proc1 = clean_opt(row["ClmProcedureCode_1"])
            physicians: List[str] = []
            for col in ("AttendingPhysician", "OperatingPhysician"):
                p = clean_opt(row[col])
                if p and p not in physicians:
                    physicians.append(p)
            claims.append({
                "bene": bid,
                "claim": row["ClaimID"].strip(),
                "provider": row["Provider"].strip(),
                "adm_d": adm_d,
                "dis_d": dis_d,
                "amt": amt,
                "primary_diag": primary_diag,
                "proc1": f"PROC:{proc1}" if proc1 else "",
                "physicians": physicians,
            })

    if not claims:
        raise ValueError(f"No inpatient claims found for state {state_code}")

    # 3. Monotonic time coordinate: D0 = min(AdmissionDt) for this state.
    d0 = min(c["adm_d"] for c in claims)
    for c in claims:
        admit_t = 24 * (c["adm_d"] - d0).days
        dis_t = 24 * (c["dis_d"] - d0).days
        if admit_t > dis_t:
            admit_t = dis_t
        c["admit_t"] = admit_t
        c["known"] = dis_t

    # Deterministic chronological order of claims.
    claims.sort(key=lambda c: (c["known"], c["claim"]))

    max_claim_known = max(c["known"] for c in claims)

    # 4. Baseline-only empirical Q90 and Q98 of InscClaimAmtReimbursed (known < 2880).
    baseline_amts = sorted(c["amt"] for c in claims if c["known"] < EVAL_START_HOUR)
    q90 = quantile_nearest_rank(baseline_amts, 0.90)
    q98 = quantile_nearest_rank(baseline_amts, 0.98)

    # 5. Collect all entities & assign deterministically shuffled anonymous IDs.
    # key -> (kind, real_label, notes)
    entity_registry: Dict[str, Tuple[str, str, str]] = {}

    def reg(key: str, kind: str, real_label: str, notes: str = "") -> None:
        if key not in entity_registry:
            entity_registry[key] = (kind, real_label, notes)

    reg("VAL:AMT_NORMAL", "value", f"amt_lt_q90(<{q90:.0f})", "baseline_tier")
    reg("VAL:AMT_HIGH", "value", f"amt_q90_q98([{q90:.0f},{q98:.0f}))", "baseline_tier")
    reg("VAL:AMT_EXTREME", "value", f"amt_ge_q98(>={q98:.0f})", "baseline_tier")

    active_benes: Set[str] = set()
    for c in claims:
        active_benes.add(c["bene"])
        reg(f"BENE:{c['bene']}", "person", c["bene"], "beneficiary")
        reg(f"PRV:{c['provider']}", "org", c["provider"], "provider")
        reg(f"CLM:{c['claim']}", "claim", c["claim"], f"amt={c['amt']:.0f}")
        if c["primary_diag"]:
            reg(f"VAL:{c['primary_diag']}", "value", c["primary_diag"], "primary_diag_or_drg")
        if c["proc1"]:
            reg(f"VAL:{c['proc1']}", "value", c["proc1"], "procedure_1")
        for p in c["physicians"]:
            reg(f"PHY:{p}", "person", p, "physician")

    active_dod_benes = [b for b in sorted(active_benes) if b in bene_dod]
    if active_dod_benes:
        reg("VAL:DECEASED", "value", "DECEASED", "beneficiary_dod")

    all_keys = sorted(entity_registry.keys())
    seed_int = int(hashlib.sha256(f"cms-state-{state_code}-v2".encode("utf-8")).hexdigest()[:16], 16)
    rng = random.Random(seed_int)
    rng.shuffle(all_keys)

    anon_map: Dict[str, str] = {k: f"n:{i + 1:05d}" for i, k in enumerate(all_keys)}

    # Compute max_t including DOD timestamps (clamped >= 0).
    dod_hours: Dict[str, int] = {}
    for b in active_dod_benes:
        dod_t = max(0, 24 * (parse_date(bene_dod[b]) - d0).days)
        dod_hours[b] = dod_t
    max_event_t = max([max_claim_known] + list(dod_hours.values()))
    max_t = max_event_t + DEADLINE_OFFSET_HOURS

    # 6. Build stream rows: (known, at, end, source, op, x, r, y, ref)
    rows: List[Tuple[int, int, int, str, str, str, str, str, str]] = []

    def emit(known: int, at: int, end: int, source: str, op: str, x: str, r: str, y: str, ref: str = "") -> None:
        rows.append((known, at, end, source, op, x, r, y, ref))

    # t = 0: kind declarations + functional("at") from src_policy_core
    for k in all_keys:
        kind_str = entity_registry[k][0]
        emit(0, 0, 0, "src_policy_core", "kind", anon_map[k], "", kind_str)
    emit(0, 0, 0, "src_policy_core", "functional", "", "at", "")

    # Causal tracking for provider `different` and beneficiary-provider history for DOD.
    bene_seen_providers: Dict[str, Set[str]] = defaultdict(set)
    bene_provider_first_known: Dict[str, Dict[str, int]] = defaultdict(dict)
    emitted_diff_pairs: Set[Tuple[str, str]] = set()

    for c in claims:
        known = int(c["known"])
        admit_t = int(c["admit_t"])
        stay_end = max(admit_t, known - 24)

        b_id = c["bene"]
        p_id = c["provider"]
        clm_id = c["claim"]

        a_bene = anon_map[f"BENE:{b_id}"]
        a_prov = anon_map[f"PRV:{p_id}"]
        a_clm = anon_map[f"CLM:{clm_id}"]

        # Causal different(P1, P2) whenever beneficiary visits a new provider P2.
        for prev_p in sorted(bene_seen_providers[b_id]):
            if prev_p != p_id:
                pair = (prev_p, p_id) if prev_p < p_id else (p_id, prev_p)
                if pair not in emitted_diff_pairs:
                    emitted_diff_pairs.add(pair)
                    emit(
                        known, known, known,
                        "src_policy_core", "different",
                        anon_map[f"PRV:{pair[0]}"], "", anon_map[f"PRV:{pair[1]}"],
                    )
        bene_seen_providers[b_id].add(p_id)
        if p_id not in bene_provider_first_known[b_id]:
            bene_provider_first_known[b_id][p_id] = known

        # Amount tier
        amt = float(c["amt"])
        if amt < q90:
            tier_key = "VAL:AMT_NORMAL"
        elif amt < q98:
            tier_key = "VAL:AMT_HIGH"
        else:
            tier_key = "VAL:AMT_EXTREME"

        # src_claim_intake
        emit(known, known, known, "src_claim_intake", "edge", a_prov, "sends", a_clm)
        emit(known, known, known, "src_claim_intake", "edge", a_clm, "state", anon_map[tier_key])
        emit(known, known, known, "src_claim_intake", "edge", a_clm, "affects", a_bene)

        # src_medical_his
        emit(known, admit_t, stay_end, "src_medical_his", "edge", a_bene, "at", a_prov)
        if c["primary_diag"]:
            emit(known, known, known, "src_medical_his", "edge", a_clm, "state", anon_map[f"VAL:{c['primary_diag']}"])
        if c["proc1"]:
            emit(known, known, known, "src_medical_his", "edge", a_clm, "state", anon_map[f"VAL:{c['proc1']}"])

        # src_external_bureau
        for phys in c["physicians"]:
            a_phys = anon_map[f"PHY:{phys}"]
            emit(known, admit_t, known, "src_external_bureau", "edge", a_prov, "uses", a_phys)
            emit(known, known, known, "src_external_bureau", "edge", a_phys, "uses", a_clm)

    # DOD events (strictly causal: only forbid providers already visited at or before dod_t)
    if active_dod_benes:
        a_deceased = anon_map["VAL:DECEASED"]
        for b_id in active_dod_benes:
            dod_t = dod_hours[b_id]
            a_bene = anon_map[f"BENE:{b_id}"]
            emit(dod_t, dod_t, dod_t, "src_policy_core", "edge", a_bene, "state", a_deceased)
            for p_id, first_k in sorted(bene_provider_first_known[b_id].items()):
                if first_k <= dod_t:
                    emit(
                        dod_t, dod_t, max_t,
                        "src_policy_core", "forbidden",
                        a_bene, "at", anon_map[f"PRV:{p_id}"],
                    )

    # Periodic ticks: 720, 1440, 2160 in baseline; every 168h in eval up to max_claim_known + 168
    for t in (720, 1440, 2160):
        emit(t, t, t, "src_claim_intake", "tick", "", "", "")
    t = EVAL_START_HOUR
    while t <= max_claim_known + 168:
        emit(t, t, t, "src_claim_intake", "tick", "", "", "")
        t += 168

    # Sort deterministically by non-decreasing known.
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
    stream_path = out_dir / "claims_stream.csv"
    with open(stream_path, "w", encoding="utf-8", newline="") as f:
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
        w.writerow([0, "slice", f"Blind slice by Train_Beneficiary.State == {state_code}; D0={d0.isoformat()}"])
        w.writerow([0, "banned_columns", "Excluded IPAnnualReimbursementAmt, IPAnnualDeductibleAmt, OPAnnualReimbursementAmt, OPAnnualDeductibleAmt"])
        w.writerow([EVAL_START_HOUR, "baseline_tiers", f"Baseline claims={len(baseline_amts)}, Q90={q90:.2f}, Q98={q98:.2f}"])
        w.writerow([EVAL_START_HOUR, "eval_start", f"Evaluation begins at hour {EVAL_START_HOUR} (120 days); total claims={len(claims)}"])

    # Write case_meta.json
    meta = {
        "case_id": case_id,
        "description": description,
        "source_dataset": "CMS Medicare Inpatient Fraud (public)",
        "eval_start_hour": EVAL_START_HOUR,
        "created_by": "adapter_cms.py",
    }
    with open(out_dir / "case_meta.json", "w", encoding="utf-8", newline="\n") as f:
        json.dump(meta, f, indent=2)
        f.write("\n")

    # Copy contract.csv
    shutil.copyfile(CONTRACT_TEMPLATE, out_dir / "contract.csv")

    return {
        "claims": claims,
        "anon_map": anon_map,
        "stream_rows": len(rows),
        "min_known": rows[0][0],
        "max_known": rows[-1][0],
        "baseline_claims": len(baseline_amts),
        "eval_claims": sum(1 for c in claims if c["known"] >= EVAL_START_HOUR),
    }


def write_sealed_gold(
    cms_dir: Path,
    out_dir: Path,
    claims: List[Dict[str, object]],
    anon_map: Dict[str, str],
) -> Tuple[int, int]:
    """Read Train_Label.csv ONLY AFTER claims_stream.csv is written, and write sealed-gold.csv."""
    fraud_providers: Set[str] = set()
    with open(cms_dir / "Train_Label.csv", encoding="utf-8-sig", newline="") as f:
        for row in csv.DictReader(f):
            if row["PotentialFraud"].strip().lower() == "yes":
                fraud_providers.add(row["Provider"].strip())

    eval_by_prov: Dict[str, List[Dict[str, object]]] = defaultdict(list)
    for c in claims:
        if c["known"] >= EVAL_START_HOUR and c["provider"] in fraud_providers:
            eval_by_prov[c["provider"]].append(c)

    org_count = 0
    claim_count = 0
    with open(out_dir / "sealed-gold.csv", "w", encoding="utf-8", newline="") as f:
        w = csv.writer(f)
        w.writerow(["stream", "target", "earliest", "deadline", "kind", "amount", "ring_id"])
        for prov in sorted(eval_by_prov.keys()):
            pclms = sorted(eval_by_prov[prov], key=lambda c: (c["known"], c["claim"]))
            max_k = max(int(c["known"]) for c in pclms)
            total_amt = int(round(sum(float(c["amt"]) for c in pclms)))
            w.writerow([
                "claims_stream",
                anon_map[f"PRV:{prov}"],
                EVAL_START_HOUR,
                max_k + DEADLINE_OFFSET_HOURS,
                "org",
                total_amt,
                prov,
            ])
            org_count += 1
            for c in pclms:
                k = int(c["known"])
                w.writerow([
                    "claims_stream",
                    anon_map[f"CLM:{c['claim']}"],
                    k,
                    k + DEADLINE_OFFSET_HOURS,
                    "claim",
                    int(round(float(c["amt"]))),
                    prov,
                ])
                claim_count += 1

    return org_count, claim_count


def main() -> None:
    parser = argparse.ArgumentParser(description="Build zero-hindsight CMS Medicare cases")
    parser.add_argument("--cms-dir", default=DEFAULT_CMS_DIR, help="Directory containing CMS CSVs")
    args = parser.parse_args()

    cms_dir = Path(args.cms_dir)
    cases_dir = INSURANCE_DIR / "cases"

    for state_code, case_id, desc in STATE_CASES:
        out_dir = cases_dir / case_id
        stats = build_blind_stream(cms_dir, state_code, case_id, desc, out_dir)
        org_cnt, clm_cnt = write_sealed_gold(
            cms_dir, out_dir, stats["claims"], stats["anon_map"]
        )
        print(
            f"{case_id}: rows={stats['stream_rows']}, "
            f"time=[{stats['min_known']}..{stats['max_known']}], "
            f"baseline_claims={stats['baseline_claims']}, eval_claims={stats['eval_claims']}, "
            f"gold_orgs={org_cnt}, gold_claims={clm_cnt}"
        )


if __name__ == "__main__":
    main()
