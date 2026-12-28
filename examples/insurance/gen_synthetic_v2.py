#!/usr/bin/env python3
"""Generate v2 synthetic insurance cases:
1. ctrl-normal-claims-v2 (0 fraud, 7 benign high-pressure traps with jittered timing)
2. ring-medical-resale-v2 (6-member fraud ring + same_as alias follow-up claim)

All entity IDs in claims_stream.csv are deterministically shuffled anonymous IDs
(n:00001, n:00002, ...) with zero semantic prefixes.
"""

from __future__ import annotations

import csv
import hashlib
import json
import random
import shutil
from pathlib import Path
from typing import Dict, List, Optional, Tuple

INSURANCE_DIR = Path(__file__).resolve().parent
CONTRACT_TEMPLATE = INSURANCE_DIR / "templates" / "contract.csv"

EVAL_START_HOUR = 240  # 4 x 60h baseline (0..239), eval 240..480
MAX_HOUR = 480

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


class StreamBuilder:
    def __init__(self, seed_label: str) -> None:
        self.seed_label = seed_label
        self.entities: Dict[str, Tuple[str, str, str]] = {}
        # rows store raw logical keys in (known, at, end, source, op, x_key, r, y_key, ref_tag, tag)
        self.raw_rows: List[Tuple[int, int, int, str, str, str, str, str, str, str]] = []
        self._claim_seq = 0
        self._enc_seq = 0

    def reg(self, key: str, kind: str, real_label: str, notes: str = "") -> str:
        if key not in self.entities:
            self.entities[key] = (kind, real_label, notes)
        return key

    def emit(
        self,
        known: int,
        at: int,
        end: int,
        source: str,
        op: str,
        x_key: str,
        r: str,
        y_key: str,
        ref_tag: str = "",
        tag: str = "",
    ) -> None:
        self.raw_rows.append((known, at, end, source, op, x_key, r, y_key, ref_tag, tag))

    def emit_claim_bundle(
        self,
        known: int,
        person_key: str,
        policy_key: str,
        hospital_key: str,
        diag_key: str,
        amt_tier_key: str,
        bank_key: str,
        device_key: Optional[str] = None,
        stay_hours: int = 4,
        diag_tag: str = "",
        claim_label: Optional[str] = None,
    ) -> str:
        self._claim_seq += 1
        self._enc_seq += 1
        clm_key = f"CLM:{claim_label or f'C{self._claim_seq:04d}'}"
        enc_key = f"ENC:E{self._enc_seq:04d}"
        self.reg(clm_key, "claim", claim_label or f"C{self._claim_seq:04d}", f"t={known}")
        self.reg(enc_key, "encounter", f"E{self._enc_seq:04d}", f"t={known}")

        admit_t = max(0, known - stay_hours)
        # src_claim_intake
        self.emit(known, known, known, "src_claim_intake", "edge", person_key, "sends", clm_key)
        self.emit(known, known, known, "src_claim_intake", "edge", clm_key, "depends_on", policy_key)
        self.emit(known, known, known, "src_claim_intake", "edge", clm_key, "affects", person_key)
        self.emit(known, known, known, "src_claim_intake", "edge", clm_key, "state", amt_tier_key)

        # src_medical_his
        self.emit(known, admit_t, known, "src_medical_his", "edge", enc_key, "affects", person_key)
        self.emit(known, admit_t, known, "src_medical_his", "edge", enc_key, "at", hospital_key)
        self.emit(known, known, known, "src_medical_his", "edge", enc_key, "state", diag_key, tag=diag_tag)
        self.emit(known, known, known, "src_medical_his", "edge", clm_key, "uses", enc_key)

        # src_payout_bank
        self.emit(known, known, known, "src_payout_bank", "edge", clm_key, "receives", bank_key)
        self.emit(known, known, known, "src_payout_bank", "edge", person_key, "uses", bank_key)

        # src_channel_device (optional)
        if device_key is not None:
            self.emit(known, known, known, "src_channel_device", "edge", person_key, "uses", device_key)

        return clm_key

    def finalize(
        self,
        case_id: str,
        description: str,
        notes_rows: List[Tuple[int, str, str]],
        gold_rows_fn,
    ) -> Dict[str, object]:
        out_dir = INSURANCE_DIR / "cases" / case_id
        out_dir.mkdir(parents=True, exist_ok=True)

        all_keys = sorted(self.entities.keys())
        seed_int = int(hashlib.sha256(self.seed_label.encode("utf-8")).hexdigest()[:16], 16)
        rng = random.Random(seed_int)
        rng.shuffle(all_keys)
        anon_map: Dict[str, str] = {k: f"n:{i + 1:05d}" for i, k in enumerate(all_keys)}

        # Add kind declarations at t = 0 and periodic ticks (60, 120, ..., 480)
        resolved: List[Tuple[int, int, int, str, str, str, str, str, str, str]] = []
        for k in all_keys:
            resolved.append((0, 0, 0, "src_policy_core", "kind", anon_map[k], "", self.entities[k][0], "", ""))

        for t in range(60, MAX_HOUR + 1, 60):
            resolved.append((t, t, t, "src_claim_intake", "tick", "", "", "", "", ""))

        for known, at, end, source, op, x_key, r, y_key, ref_tag, tag in self.raw_rows:
            x_val = anon_map[x_key] if x_key in anon_map else x_key
            y_val = anon_map[y_key] if y_key in anon_map else y_key
            resolved.append((known, at, end, source, op, x_val, r, y_val, ref_tag, tag))

        resolved.sort(key=lambda row: (
            row[0],
            SOURCE_ORDER.get(row[3], 99),
            OP_ORDER.get(row[4], 99),
            row[5],
            row[6],
            row[7],
            row[1],
            row[2],
        ))

        # Assign row IDs and resolve ref_tag -> concrete row id
        tag_to_row_id: Dict[str, str] = {}
        final_rows: List[Tuple[str, int, int, int, str, str, str, str, str, str]] = []
        for idx, (known, at, end, source, op, x_val, r, y_val, ref_tag, tag) in enumerate(resolved, start=1):
            row_id = f"e{idx:06d}"
            if tag:
                tag_to_row_id[tag] = row_id
            ref_val = tag_to_row_id[ref_tag] if ref_tag else ""
            final_rows.append((row_id, known, at, end, source, op, x_val, r, y_val, ref_val))

        with open(out_dir / "claims_stream.csv", "w", encoding="utf-8", newline="") as f:
            w = csv.writer(f)
            w.writerow(["id", "known", "at", "end", "source", "op", "x", "r", "y", "ref"])
            for row in final_rows:
                w.writerow(row)

        with open(out_dir / "entities.csv", "w", encoding="utf-8", newline="") as f:
            w = csv.writer(f)
            w.writerow(["id", "kind", "real_label", "notes"])
            for k in sorted(all_keys, key=lambda key: anon_map[key]):
                kind_str, real_label, notes = self.entities[k]
                w.writerow([anon_map[k], kind_str, real_label, notes])

        gold_rows = gold_rows_fn(anon_map)
        with open(out_dir / "sealed-gold.csv", "w", encoding="utf-8", newline="") as f:
            w = csv.writer(f)
            w.writerow(["stream", "target", "earliest", "deadline", "kind", "amount", "ring_id"])
            for gr in gold_rows:
                w.writerow(gr)

        with open(out_dir / "notes.csv", "w", encoding="utf-8", newline="") as f:
            w = csv.writer(f)
            w.writerow(["known", "topic", "detail"])
            for nr in notes_rows:
                w.writerow(nr)

        meta = {
            "case_id": case_id,
            "description": description,
            "source_dataset": "Synthetic v2 (gen_synthetic_v2.py)",
            "eval_start_hour": EVAL_START_HOUR,
            "created_by": "gen_synthetic_v2.py",
        }
        with open(out_dir / "case_meta.json", "w", encoding="utf-8", newline="\n") as f:
            json.dump(meta, f, indent=2)
            f.write("\n")

        shutil.copyfile(CONTRACT_TEMPLATE, out_dir / "contract.csv")

        return {
            "case_id": case_id,
            "rows": len(final_rows),
            "min_known": final_rows[0][1],
            "max_known": final_rows[-1][1],
            "gold_rows": len(gold_rows),
        }


