#!/usr/bin/env python3
"""Enriched Multi-Source CMS Medicare Inpatient Fraud -> Erya stream adapter.

Builds full-sensor-coverage CMS cases (`cms-state39-enriched`, `cms-state11-enriched`)
preserving 100% of the real CMS inpatient rows from `adapter_cms.py` while adding:
1. Baseline-through-eval `src_payout_bank` (clearing bank accounts) and
   `src_channel_device` (electronic billing terminals) for EVERY hospital.
2. Hard benign traps for good hospitals (`PotentialFraud == "No"`) and families:
   - ~15% Legitimate Hospital Systems (`expected("related")` at t=0 + shared bank & terminal)
   - ~10% Benign Shared 3P IT Gateway (shared terminal only, unregistered, no fraud)
   - ~8% Benign Shared Bank Clearing Processor (shared bank only, unregistered, no fraud)
   - ~3% Good eval claims with a rare-state miscode on `src_medical_his` + 24h `withdraw`
   - ~5% Legitimate 2-person Family Sharing (`expected("related")` at t=0 + shared card)
3. Realistic heterogeneous fraud archetypes for eval-active bad hospitals
   (`PotentialFraud == "Yes"`), partitioned deterministically by hash of ProviderID:
   - ~45% Shell / Kickback Ring (groups of 2-4; ~60% of eval claims route to new
     unregistered shared mule bank + shared outside broker terminal)
   - ~25% Rogue Outside Biller + Shared Mule Account (pairs/triples sharing new
     unregistered mule bank during eval alongside real high-tier/rare-code claims)
   - ~15% Alias / Shell Spin-Off (`same_as` from `src_external_bureau` 24-72h after
     eval alias provider spawns and shares mule bank / concurrent patient billing)
   - ~15% Pure Stealth Upcoding (100% clean on bank & terminal; intentional blind spot)

Strict guarantees:
- NEVER reads banned annual summary columns:
  IPAnnualReimbursementAmt, IPAnnualDeductibleAmt,
  OPAnnualReimbursementAmt, OPAnnualDeductibleAmt.
- Empirical Q90/Q98 amount tiers computed strictly from baseline (t < 2880).
- All entity IDs deterministically shuffled into anonymous `n:00001..n:NNNNN`.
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
from typing import Dict, List, Optional, Set, Tuple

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

ENRICHED_STATE_CASES = [
    (
        "39",
        "cms-state39-enriched",
        "CMS Medicare Inpatient Fraud - Full-Sensor Enriched (State 39)",
    ),
    (
        "11",
        "cms-state11-enriched",
        "CMS Medicare Inpatient Fraud - Full-Sensor Enriched (State 11)",
    ),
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


def hash_u01(salt: str, key: str) -> float:
    digest = hashlib.sha256(f"{salt}:{key}".encode("utf-8")).hexdigest()[:16]
    return int(digest, 16) / float(1 << 64)


def hash_rank_key(salt: str, key: str) -> str:
    return hashlib.sha256(f"{salt}:{key}".encode("utf-8")).hexdigest()


def chunk_into_groups(items: List[str], min_size: int = 2, target_size: int = 3) -> List[List[str]]:
    """Partition `items` into groups of size 2..4 (preferring target_size) with no singletons."""
    n = len(items)
    if n == 0:
        return []
    if n <= target_size:
        return [list(items)]
    groups: List[List[str]] = []
    i = 0
    while i < n:
        rem = n - i
        if rem == 4 and target_size == 3:
            groups.append(items[i : i + 2])
            groups.append(items[i + 2 : i + 4])
            break
        elif rem <= target_size + 1 and rem < target_size + min_size:
            groups.append(items[i:])
            break
        else:
            groups.append(items[i : i + target_size])
            i += target_size
    return groups


def load_fraud_labels(cms_dir: Path) -> Set[str]:
    fraud_providers: Set[str] = set()
    with open(cms_dir / "Train_Label.csv", encoding="utf-8-sig", newline="") as f:
        for row in csv.DictReader(f):
            if row["PotentialFraud"].strip().lower() == "yes":
                fraud_providers.add(row["Provider"].strip())
    return fraud_providers


def build_enriched_case(
    cms_dir: Path,
    state_code: str,
    case_id: str,
    description: str,
    out_dir: Path,
) -> Dict[str, object]:
    out_dir.mkdir(parents=True, exist_ok=True)
    fraud_providers = load_fraud_labels(cms_dir)

    # 1. Read Train_Beneficiary.csv (ONLY BeneID, State, DOD; never BANNED_COLUMNS).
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

    # 3. Monotonic time coordinate: D0 = min(AdmissionDt).
    d0 = min(c["adm_d"] for c in claims)
    for c in claims:
        admit_t = 24 * (c["adm_d"] - d0).days
        dis_t = 24 * (c["dis_d"] - d0).days
        if admit_t > dis_t:
            admit_t = dis_t
        c["admit_t"] = admit_t
        c["known"] = dis_t

    claims.sort(key=lambda c: (c["known"], c["claim"]))
    max_claim_known = max(int(c["known"]) for c in claims)

    # 4. Baseline-only empirical Q90 and Q98 (known < 2880).
    baseline_amts = sorted(float(c["amt"]) for c in claims if int(c["known"]) < EVAL_START_HOUR)
    q90 = quantile_nearest_rank(baseline_amts, 0.90)
    q98 = quantile_nearest_rank(baseline_amts, 0.98)

    # 5. Partition providers into good traps and bad archetypes (deterministic by ProviderID hash).
    all_providers = sorted({str(c["provider"]) for c in claims})
    eval_providers = sorted({str(c["provider"]) for c in claims if int(c["known"]) >= EVAL_START_HOUR})

    good_eval_provs = [p for p in eval_providers if p not in fraud_providers]
    bad_eval_provs = [p for p in eval_providers if p in fraud_providers]

    # Sort good eval providers by deterministic hash of ProviderID.
    good_ranked = sorted(good_eval_provs, key=lambda p: hash_rank_key(f"good-trap-s{state_code}", p))
    n_good = len(good_ranked)
    n_sys = max(2, round(0.15 * n_good))
    n_gw = max(2, round(0.10 * n_good))
    n_clr = max(2, round(0.08 * n_good))

    sys_provs = good_ranked[:n_sys]
    gw_provs = good_ranked[n_sys : n_sys + n_gw]
    clr_provs = good_ranked[n_sys + n_gw : n_sys + n_gw + n_clr]

    sys_groups = chunk_into_groups(sys_provs, min_size=2, target_size=3)
    gw_groups = chunk_into_groups(gw_provs, min_size=2, target_size=3)
    clr_groups = chunk_into_groups(clr_provs, min_size=2, target_size=3)

    # Default bank & terminal assignment for every hospital (baseline through eval).
    prov_default_bank: Dict[str, str] = {p: f"BANK:PROV_{p}" for p in all_providers}
    prov_default_term: Dict[str, str] = {p: f"TERM:PROV_{p}" for p in all_providers}

    # Apply benign traps to good hospitals.
    for gi, grp in enumerate(sys_groups, start=1):
        for p in grp:
            prov_default_bank[p] = f"BANK:HSYS_{gi:02d}"
            prov_default_term[p] = f"TERM:HSYS_{gi:02d}"

    for gi, grp in enumerate(gw_groups, start=1):
        for p in grp:
            prov_default_term[p] = f"TERM:BGW_{gi:02d}"

    for gi, grp in enumerate(clr_groups, start=1):
        for p in grp:
            prov_default_bank[p] = f"BANK:BCLR_{gi:02d}"

    # Sort bad eval providers by deterministic hash of ProviderID -> 45% / 25% / 15% / 15%.
    bad_ranked = sorted(bad_eval_provs, key=lambda p: hash_rank_key(f"bad-arch-s{state_code}", p))
    n_bad = len(bad_ranked)
    n_ring = max(2, round(0.45 * n_bad))
    n_biller = max(2, round(0.25 * n_bad))
    n_alias = max(1, round(0.15 * n_bad))
    # Remainder is pure stealth upcoding (~15%).
    ring_provs = bad_ranked[:n_ring]
    biller_provs = bad_ranked[n_ring : n_ring + n_biller]
    alias_provs = bad_ranked[n_ring + n_biller : n_ring + n_biller + n_alias]
    stealth_provs = bad_ranked[n_ring + n_biller + n_alias :]

    ring_groups = chunk_into_groups(ring_provs, min_size=2, target_size=3)
    biller_groups = chunk_into_groups(biller_provs, min_size=2, target_size=3)

    prov_ring_id: Dict[str, int] = {}
    for gi, grp in enumerate(ring_groups, start=1):
        for p in grp:
            prov_ring_id[p] = gi

    prov_biller_id: Dict[str, int] = {}
    for gi, grp in enumerate(biller_groups, start=1):
        for p in grp:
            prov_biller_id[p] = gi

    alias_prov_set: Set[str] = set(alias_provs)

    # Pre-select eval claims per bad provider for fraud routing so each bad provider
    # in ring/biller/alias gets realistic coverage (and >= 1 eval claim routed).
    eval_claims_by_prov: Dict[str, List[Dict[str, object]]] = defaultdict(list)
    for c in claims:
        if int(c["known"]) >= EVAL_START_HOUR:
            eval_claims_by_prov[str(c["provider"])].append(c)

    ring_routed_claims: Set[str] = set()
    for p in ring_provs:
        pclms = eval_claims_by_prov[p]
        chosen = [
            str(c["claim"])
            for c in pclms
            if hash_u01(f"ring-route-s{state_code}", str(c["claim"])) < 0.60
        ]
        if not chosen and pclms:
            chosen = [str(pclms[0]["claim"])]
        ring_routed_claims.update(chosen)

    biller_routed_claims: Set[str] = set()
    for p in biller_provs:
        pclms = eval_claims_by_prov[p]
        chosen = [
            str(c["claim"])
            for c in pclms
            if float(c["amt"]) >= q90
            or hash_u01(f"biller-route-s{state_code}", str(c["claim"])) < 0.65
        ]
        if not chosen and pclms:
            chosen = [str(pclms[0]["claim"])]
        biller_routed_claims.update(chosen)

    alias_routed_claims: Set[str] = set()
    alias_first_known: Dict[str, int] = {}
    for p in alias_provs:
        pclms = eval_claims_by_prov[p]
        chosen_objs = [
            c
            for c in pclms
            if hash_u01(f"alias-route-s{state_code}", str(c["claim"])) < 0.45
        ]
        if not chosen_objs and pclms:
            chosen_objs = [pclms[0]]
        for c in chosen_objs:
            alias_routed_claims.add(str(c["claim"]))
        if chosen_objs:
            alias_first_known[p] = min(int(c["known"]) for c in chosen_objs)

    # Benign miscodes + withdraw: ~3% of good eval claims.
    good_eval_claims = [
        c
        for c in claims
        if int(c["known"]) >= EVAL_START_HOUR and str(c["provider"]) not in fraud_providers
    ]
    miscode_claims: Set[str] = set()
    for c in good_eval_claims:
        if hash_u01(f"good-miscode-s{state_code}", str(c["claim"])) < 0.03:
            miscode_claims.add(str(c["claim"]))

    # Legitimate family sharing: ~5% of active beneficiaries paired into 2-person households.
    active_benes_sorted = sorted({str(c["bene"]) for c in claims})
    bene_ranked = sorted(
        active_benes_sorted, key=lambda b: hash_rank_key(f"fam-pair-s{state_code}", b)
    )
    n_fam_benes = (round(0.05 * len(bene_ranked)) // 2) * 2
    fam_pairs: List[Tuple[str, str]] = []
    bene_fam_bank: Dict[str, str] = {}
    for fi in range(0, n_fam_benes, 2):
        b1, b2 = sorted((bene_ranked[fi], bene_ranked[fi + 1]))
        fam_pairs.append((b1, b2))
        fam_bank_key = f"BANK:FAM_{fi // 2 + 1:03d}"
        bene_fam_bank[b1] = fam_bank_key
        bene_fam_bank[b2] = fam_bank_key

    # 6. Entity registry & deterministic shuffle into anonymous n:00001..n:NNNNN.
    entity_registry: Dict[str, Tuple[str, str, str]] = {}

    def reg(key: str, kind: str, real_label: str, notes: str = "") -> None:
        if key not in entity_registry:
            entity_registry[key] = (kind, real_label, notes)

    reg("VAL:AMT_NORMAL", "value", f"amt_lt_q90(<{q90:.0f})", "baseline_tier")
    reg("VAL:AMT_HIGH", "value", f"amt_q90_q98([{q90:.0f},{q98:.0f}))", "baseline_tier")
    reg("VAL:AMT_EXTREME", "value", f"amt_ge_q98(>={q98:.0f})", "baseline_tier")

    if miscode_claims:
        reg("VAL:MISCODE_RARE", "value", "MISCODE_RARE_BILLING_ERR", "benign_miscode_value")

    for c in claims:
        reg(f"BENE:{c['bene']}", "person", str(c["bene"]), "beneficiary")
        reg(f"PRV:{c['provider']}", "org", str(c["provider"]), "provider")
        reg(f"CLM:{c['claim']}", "claim", str(c["claim"]), f"amt={float(c['amt']):.0f}")
        if c["primary_diag"]:
            reg(f"VAL:{c['primary_diag']}", "value", str(c["primary_diag"]), "primary_diag_or_drg")
        if c["proc1"]:
            reg(f"VAL:{c['proc1']}", "value", str(c["proc1"]), "procedure_1")
        for phys in c["physicians"]:
            reg(f"PHY:{phys}", "person", str(phys), "physician")

    # Register hospital default banks & terminals.
    for p in all_providers:
        bk = prov_default_bank[p]
        tm = prov_default_term[p]
        reg(bk, "artifact", bk, "clearing_bank_account")
        reg(tm, "artifact", tm, "billing_terminal")

    # Register family shared reimbursement accounts.
    for fi, _pair in enumerate(fam_pairs, start=1):
        fk = f"BANK:FAM_{fi:03d}"
        reg(fk, "artifact", fk, "family_reimbursement_account")

    # Register fraud ring mule banks & outside broker terminals.
    for gi in range(1, len(ring_groups) + 1):
        reg(f"BANK:MULE_RING_{gi:02d}", "artifact", f"BANK:MULE_RING_{gi:02d}", "shell_ring_mule_account")
        reg(f"TERM:BROKER_RING_{gi:02d}", "artifact", f"TERM:BROKER_RING_{gi:02d}", "shell_ring_broker_terminal")

    # Register rogue biller shared mule banks.
    for gi in range(1, len(biller_groups) + 1):
        reg(f"BANK:MULE_BILLER_{gi:02d}", "artifact", f"BANK:MULE_BILLER_{gi:02d}", "rogue_biller_mule_account")

    # Register alias providers & their mule banks.
    for p in alias_provs:
        if p in alias_first_known:
            reg(f"PRV_ALIAS:{p}", "org", f"{p}_ALIAS", "alias_spinoff_provider")
            reg(f"BANK:MULE_ALIAS_{p}", "artifact", f"BANK:MULE_ALIAS_{p}", "alias_mule_account")

    active_dod_benes = [b for b in active_benes_sorted if b in bene_dod]
    if active_dod_benes:
        reg("VAL:DECEASED", "value", "DECEASED", "beneficiary_dod")

    all_keys = sorted(entity_registry.keys())
    seed_int = int(
        hashlib.sha256(f"cms-enriched-state-{state_code}-v1".encode("utf-8")).hexdigest()[:16],
        16,
    )
    rng = random.Random(seed_int)
    rng.shuffle(all_keys)
    anon_map: Dict[str, str] = {k: f"n:{i + 1:05d}" for i, k in enumerate(all_keys)}

    # Compute max_t across all events (claims, DOD, withdraws, same_as).
    dod_hours: Dict[str, int] = {}
    for b in active_dod_benes:
        dod_hours[b] = max(0, 24 * (parse_date(bene_dod[b]) - d0).days)

    extra_ts: List[int] = [max_claim_known] + list(dod_hours.values())
    for c in claims:
        if str(c["claim"]) in miscode_claims:
            extra_ts.append(int(c["known"]) + 24)
    alias_same_as_time: Dict[str, int] = {}
    for p, fk in alias_first_known.items():
        delay_idx = int(hash_u01(f"alias-delay-s{state_code}", p) * 3)  # 0, 1, 2
        delay_h = (delay_idx + 1) * 24  # 24h, 48h, or 72h
        sa_t = fk + delay_h
        alias_same_as_time[p] = sa_t
        extra_ts.append(sa_t)

    max_event_t = max(extra_ts)
    max_t = max_event_t + DEADLINE_OFFSET_HOURS

    # 7. Build stream rows.
    # Each row: (known, at, end, source, op, x, r, y, ref_tag, own_tag)
    rows: List[Tuple[int, int, int, str, str, str, str, str, str, str]] = []

    def emit(
        known: int,
        at: int,
        end: int,
        source: str,
        op: str,
        x: str,
        r: str,
        y: str,
        ref_tag: str = "",
        own_tag: str = "",
    ) -> None:
        rows.append((known, at, end, source, op, x, r, y, ref_tag, own_tag))

    # t = 0: kind declarations + functional("at") from src_policy_core.
    for k in all_keys:
        emit(0, 0, 0, "src_policy_core", "kind", anon_map[k], "", entity_registry[k][0])
    emit(0, 0, 0, "src_policy_core", "functional", "", "at", "")

    # t = 0: Legitimate Hospital Systems registered via expected("related").
    for grp in sys_groups:
        sgrp = sorted(grp)
        for i in range(len(sgrp)):
            for j in range(i + 1, len(sgrp)):
                emit(
                    0, 0, max_t,
                    "src_policy_core", "expected",
                    anon_map[f"PRV:{sgrp[i]}"], "related", anon_map[f"PRV:{sgrp[j]}"],
                )

    # t = 0: Legitimate Family Sharing registered via expected("related").
    for b1, b2 in fam_pairs:
        emit(
            0, 0, max_t,
            "src_policy_core", "expected",
            anon_map[f"BENE:{b1}"], "related", anon_map[f"BENE:{b2}"],
        )

    # Causal tracking for provider `different` and beneficiary-provider history for DOD.
    bene_seen_providers: Dict[str, Set[str]] = defaultdict(set)
    bene_provider_first_known: Dict[str, Dict[str, int]] = defaultdict(dict)
    emitted_diff_pairs: Set[Tuple[str, str]] = set()

    for c in claims:
        known = int(c["known"])
        admit_t = int(c["admit_t"])
        stay_end = max(admit_t, known - 24)

        b_id = str(c["bene"])
        p_id = str(c["provider"])
        clm_id = str(c["claim"])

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

        # Amount tier (baseline-only Q90/Q98).
        amt = float(c["amt"])
        if amt < q90:
            tier_key = "VAL:AMT_NORMAL"
        elif amt < q98:
            tier_key = "VAL:AMT_HIGH"
        else:
            tier_key = "VAL:AMT_EXTREME"

        # 100% intact real CMS rows: src_claim_intake
        emit(known, known, known, "src_claim_intake", "edge", a_prov, "sends", a_clm)
        emit(known, known, known, "src_claim_intake", "edge", a_clm, "state", anon_map[tier_key])
        emit(known, known, known, "src_claim_intake", "edge", a_clm, "affects", a_bene)

        # 100% intact real CMS rows: src_medical_his
        emit(known, admit_t, stay_end, "src_medical_his", "edge", a_bene, "at", a_prov)
        if c["primary_diag"]:
            emit(known, known, known, "src_medical_his", "edge", a_clm, "state", anon_map[f"VAL:{c['primary_diag']}"])
        if c["proc1"]:
            emit(known, known, known, "src_medical_his", "edge", a_clm, "state", anon_map[f"VAL:{c['proc1']}"])

        # 100% intact real CMS rows: src_external_bureau
        for phys in c["physicians"]:
            a_phys = anon_map[f"PHY:{phys}"]
            emit(known, admit_t, known, "src_external_bureau", "edge", a_prov, "uses", a_phys)
            emit(known, known, known, "src_external_bureau", "edge", a_phys, "uses", a_clm)

        # Benign miscode + 24h withdraw (~3% of good eval claims).
        if clm_id in miscode_claims:
            tag = f"MISCODE:{clm_id}"
            emit(
                known, known, known,
                "src_medical_his", "edge",
                a_clm, "state", anon_map["VAL:MISCODE_RARE"],
                own_tag=tag,
            )
            emit(
                known + 24, known + 24, known + 24,
                "src_medical_his", "withdraw",
                "", "", "",
                ref_tag=tag,
            )

        # Determine active bank account & billing terminal for this claim.
        bank_key = prov_default_bank[p_id]
        term_key = prov_default_term[p_id]

        if clm_id in ring_routed_claims:
            gi = prov_ring_id[p_id]
            bank_key = f"BANK:MULE_RING_{gi:02d}"
            term_key = f"TERM:BROKER_RING_{gi:02d}"
        elif clm_id in biller_routed_claims:
            gi = prov_biller_id[p_id]
            bank_key = f"BANK:MULE_BILLER_{gi:02d}"
        elif clm_id in alias_routed_claims:
            bank_key = f"BANK:MULE_ALIAS_{p_id}"

        # src_payout_bank: Provider --receives--> BankAcct
        emit(known, known, known, "src_payout_bank", "edge", a_prov, "receives", anon_map[bank_key])
        # src_channel_device: Provider --uses--> BillingTerm
        emit(known, known, known, "src_channel_device", "edge", a_prov, "uses", anon_map[term_key])

        # Alias / Shell Spin-Off concurrent activity during eval.
        if clm_id in alias_routed_claims and p_id in alias_first_known:
            a_alias = anon_map[f"PRV_ALIAS:{p_id}"]
            # Alias routes to the same mule bank account & bills on the same patient.
            emit(known, known, known, "src_payout_bank", "edge", a_alias, "receives", anon_map[bank_key])
            emit(known, known, known, "src_channel_device", "edge", a_alias, "uses", anon_map[term_key])
            emit(known, admit_t, stay_end, "src_medical_his", "edge", a_bene, "at", a_alias)

        # Legitimate Family Sharing: beneficiary uses shared household reimbursement card.
        if b_id in bene_fam_bank:
            emit(known, known, known, "src_payout_bank", "edge", a_bene, "uses", anon_map[bene_fam_bank[b_id]])

    # Alias / Shell Spin-Off: src_external_bureau emits `same_as` after 24-72h delay.
    for p, sa_t in sorted(alias_same_as_time.items()):
        emit(
            sa_t, sa_t, sa_t,
            "src_external_bureau", "same_as",
            anon_map[f"PRV:{p}"], "", anon_map[f"PRV_ALIAS:{p}"],
        )

    # DOD events (strictly causal: only forbid providers already visited at or before dod_t).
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

    # Periodic ticks: 720, 1440, 2160 in baseline; every 168h in eval up to max_event_t + 168.
    for t in (720, 1440, 2160):
        emit(t, t, t, "src_claim_intake", "tick", "", "", "")
    t = EVAL_START_HOUR
    while t <= max_event_t + 168:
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
        row[8],
        row[9],
    ))

    # Assign final row IDs and resolve ref_tag -> row_id.
    tag_to_eid: Dict[str, str] = {}
    for idx, row in enumerate(rows, start=1):
        own_tag = row[9]
        if own_tag:
            tag_to_eid[own_tag] = f"e{idx:06d}"

    # Write claims_stream.csv
    stream_path = out_dir / "claims_stream.csv"
    with open(stream_path, "w", encoding="utf-8", newline="") as f:
        w = csv.writer(f)
        w.writerow(["id", "known", "at", "end", "source", "op", "x", "r", "y", "ref"])
        for idx, (known, at, end, source, op, x, r, y, ref_tag, _own_tag) in enumerate(rows, start=1):
            ref_val = tag_to_eid[ref_tag] if ref_tag else ""
            w.writerow([f"e{idx:06d}", known, at, end, source, op, x, r, y, ref_val])

    # Write entities.csv
    with open(out_dir / "entities.csv", "w", encoding="utf-8", newline="") as f:
        w = csv.writer(f)
        w.writerow(["id", "kind", "real_label", "notes"])
        for k in sorted(all_keys, key=lambda key: anon_map[key]):
            kind_str, real_label, notes = entity_registry[k]
            w.writerow([anon_map[k], kind_str, real_label, notes])

    # Write sealed-gold.csv (exact real CMS eval-period PotentialFraud == "Yes" providers & claims).
    eval_fraud_by_prov: Dict[str, List[Dict[str, object]]] = defaultdict(list)
    for c in claims:
        if int(c["known"]) >= EVAL_START_HOUR and str(c["provider"]) in fraud_providers:
            eval_fraud_by_prov[str(c["provider"])].append(c)

    org_count = 0
    claim_count = 0
    with open(out_dir / "sealed-gold.csv", "w", encoding="utf-8", newline="") as f:
        w = csv.writer(f)
        w.writerow(["stream", "target", "earliest", "deadline", "kind", "amount", "ring_id"])
        for prov in sorted(eval_fraud_by_prov.keys()):
            pclms = sorted(eval_fraud_by_prov[prov], key=lambda c: (c["known"], c["claim"]))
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

    # Write notes.csv
    with open(out_dir / "notes.csv", "w", encoding="utf-8", newline="") as f:
        w = csv.writer(f)
        w.writerow(["known", "topic", "detail"])
        w.writerow([0, "slice", f"CMS State == {state_code} enriched multi-source stream; D0={d0.isoformat()}"])
        w.writerow([0, "banned_columns", "Excluded IPAnnualReimbursementAmt, IPAnnualDeductibleAmt, OPAnnualReimbursementAmt, OPAnnualDeductibleAmt"])
        w.writerow([0, "sensors", "Added baseline-through-eval src_payout_bank (clearing bank) and src_channel_device (billing terminal) for all providers"])
        w.writerow([EVAL_START_HOUR, "baseline_tiers", f"Baseline claims={len(baseline_amts)}, Q90={q90:.2f}, Q98={q98:.2f}"])
        w.writerow([EVAL_START_HOUR, "eval_start", f"Evaluation begins at hour {EVAL_START_HOUR}; total claims={len(claims)}"])

    # Write case_meta.json
    meta = {
        "case_id": case_id,
        "description": description,
        "source_dataset": "CMS Medicare Inpatient Fraud (public, multi-source enriched)",
        "eval_start_hour": EVAL_START_HOUR,
        "created_by": "adapter_cms_enriched.py",
    }
    with open(out_dir / "case_meta.json", "w", encoding="utf-8", newline="\n") as f:
        json.dump(meta, f, indent=2)
        f.write("\n")

    # Copy contract.csv
    shutil.copyfile(CONTRACT_TEMPLATE, out_dir / "contract.csv")

    return {
        "case_id": case_id,
        "state_code": state_code,
        "stream_rows": len(rows),
        "entities": len(all_keys),
        "min_known": rows[0][0],
        "max_known": rows[-1][0],
        "total_claims": len(claims),
        "baseline_claims": len(baseline_amts),
        "eval_claims": sum(1 for c in claims if int(c["known"]) >= EVAL_START_HOUR),
        "gold_orgs": org_count,
        "gold_claims": claim_count,
        "archetypes": {
            "shell_kickback_ring": {"providers": len(ring_provs), "rings": len(ring_groups), "routed_claims": len(ring_routed_claims)},
            "rogue_biller_mule": {"providers": len(biller_provs), "groups": len(biller_groups), "routed_claims": len(biller_routed_claims)},
            "alias_spinoff": {"providers": len(alias_provs), "same_as_events": len(alias_same_as_time), "routed_claims": len(alias_routed_claims)},
            "pure_stealth_upcoding": {"providers": len(stealth_provs)},
        },
        "benign_traps": {
            "legit_health_systems": {"providers": len(sys_provs), "systems": len(sys_groups)},
            "benign_shared_it_gateway": {"providers": len(gw_provs), "gateways": len(gw_groups)},
            "benign_shared_bank_clearing": {"providers": len(clr_provs), "clearing_accts": len(clr_groups)},
            "benign_miscode_withdraw_claims": len(miscode_claims),
            "legit_family_households": {"pairs": len(fam_pairs), "beneficiaries": len(bene_fam_bank)},
        },
    }


def main() -> None:
    parser = argparse.ArgumentParser(description="Build enriched full-sensor CMS Medicare cases")
    parser.add_argument("--cms-dir", default=DEFAULT_CMS_DIR, help="Directory containing CMS CSVs")
    args = parser.parse_args()

    cms_dir = Path(args.cms_dir)
    cases_dir = INSURANCE_DIR / "cases"

    for state_code, case_id, desc in ENRICHED_STATE_CASES:
        out_dir = cases_dir / case_id
        stats = build_enriched_case(cms_dir, state_code, case_id, desc, out_dir)
        print(json.dumps(stats, indent=2))


if __name__ == "__main__":
    main()