def build_ctrl_normal_claims_v2() -> Dict[str, object]:
    sb = StreamBuilder("ctrl-normal-claims-v2")
    rng = random.Random(20260728)

    # Shared value tiers & diagnoses
    amt_normal = sb.reg("VAL:AMT_NORMAL", "value", "amt_normal", "tier")
    amt_high = sb.reg("VAL:AMT_HIGH", "value", "amt_high", "tier")
    amt_extreme = sb.reg("VAL:AMT_EXTREME", "value", "amt_extreme", "tier")

    diag_cold = sb.reg("VAL:DIAG_COLD", "value", "DIAG_URI", "common")
    diag_htn = sb.reg("VAL:DIAG_HTN", "value", "DIAG_HYPERTENSION", "common")
    diag_sprain = sb.reg("VAL:DIAG_SPRAIN", "value", "DIAG_SPRAIN", "common")
    diag_dialysis = sb.reg("VAL:DIAG_DIALYSIS", "value", "DIAG_CHRONIC_DIALYSIS", "routine_chronic")
    diag_flu = sb.reg("VAL:DIAG_FLU", "value", "DIAG_SEASONAL_FLU", "seasonal_outbreak")
    diag_rare_miscode = sb.reg("VAL:DIAG_RARE_MISCODE", "value", "DIAG_RARE_ONC_MISCODE", "miscoded_then_withdrawn")
    diag_appendicitis = sb.reg("VAL:DIAG_APPENDICITIS", "value", "DIAG_ACUTE_APPENDICITIS", "emergency")

    # Hospitals
    hosp_a = sb.reg("ORG:HOSP_GRADE_A", "org", "GradeA_Central_Hospital", "busy_grade_a")
    hosp_b = sb.reg("ORG:HOSP_NORTH", "org", "North_Community_Hospital", "normal_hospital")
    hosp_dialysis = sb.reg("ORG:CLINIC_DIALYSIS", "org", "Renal_Care_Clinic", "dialysis_clinic")
    hosp_outoftown = sb.reg("ORG:HOSP_OUTOFTOWN", "org", "Coastal_Emergency_Hospital", "out_of_town")

    # Background normal patients + Trap 6 (Busy Grade-A Hospital high volume)
    normal_diags = [diag_cold, diag_htn, diag_sprain]
    for i in range(1, 37):
        p = sb.reg(f"P:BG_{i:02d}", "person", f"Normal_Patient_{i:02d}", "background")
        pol = sb.reg(f"POL:BG_{i:02d}", "policy", f"POL_BG_{i:02d}", "background")
        bnk = sb.reg(f"BNK:BG_{i:02d}", "artifact", f"BANK_BG_{i:02d}", "bank")
        dev = sb.reg(f"DEV:BG_{i:02d}", "artifact", f"DEV_BG_{i:02d}", "device")
        sb.emit(0, 0, 0, "src_policy_core", "edge", p, "controls", pol)
        # 26 of 36 go to Busy Grade-A Hospital (Trap 6), 10 go to North Community Hospital
        hosp = hosp_a if i <= 26 else hosp_b
        # Spread claims across baseline (10..235) and eval (245..470) with jitter
        t1 = rng.randint(12, 232)
        t2 = rng.randint(248, 468)
        sb.emit_claim_bundle(t1, p, pol, hosp, rng.choice(normal_diags), amt_normal, bnk, dev)
        if i % 2 == 0:
            sb.emit_claim_bundle(t2, p, pol, hosp, rng.choice(normal_diags), amt_normal, bnk, dev)

    # Trap 1: Chronic dialysis patient with non-aligned jittered intervals (not a multiple of 60h)
    p_dial = sb.reg("P:DIALYSIS", "person", "Chronic_Dialysis_Patient", "trap1_dialysis")
    pol_dial = sb.reg("POL:DIALYSIS", "policy", "POL_DIALYSIS", "trap1")
    bnk_dial = sb.reg("BNK:DIALYSIS", "artifact", "BANK_DIALYSIS", "trap1")
    dev_dial = sb.reg("DEV:DIALYSIS", "artifact", "DEV_DIALYSIS", "trap1")
    sb.emit(0, 0, 0, "src_policy_core", "edge", p_dial, "controls", pol_dial)
    t_dial = 17
    while t_dial <= 465:
        sb.emit_claim_bundle(t_dial, p_dial, pol_dial, hosp_dialysis, diag_dialysis, amt_normal, bnk_dial, dev_dial, stay_hours=4)
        # Jittered interval ~49 +/- 9h (never aligned to 60h)
        t_dial += rng.randint(41, 57)

    # Trap 2: Registered family of 3 (expected "related" from src_policy_core) sharing a bank card
    fam_bank = sb.reg("BNK:FAMILY_SHARED", "artifact", "BANK_FAMILY_SHARED", "trap2_family_bank")
    fam_members = []
    for i in range(1, 4):
        pm = sb.reg(f"P:FAM_{i}", "person", f"Family_Member_{i}", "trap2_family")
        pol = sb.reg(f"POL:FAM_{i}", "policy", f"POL_FAM_{i}", "trap2")
        dev = sb.reg(f"DEV:FAM_{i}", "artifact", f"DEV_FAM_{i}", "trap2")
        sb.emit(0, 0, 0, "src_policy_core", "edge", pm, "controls", pol)
        fam_members.append((pm, pol, dev))
    for i in range(3):
        for j in range(i + 1, 3):
            sb.emit(0, 0, 0, "src_policy_core", "expected", fam_members[i][0], "related", fam_members[j][0])
    # Family claims in baseline and eval sharing fam_bank
    fam_times = [(43, 271), (97, 319), (163, 382)]
    for (pm, pol, dev), (tb, te) in zip(fam_members, fam_times):
        sb.emit_claim_bundle(tb, pm, pol, hosp_b, diag_cold, amt_normal, fam_bank, dev)
        sb.emit_claim_bundle(te, pm, pol, hosp_b, diag_htn, amt_high, fam_bank, dev)

    # Trap 3: Seasonal flu outbreak at hosp_b with 18 distinct patients (in 14..22)
    flu_count = rng.randint(16, 20)
    for i in range(1, flu_count + 1):
        pf = sb.reg(f"P:FLU_{i:02d}", "person", f"Flu_Patient_{i:02d}", "trap3_flu")
        pol = sb.reg(f"POL:FLU_{i:02d}", "policy", f"POL_FLU_{i:02d}", "trap3")
        bnk = sb.reg(f"BNK:FLU_{i:02d}", "artifact", f"BANK_FLU_{i:02d}", "trap3")
        dev = sb.reg(f"DEV:FLU_{i:02d}", "artifact", f"DEV_FLU_{i:02d}", "trap3")
        sb.emit(0, 0, 0, "src_policy_core", "edge", pf, "controls", pol)
        t_flu = rng.randint(262, 412)
        sb.emit_claim_bundle(t_flu, pf, pol, hosp_b, diag_flu, amt_normal, bnk, dev)

    # Trap 4: Identical twins merged via same_as then immediately split via cannot_link
    twin_a = sb.reg("P:TWIN_A", "person", "Identical_Twin_A", "trap4_twins")
    twin_b = sb.reg("P:TWIN_B", "person", "Identical_Twin_B", "trap4_twins")
    pol_ta = sb.reg("POL:TWIN_A", "policy", "POL_TWIN_A", "trap4")
    pol_tb = sb.reg("POL:TWIN_B", "policy", "POL_TWIN_B", "trap4")
    bnk_ta = sb.reg("BNK:TWIN_A", "artifact", "BANK_TWIN_A", "trap4")
    bnk_tb = sb.reg("BNK:TWIN_B", "artifact", "BANK_TWIN_B", "trap4")
    sb.emit(0, 0, 0, "src_policy_core", "edge", twin_a, "controls", pol_ta)
    sb.emit(0, 0, 0, "src_policy_core", "edge", twin_b, "controls", pol_tb)
    sb.emit_claim_bundle(85, twin_a, pol_ta, hosp_a, diag_cold, amt_normal, bnk_ta)
    sb.emit_claim_bundle(283, twin_b, pol_tb, hosp_a, diag_sprain, amt_normal, bnk_tb)
    sb.emit(285, 285, 285, "src_external_bureau", "same_as", twin_a, "", twin_b)
    sb.emit(287, 287, 287, "src_external_bureau", "cannot_link", twin_a, "", twin_b)

    # Trap 5: Hospital miscode of a rare diagnosis followed by withdraw reversal
    p_mis = sb.reg("P:MISCODE", "person", "Miscoded_Patient", "trap5_miscode")
    pol_mis = sb.reg("POL:MISCODE", "policy", "POL_MISCODE", "trap5")
    bnk_mis = sb.reg("BNK:MISCODE", "artifact", "BANK_MISCODE", "trap5")
    sb.emit(0, 0, 0, "src_policy_core", "edge", p_mis, "controls", pol_mis)
    sb.emit_claim_bundle(
        311, p_mis, pol_mis, hosp_a, diag_rare_miscode, amt_high, bnk_mis, diag_tag="MISCODE_DIAG_ROW"
    )
    sb.emit(316, 316, 316, "src_medical_his", "withdraw", "", "", "", ref_tag="MISCODE_DIAG_ROW")

    # Trap 7: Long-standing customer having a sudden out-of-town appendicitis emergency
    p_emer = sb.reg("P:EMERGENCY", "person", "Longstanding_Emergency_Customer", "trap7_emergency")
    pol_emer = sb.reg("POL:EMERGENCY", "policy", "POL_EMERGENCY", "trap7")
    bnk_emer = sb.reg("BNK:EMERGENCY", "artifact", "BANK_EMERGENCY", "trap7")
    dev_emer = sb.reg("DEV:EMERGENCY", "artifact", "DEV_EMERGENCY", "trap7")
    sb.emit(0, 0, 0, "src_policy_core", "edge", p_emer, "controls", pol_emer)
    # Normal baseline visit
    sb.emit_claim_bundle(54, p_emer, pol_emer, hosp_a, diag_cold, amt_normal, bnk_emer, dev_emer)
    # Single sudden out-of-town emergency in eval (no second independent fraud source)
    sb.emit_claim_bundle(357, p_emer, pol_emer, hosp_outoftown, diag_appendicitis, amt_extreme, bnk_emer, dev_emer, stay_hours=18)

    notes_rows = [
        (0, "purpose", "Negative control case (0 fraud) with 7 benign high-pressure traps and jittered timing"),
        (0, "trap1", "Chronic dialysis patient with jittered non-60h routine visit intervals"),
        (0, "trap2", "Registered family of 3 (expected related) sharing a single bank account"),
        (262, "trap3", f"Seasonal flu outbreak at North_Community_Hospital with {flu_count} distinct patients"),
        (285, "trap4", "Identical twins merged via same_as at t=285 then split via cannot_link at t=287"),
        (311, "trap5", "Hospital miscode of rare diagnosis at t=311 reversed via withdraw at t=316"),
        (0, "trap6", "Busy Grade-A hospital with high volume of normal claims from unrelated patients"),
        (357, "trap7", "Long-standing customer with single out-of-town appendicitis emergency"),
    ]

    return sb.finalize(
        case_id="ctrl-normal-claims-v2",
        description="Synthetic v2 negative control with 7 benign high-pressure traps (0 fraud)",
        notes_rows=notes_rows,
        gold_rows_fn=lambda _anon: [],
    )


def build_ring_medical_resale_v2() -> Dict[str, object]:
    sb = StreamBuilder("ring-medical-resale-v2")
    rng = random.Random(20260729)

    amt_normal = sb.reg("VAL:AMT_NORMAL", "value", "amt_normal", "tier")
    amt_high = sb.reg("VAL:AMT_HIGH", "value", "amt_high", "tier")
    amt_extreme = sb.reg("VAL:AMT_EXTREME", "value", "amt_extreme", "tier")

    diag_cold = sb.reg("VAL:DIAG_COLD", "value", "DIAG_URI", "common")
    diag_htn = sb.reg("VAL:DIAG_HTN", "value", "DIAG_HYPERTENSION", "common")
    diag_sprain = sb.reg("VAL:DIAG_SPRAIN", "value", "DIAG_SPRAIN", "common")
    diag_rare_resale = sb.reg("VAL:DIAG_RARE_BIO", "value", "DIAG_RARE_BIOLOGIC_RX", "rare_high_cost")

    hosp_a = sb.reg("ORG:HOSP_CITY", "org", "City_General_Hospital", "normal_hospital")
    hosp_b = sb.reg("ORG:HOSP_EAST", "org", "East_District_Hospital", "normal_hospital")
    clinic_ring = sb.reg("ORG:CLINIC_SHADY", "org", "Apex_Specialty_Clinic", "ring_clinic")

    # Normal background claims across baseline (0..239) and eval (240..480)
    normal_diags = [diag_cold, diag_htn, diag_sprain]
    for i in range(1, 31):
        p = sb.reg(f"P:BG_{i:02d}", "person", f"Normal_Patient_{i:02d}", "background")
        pol = sb.reg(f"POL:BG_{i:02d}", "policy", f"POL_BG_{i:02d}", "background")
        bnk = sb.reg(f"BNK:BG_{i:02d}", "artifact", f"BANK_BG_{i:02d}", "bank")
        dev = sb.reg(f"DEV:BG_{i:02d}", "artifact", f"DEV_BG_{i:02d}", "device")
        sb.emit(0, 0, 0, "src_policy_core", "edge", p, "controls", pol)
        hosp = hosp_a if i % 2 == 0 else hosp_b
        t1 = rng.randint(10, 230)
        t2 = rng.randint(245, 468)
        sb.emit_claim_bundle(t1, p, pol, hosp, rng.choice(normal_diags), amt_normal, bnk, dev)
        if i <= 18:
            sb.emit_claim_bundle(t2, p, pol, hosp, rng.choice(normal_diags), amt_normal, bnk, dev)

    # Benign registered family of 2 sharing a bank card (decoy)
    fb_bank = sb.reg("BNK:FAM_DECOY", "artifact", "BANK_FAM_DECOY", "benign_family_bank")
    f1 = sb.reg("P:FAM_1", "person", "Benign_Family_1", "benign_family")
    f2 = sb.reg("P:FAM_2", "person", "Benign_Family_2", "benign_family")
    pf1 = sb.reg("POL:FAM_1", "policy", "POL_FAM_1", "benign_family")
    pf2 = sb.reg("POL:FAM_2", "policy", "POL_FAM_2", "benign_family")
    sb.emit(0, 0, 0, "src_policy_core", "edge", f1, "controls", pf1)
    sb.emit(0, 0, 0, "src_policy_core", "edge", f2, "controls", pf2)
    sb.emit(0, 0, 0, "src_policy_core", "expected", f1, "related", f2)
    sb.emit_claim_bundle(74, f1, pf1, hosp_a, diag_cold, amt_normal, fb_bank)
    sb.emit_claim_bundle(298, f2, pf2, hosp_a, diag_htn, amt_high, fb_bank)

    # 6-member fraud ring (strictly in 5..7 range)
    ring_bank = sb.reg("BNK:RING_PRIVATE", "artifact", "BANK_RING_PRIVATE", "ring_shared_bank")
    ring_dev = sb.reg("DEV:RING_SHARED", "artifact", "DEV_RING_SHARED", "ring_shared_device")

    ring_times = [262, 279, 294, 318, 335, 352]
    ring_members: List[Tuple[str, int, str]] = []  # (person_key, claim_t, claim_key)
    for idx, t_clm in enumerate(ring_times, start=1):
        pm = sb.reg(f"P:RING_{idx}", "person", f"Ring_Member_{idx}", "fraud_ring_member")
        pol = sb.reg(f"POL:RING_{idx}", "policy", f"POL_RING_{idx}", "fraud_ring_policy")
        sb.emit(0, 0, 0, "src_policy_core", "edge", pm, "controls", pol)
        clm_key = sb.emit_claim_bundle(
            t_clm,
            pm,
            pol,
            clinic_ring,
            diag_rare_resale,
            amt_extreme,
            ring_bank,
            ring_dev,
            stay_hours=2,
            claim_label=f"RING_C{idx}",
        )
        ring_members.append((pm, t_clm, clm_key))

    # Member 1 uses a same_as alias and submits a follow-up claim at t=395 after initial detection
    m1_alias = sb.reg("P:RING_1_ALIAS", "person", "Ring_Member_1_Alias", "fraud_ring_alias")
    pol_alias = sb.reg("POL:RING_1_ALIAS", "policy", "POL_RING_1_ALIAS", "fraud_ring_alias_policy")
    sb.emit(0, 0, 0, "src_policy_core", "edge", m1_alias, "controls", pol_alias)
    sb.emit(370, 370, 370, "src_external_bureau", "same_as", "P:RING_1", "", m1_alias)
    followup_clm = sb.emit_claim_bundle(
        395,
        m1_alias,
        pol_alias,
        clinic_ring,
        diag_rare_resale,
        amt_extreme,
        ring_bank,
        ring_dev,
        stay_hours=2,
        claim_label="RING_C7_ALIAS",
    )

    def make_gold(anon_map: Dict[str, str]) -> List[Tuple[str, str, int, int, str, int, str]]:
        ring_id = "RING_MED_RESALE_V2"
        out: List[Tuple[str, str, int, int, str, int, str]] = []
        # Shady clinic org target
        out.append(("claims_stream", anon_map[clinic_ring], 262, 467, "org", 140000, ring_id))
        # 6 ring members + their 6 claims
        for pm, t_clm, clm_key in ring_members:
            out.append(("claims_stream", anon_map[pm], t_clm, t_clm + 72, "person", 20000, ring_id))
            out.append(("claims_stream", anon_map[clm_key], t_clm, t_clm + 72, "claim", 20000, ring_id))
        # Alias follow-up claim
        out.append(("claims_stream", anon_map[followup_clm], 395, 395 + 72, "claim", 20000, ring_id))
        return out

    notes_rows = [
        (0, "purpose", "Synthetic v2 6-member medical resale fraud ring mixed with normal background claims"),
        (262, "ring_start", "6 strangers submit rare-diagnosis extreme-tier claims sharing private bank card, device, and clinic"),
        (370, "alias_link", "Ring member 1 linked to alias via same_as from src_external_bureau; follow-up claim at t=395"),
    ]

    return sb.finalize(
        case_id="ring-medical-resale-v2",
        description="Synthetic v2 6-member medical resale fraud ring + same_as alias follow-up",
        notes_rows=notes_rows,
        gold_rows_fn=make_gold,
    )


def main() -> None:
    s1 = build_ctrl_normal_claims_v2()
    print(f"{s1['case_id']}: rows={s1['rows']}, time=[{s1['min_known']}..{s1['max_known']}], gold_rows={s1['gold_rows']}")
    s2 = build_ring_medical_resale_v2()
    print(f"{s2['case_id']}: rows={s2['rows']}, time=[{s2['min_known']}..{s2['max_known']}], gold_rows={s2['gold_rows']}")


if __name__ == "__main__":
    main()
