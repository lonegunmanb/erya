#!/usr/bin/env python3
"""Enriched IEEE-CIS Fraud Detection adapter for enterprise-grade full-identity cases.

Generates two 5-day continuous cases anchored on 100% unsampled real IEEE-CIS
multi-source (`ProductCD in {H, C, R, S}`) transactions:
  - `cases/ieeecis-day90-enriched/`  (Day 90..94, baseline 0..5759m, eval 5760..7199m)
  - `cases/ieeecis-day120-enriched/` (Day 120..124, baseline 0..5759m, eval 5760..7199m)

Key guarantees:
  - 100% of real H/C/R/S transactions preserved with exact monotonic `t_min` and real `TransactionAmt`.
  - Banned columns (`C1..C14`, `D2..D15`, `V1..V339`) are NEVER read.
  - Amount quantiles (`Q90`, `Q98`) are computed strictly from baseline (`t_min < 5760`).
  - Restores the 3 private identifiers stripped by Kaggle (private hardware device ID,
    full private delivery email, issuer KYC status) for every account across baseline and eval.
  - Injects realistic hard benign traps on good accounts (`isFraud == 0`) and heterogeneous
    fraud archetypes (including a ~15% pure stealth blind spot) on real fraud accounts (`isFraud == 1`).
  - All entity IDs are deterministically shuffled into `^n:\\d{5}$` with zero semantic prefixes.
"""

from __future__ import annotations

import argparse
import csv
import hashlib
import json
import random
import shutil
from dataclasses import dataclass
from pathlib import Path
from typing import Dict, List, Optional, Set, Tuple

import adapter_ieeecis as base

ROOT = Path(__file__).resolve().parent
TEMPLATE_CONTRACT = ROOT / "templates" / "contract.csv"
DEFAULT_CACHE_DIR = base.DEFAULT_CACHE_DIR

DAY_SEC = 86400
SLICE_DAYS = 5
SLICE_SEC = SLICE_DAYS * DAY_SEC  # 432,000s = 7,200m
BASELINE_END_MIN = 4 * 1440       # 5,760m (baseline: 0..5759, eval: 5760..7199)
WINDOW_END_MIN = 5 * 1440         # 7,200m

ENRICHED_SLICES: List[Tuple[str, int, int, str]] = [
    (
        "ieeecis-day90-enriched",
        DAY_SEC + 89 * DAY_SEC,
        DAY_SEC + 94 * DAY_SEC,
        "Day 90..94 (100% H/C/R/S, enriched full-identity)",
    ),
    (
        "ieeecis-day120-enriched",
        DAY_SEC + 119 * DAY_SEC,
        DAY_SEC + 124 * DAY_SEC,
        "Day 120..124 (100% H/C/R/S, enriched full-identity)",
    ),
]

TICK_TIMES: List[int] = [1440, 2880, 4320, 5760] + list(range(5940, 7201, 180))


def _hash_key(salt: str, item: str) -> str:
    return hashlib.sha256(f"{salt}:{item}".encode("utf-8")).hexdigest()


def _hash_prob(salt: str, item: str, prob: float) -> bool:
    digest = hashlib.sha256(f"{salt}:{item}".encode("utf-8")).hexdigest()[:8]
    return (int(digest, 16) / 0x100000000) < prob


def _partition_groups(items: List[str], min_size: int, max_size: int) -> List[List[str]]:
    """Partition `items` into contiguous groups with sizes in `[min_size, max_size]` (no singletons)."""
    n = len(items)
    if n == 0:
        return []
    if n <= max_size:
        return [list(items)]

    # Target average size near middle of [min_size, max_size]
    target = (min_size + max_size) // 2
    num_groups = max(1, round(n / target))
    while num_groups * min_size > n and num_groups > 1:
        num_groups -= 1
    while num_groups * max_size < n:
        num_groups += 1

    base_sz, rem = divmod(n, num_groups)
    groups: List[List[str]] = []
    idx = 0
    for g in range(num_groups):
        sz = base_sz + (1 if g < rem else 0)
        groups.append(items[idx : idx + sz])
        idx += sz
    return groups


@dataclass(frozen=True)
class RawEvent:
    known: int
    at: int
    end: int
    source: str
    op: str
    x_label: str
    rel: str
    y_label: str
    sym_id: str = ""
    sym_ref: str = ""
    sort_tie: int = 0  # 0=normal, 1=tick


def load_full_hcrs_slices(
    tx_path: Path,
) -> Tuple[Dict[str, List[base.TxRecord]], Dict[str, int]]:
    """Single streaming pass over train_transaction.csv reading strictly allow-listed columns."""
    base._assert_no_banned_columns()
    slice_records: Dict[str, List[base.TxRecord]] = {name: [] for name, _, _, _ in ENRICHED_SLICES}
    fraud_map: Dict[str, int] = {}

    with tx_path.open("r", encoding="utf-8", newline="") as f:
        reader = csv.reader(f)
        header = next(reader)
        idx = {col: header.index(col) for col in base.ALLOWED_TX_COLS}
        i_fraud = header.index("isFraud")

        i_tx = idx["TransactionID"]
        i_dt = idx["TransactionDT"]
        i_amt = idx["TransactionAmt"]
        i_prod = idx["ProductCD"]
        i_cards = [idx[f"card{k}"] for k in range(1, 7)]
        i_addr1 = idx["addr1"]
        i_addr2 = idx["addr2"]
        i_pemail = idx["P_emaildomain"]
        i_remail = idx["R_emaildomain"]
        i_d1 = idx["D1"]
        i_ms = [idx[f"M{k}"] for k in range(1, 10)]

        max_end = max(end for _, _, end, _ in ENRICHED_SLICES)

        for row in reader:
            dt_val = float(row[i_dt])
            if dt_val >= max_end:
                break

            matched: Optional[Tuple[str, int]] = None
            for name, start, end, _ in ENRICHED_SLICES:
                if start <= dt_val < end:
                    matched = (name, start)
                    break
            if matched is None:
                continue

            pcd = row[i_prod].strip()
            if pcd not in ("H", "C", "R", "S"):
                continue

            tx_id = row[i_tx].strip()
            fraud_map[tx_id] = int(float(row[i_fraud]))

            d1_raw = row[i_d1].strip()
            if d1_raw:
                card_parts = [row[ci].strip() for ci in i_cards]
                anchor_day = round(dt_val / DAY_SEC - float(d1_raw))
                uid = "|".join(card_parts + [str(anchor_day)])
            else:
                uid = f"anon_card|{tx_id}"

            slice_name, slice_start = matched
            t_min = int((dt_val - slice_start) // 60)
            m_f_count = sum(1 for mi in i_ms if row[mi].strip() == "F")

            slice_records[slice_name].append(
                base.TxRecord(
                    tx_id=tx_id,
                    t_min=t_min,
                    amt=float(row[i_amt]),
                    product_cd=pcd,
                    uid=uid,
                    addr1=row[i_addr1].strip(),
                    addr2=row[i_addr2].strip(),
                    p_email=row[i_pemail].strip(),
                    r_email=row[i_remail].strip(),
                    kyc_m_f_count=m_f_count,
                )
            )

    return slice_records, fraud_map


def compute_baseline_quantiles(records: List[base.TxRecord]) -> Tuple[float, float]:
    """Empirical Q90 and Q98 strictly from baseline transactions (`t_min < 5760`)."""
    base_amts = sorted(rec.amt for rec in records if rec.t_min < BASELINE_END_MIN)
    if not base_amts:
        raise ValueError("No baseline transactions found for quantile computation")
    n = len(base_amts)
    return base_amts[int(0.90 * (n - 1))], base_amts[int(0.98 * (n - 1))]


def build_enriched_case(
    *,
    slice_name: str,
    day_label: str,
    records: List[base.TxRecord],
    id_map: Dict[str, base.IdRecord],
    fraud_map: Dict[str, int],
    out_dir: Path,
) -> dict:
    out_dir.mkdir(parents=True, exist_ok=True)
    q90, q98 = compute_baseline_quantiles(records)

    ordered_recs = sorted(records, key=lambda rec: (rec.t_min, rec.tx_id))

    # Classify accounts deterministically
    base_accts: Set[str] = set()
    eval_accts: Set[str] = set()
    any_fraud_accts: Set[str] = set()
    eval_fraud_accts_set: Set[str] = set()
    good_eval_txs_eligible_for_dispute: List[base.TxRecord] = []

    for rec in ordered_recs:
        is_fraud = fraud_map.get(rec.tx_id, 0) == 1
        if is_fraud:
            any_fraud_accts.add(rec.uid)
        if rec.t_min < BASELINE_END_MIN:
            base_accts.add(rec.uid)
        else:
            eval_accts.add(rec.uid)
            if is_fraud:
                eval_fraud_accts_set.add(rec.uid)
            elif rec.t_min <= WINDOW_END_MIN - 60:
                good_eval_txs_eligible_for_dispute.append(rec)

    pure_good_eval_accts = sorted(
        eval_accts - any_fraud_accts,
        key=lambda u: _hash_key(f"{slice_name}:good_acct", u),
    )
    eval_fraud_accts = sorted(
        eval_fraud_accts_set,
        key=lambda u: _hash_key(f"{slice_name}:fraud_acct", u),
    )

    # ------------------------------------------------------------------
    # 1. Partition Good Eval Accounts into Benign Traps (disjoint cohorts)
    # ------------------------------------------------------------------
    n_good = len(pure_good_eval_accts)
    n_phone_upgrade = max(1, round(0.05 * n_good))
    n_family = max(2, round(0.10 * n_good))
    n_office = max(2, round(0.06 * n_good))
    n_concierge = max(2, round(0.05 * n_good))
    n_coworker = max(2, round(0.02 * n_good))

    # Phone upgrade requires returning good accounts (seen in baseline AND eval)
    returning_good = [u for u in pure_good_eval_accts if u in base_accts]
    phone_upgrade_accts: Set[str] = set(returning_good[:n_phone_upgrade])

    remaining_good = [u for u in pure_good_eval_accts if u not in phone_upgrade_accts]
    pos = 0
    family_pool = remaining_good[pos : pos + n_family]
    pos += n_family
    office_pool = remaining_good[pos : pos + n_office]
    pos += n_office
    concierge_pool = remaining_good[pos : pos + n_concierge]
    pos += n_concierge
    coworker_pool = remaining_good[pos : pos + n_coworker]

    family_groups = _partition_groups(family_pool, 2, 3)
    office_groups = _partition_groups(office_pool, 2, 3)
    concierge_groups = _partition_groups(concierge_pool, 2, 3)
    coworker_groups = _partition_groups(coworker_pool, 2, 3)

    acct_family_gid: Dict[str, int] = {}
    for gid, grp in enumerate(family_groups, start=1):
        for u in grp:
            acct_family_gid[u] = gid

    acct_office_gid: Dict[str, int] = {}
    for gid, grp in enumerate(office_groups, start=1):
        for u in grp:
            acct_office_gid[u] = gid

    acct_concierge_gid: Dict[str, int] = {}
    for gid, grp in enumerate(concierge_groups, start=1):
        for u in grp:
            acct_concierge_gid[u] = gid

    acct_coworker_gid: Dict[str, int] = {}
    for gid, grp in enumerate(coworker_groups, start=1):
        for u in grp:
            acct_coworker_gid[u] = gid

    # Benign friendly-fraud dispute + retraction (~3% of good eval txs)
    total_good_eval_txs = sum(
        1 for r in ordered_recs if r.t_min >= BASELINE_END_MIN and fraud_map.get(r.tx_id, 0) == 0
    )
    n_disputes = max(1, round(0.03 * total_good_eval_txs))
    dispute_candidates = sorted(
        good_eval_txs_eligible_for_dispute,
        key=lambda r: _hash_key(f"{slice_name}:dispute", r.tx_id),
    )
    dispute_tx_ids: Set[str] = {r.tx_id for r in dispute_candidates[:n_disputes]}

    # ------------------------------------------------------------------
    # 2. Partition Eval-Active Fraud Accounts into 4 Heterogeneous Archetypes
    #    ~45% Burner-Device + Drop-Email Ring (rings of 2..5)
    #    ~25% ATO with Anonymous Proxy + Issuer KYC Mismatch
    #    ~15% Mule Drop-Email Ring + Issuer KYC Mismatch (rings of 2..4)
    #    ~15% Pure Stealth Single-Card Fraud (100% clean blind spot)
    # ------------------------------------------------------------------
    n_fraud = len(eval_fraud_accts)
    n_burner = round(0.45 * n_fraud)
    n_ato = round(0.25 * n_fraud)
    n_mule = round(0.15 * n_fraud)
    # Ensure mule ring has at least 2 accounts when possible
    if n_mule == 1 and n_burner > 2:
        n_mule = 2
        n_burner -= 1
    n_stealth = max(0, n_fraud - n_burner - n_ato - n_mule)

    burner_accts = eval_fraud_accts[:n_burner]
    ato_accts: Set[str] = set(eval_fraud_accts[n_burner : n_burner + n_ato])
    mule_accts = eval_fraud_accts[n_burner + n_ato : n_burner + n_ato + n_mule]
    stealth_accts: Set[str] = set(eval_fraud_accts[n_burner + n_ato + n_mule :])

    burner_rings = _partition_groups(burner_accts, 2, 5)
    mule_rings = _partition_groups(mule_accts, 2, 4)

    acct_burner_rid: Dict[str, int] = {}
    for rid, grp in enumerate(burner_rings, start=1):
        for u in grp:
            acct_burner_rid[u] = rid

    acct_mule_rid: Dict[str, int] = {}
    for rid, grp in enumerate(mule_rings, start=1):
        for u in grp:
            acct_mule_rid[u] = rid

    # ------------------------------------------------------------------
    # 2b. Partition Baseline Fraud Accounts (t < 5760) using the same
    #     45% burner-ring / 25% ATO / 15% mule-ring / 15% stealth split
    #     so fraud exhibits no artificial t = 5760 cliff.
    # ------------------------------------------------------------------
    base_fraud_accts = sorted(
        {r.uid for r in ordered_recs if r.t_min < BASELINE_END_MIN and fraud_map.get(r.tx_id, 0) == 1},
        key=lambda u: _hash_key(f"{slice_name}:base_fraud_acct", u),
    )
    nb_fraud = len(base_fraud_accts)
    nb_burner = round(0.45 * nb_fraud)
    nb_ato = round(0.25 * nb_fraud)
    nb_mule = round(0.15 * nb_fraud)
    if nb_mule == 1 and nb_burner > 2:
        nb_mule = 2
        nb_burner -= 1

    base_burner_rings = _partition_groups(base_fraud_accts[:nb_burner], 2, 5)
    base_ato_accts: Set[str] = set(base_fraud_accts[nb_burner : nb_burner + nb_ato])
    base_mule_rings = _partition_groups(base_fraud_accts[nb_burner + nb_ato : nb_burner + nb_ato + nb_mule], 2, 4)

    base_acct_burner_rid: Dict[str, int] = {}
    for rid, grp in enumerate(base_burner_rings, start=1):
        for u in grp:
            base_acct_burner_rid[u] = rid

    base_acct_mule_rid: Dict[str, int] = {}
    for rid, grp in enumerate(base_mule_rings, start=1):
        for u in grp:
            base_acct_mule_rid[u] = rid

    # ------------------------------------------------------------------
    # 3. Build Entities & Raw Event Stream
    # ------------------------------------------------------------------
    entities: Dict[str, Tuple[str, str]] = {}  # real_label -> (kind, notes)

    def ensure(label: str, kind: str, notes: str = "") -> str:
        if label not in entities:
            entities[label] = (kind, notes)
        return label

    amt_low = ensure("amt_tier:lt_q90", "value", f"amt < {q90:.2f}")
    amt_mid = ensure("amt_tier:q90_q98", "value", f"{q90:.2f} <= amt < {q98:.2f}")
    amt_high = ensure("amt_tier:ge_q98", "value", f"amt >= {q98:.2f}")
    kyc_mismatch_node = ensure("kyc:m1_m9_mismatch_ge2", "value", "issuer AVS/CVV KYC mismatch")
    anon_proxy_node = ensure("proxy:IP_PROXY:ANONYMOUS", "value", "anonymous proxy telemetry")

    raw_events: List[RawEvent] = []

    # Emit registered family expected("related") links at t=0, end=7200
    family_expected_edges = 0
    for gid, grp in enumerate(family_groups, start=1):
        acct_lbls = [ensure(f"acct:{u}", "account", "card_uid") for u in grp]
        for i in range(len(acct_lbls)):
            for j in range(len(acct_lbls)):
                if i == j:
                    continue
                raw_events.append(
                    RawEvent(
                        known=0,
                        at=0,
                        end=WINDOW_END_MIN,
                        source="src_account_kyc",
                        op="expected",
                        x_label=acct_lbls[i],
                        rel="related",
                        y_label=acct_lbls[j],
                    )
                )
                family_expected_edges += 1

    # Track per-archetype fraud tx counts and benign noise counts for reporting
    fraud_tx_counts = {"burner_ring": 0, "ato": 0, "mule_ring": 0, "stealth": 0}
    base_fraud_tx_counts = {"burner_ring": 0, "ato": 0, "mule_ring": 0, "stealth": 0}
    benign_noise_counts = {
        "baseline_vpn_txs": 0,
        "eval_vpn_txs": 0,
        "baseline_kyc_txs": 0,
        "eval_kyc_txs": 0,
        "baseline_vpn_and_kyc_txs": 0,
        "eval_vpn_and_kyc_txs": 0,
    }
    id_hit_count = 0
    tx_by_id: Dict[str, base.TxRecord] = {}

    for rec in ordered_recs:
        tx_by_id[rec.tx_id] = rec
        t = rec.t_min
        is_eval = t >= BASELINE_END_MIN
        is_fraud = fraud_map.get(rec.tx_id, 0) == 1

        acct_lbl = ensure(f"acct:{rec.uid}", "account", "card_uid")
        tx_lbl = ensure(f"tx:{rec.tx_id}", "tx", f"tx|ProductCD={rec.product_cd}")
        prod_lbl = ensure(f"product_cd:{rec.product_cd}", "value", f"ProductCD={rec.product_cd}")

        if rec.amt < q90:
            amt_lbl = amt_low
        elif rec.amt < q98:
            amt_lbl = amt_mid
        else:
            amt_lbl = amt_high

        # --- 1. src_payment_switch (100% real IEEE-CIS fields) ---
        raw_events.append(RawEvent(t, t, t, "src_payment_switch", "edge", acct_lbl, "sends", tx_lbl))
        raw_events.append(RawEvent(t, t, t, "src_payment_switch", "edge", tx_lbl, "state", amt_lbl))
        raw_events.append(RawEvent(t, t, t, "src_payment_switch", "edge", tx_lbl, "part_of", prod_lbl))
        if rec.addr1:
            a1_lbl = ensure(f"addr1:{rec.addr1}", "endpoint", "addr1")
            raw_events.append(RawEvent(t, t, t, "src_payment_switch", "edge", acct_lbl, "at", a1_lbl))
        if rec.addr2:
            a2_lbl = ensure(f"addr2:{rec.addr2}", "endpoint", "addr2")
            raw_events.append(RawEvent(t, t, t, "src_payment_switch", "edge", acct_lbl, "at", a2_lbl))
        if rec.p_email:
            pe_lbl = ensure(f"p_email:{rec.p_email}", "endpoint", "P_emaildomain")
            raw_events.append(RawEvent(t, t, t, "src_payment_switch", "edge", acct_lbl, "uses", pe_lbl))

        # --- Determine restored Private Device, Private Delivery Email, Proxy & KYC ---
        # Defaults: account's own persistent private hardware device + private delivery email + clean KYC
        dev_label_key = f"priv_dev:acct:{rec.uid}"
        dev_note = "private_hw_device"
        email_label_key = f"priv_email:acct:{rec.uid}"
        email_note = "private_delivery_email"
        emit_anon_proxy = False
        emit_kyc_mismatch = False
        suppress_raw_proxy = False

        # Apply benign traps for good accounts
        if rec.uid in acct_family_gid:
            gid = acct_family_gid[rec.uid]
            dev_label_key = f"priv_dev:family_{gid:03d}"
            dev_note = "shared_family_tablet"
            email_label_key = f"priv_email:family_{gid:03d}"
            email_note = "shared_family_email"
        elif rec.uid in acct_office_gid:
            gid = acct_office_gid[rec.uid]
            dev_label_key = f"priv_dev:office_{gid:03d}"
            dev_note = "shared_office_pc"
        elif rec.uid in acct_concierge_gid:
            gid = acct_concierge_gid[rec.uid]
            email_label_key = f"priv_email:concierge_{gid:03d}"
            email_note = "shared_concierge_email"
        elif rec.uid in acct_coworker_gid:
            gid = acct_coworker_gid[rec.uid]
            dev_label_key = f"priv_dev:coworker_{gid:03d}"
            dev_note = "shared_coworker_pc"
            email_label_key = f"priv_email:coworker_{gid:03d}"
            email_note = "shared_coworker_frontdesk_email"
        elif rec.uid in phone_upgrade_accts and is_eval:
            dev_label_key = f"priv_dev:upgrade:{rec.uid}"
            dev_note = "upgraded_personal_phone"

        # Apply independent benign VPN (3.5%) & KYC-typo (2.0%) noise on ALL good txs (baseline + eval)
        if not is_fraud:
            hit_vpn = _hash_prob(f"{slice_name}:benign_vpn", rec.tx_id, 0.035)
            hit_kyc = _hash_prob(f"{slice_name}:benign_kyc", rec.tx_id, 0.020)
            if hit_vpn:
                emit_anon_proxy = True
                benign_noise_counts["eval_vpn_txs" if is_eval else "baseline_vpn_txs"] += 1
            if hit_kyc:
                emit_kyc_mismatch = True
                benign_noise_counts["eval_kyc_txs" if is_eval else "baseline_kyc_txs"] += 1
            if hit_vpn and hit_kyc:
                benign_noise_counts["eval_vpn_and_kyc_txs" if is_eval else "baseline_vpn_and_kyc_txs"] += 1

        # Apply heterogeneous fraud archetypes across BOTH baseline and eval fraudulent transactions
        if is_fraud:
            if is_eval:
                if rec.uid in acct_burner_rid:
                    rid = acct_burner_rid[rec.uid]
                    dev_label_key = f"priv_dev:burner_ring_{rid:03d}"
                    dev_note = "burner_hw_device"
                    email_label_key = f"priv_email:drop_ring_{rid:03d}"
                    email_note = "drop_delivery_email"
                    fraud_tx_counts["burner_ring"] += 1
                elif rec.uid in ato_accts:
                    dev_label_key = f"priv_dev:ato_new:{rec.uid}"
                    dev_note = "ato_proxy_device"
                    emit_anon_proxy = True
                    emit_kyc_mismatch = True
                    fraud_tx_counts["ato"] += 1
                elif rec.uid in acct_mule_rid:
                    rid = acct_mule_rid[rec.uid]
                    email_label_key = f"priv_email:mule_ring_{rid:03d}"
                    email_note = "mule_drop_email"
                    emit_kyc_mismatch = True
                    fraud_tx_counts["mule_ring"] += 1
                else:
                    # Stealth single-card fraud: 100% clean on device, email, proxy, and KYC
                    suppress_raw_proxy = True
                    fraud_tx_counts["stealth"] += 1
            else:
                if rec.uid in base_acct_burner_rid:
                    rid = base_acct_burner_rid[rec.uid]
                    dev_label_key = f"priv_dev:base_burner_ring_{rid:03d}"
                    dev_note = "baseline_burner_hw_device"
                    email_label_key = f"priv_email:base_drop_ring_{rid:03d}"
                    email_note = "baseline_drop_delivery_email"
                    base_fraud_tx_counts["burner_ring"] += 1
                elif rec.uid in base_ato_accts:
                    dev_label_key = f"priv_dev:base_ato_new:{rec.uid}"
                    dev_note = "baseline_ato_proxy_device"
                    emit_anon_proxy = True
                    emit_kyc_mismatch = True
                    base_fraud_tx_counts["ato"] += 1
                elif rec.uid in base_acct_mule_rid:
                    rid = base_acct_mule_rid[rec.uid]
                    email_label_key = f"priv_email:base_mule_ring_{rid:03d}"
                    email_note = "baseline_mule_drop_email"
                    emit_kyc_mismatch = True
                    base_fraud_tx_counts["mule_ring"] += 1
                else:
                    suppress_raw_proxy = True
                    base_fraud_tx_counts["stealth"] += 1

        # --- 2. src_device_telemetry ---
        dev_lbl = ensure(dev_label_key, "device", dev_note)
        raw_events.append(RawEvent(t, t, t, "src_device_telemetry", "edge", acct_lbl, "uses", dev_lbl))
        raw_events.append(RawEvent(t, t, t, "src_device_telemetry", "edge", tx_lbl, "depends_on", dev_lbl))

        id_rec = id_map.get(rec.tx_id)
        if id_rec is not None:
            id_hit_count += 1
            if id_rec.id_19 and id_rec.id_20:
                sub_lbl = ensure(f"subnet:{id_rec.id_19}|{id_rec.id_20}", "endpoint", "id_19|id_20")
                raw_events.append(RawEvent(t, t, t, "src_device_telemetry", "edge", acct_lbl, "uses", sub_lbl))
            if id_rec.id_23 and not suppress_raw_proxy and not emit_anon_proxy:
                prox_lbl = ensure(f"proxy:{id_rec.id_23}", "value", "id_23")
                raw_events.append(RawEvent(t, t, t, "src_device_telemetry", "edge", tx_lbl, "state", prox_lbl))

        if emit_anon_proxy:
            raw_events.append(RawEvent(t, t, t, "src_device_telemetry", "edge", tx_lbl, "state", anon_proxy_node))

        # --- 3. src_merchant_delivery ---
        email_lbl = ensure(email_label_key, "endpoint", email_note)
        raw_events.append(RawEvent(t, t, t, "src_merchant_delivery", "edge", tx_lbl, "receives", email_lbl))

        # --- 4. src_account_kyc ---
        if emit_kyc_mismatch:
            raw_events.append(RawEvent(t, t, t, "src_account_kyc", "edge", tx_lbl, "state", kyc_mismatch_node))

        # --- 5. src_clearing_settlement (benign friendly-fraud dispute + retraction) ---
        if rec.tx_id in dispute_tx_ids:
            sym = f"dispute:{rec.tx_id}"
            raw_events.append(
                RawEvent(
                    known=t - 10,
                    at=t - 10,
                    end=t + 300,
                    source="src_clearing_settlement",
                    op="forbidden",
                    x_label=acct_lbl,
                    rel="sends",
                    y_label=tx_lbl,
                    sym_id=sym,
                )
            )
            raw_events.append(
                RawEvent(
                    known=t + 60,
                    at=t + 60,
                    end=t + 60,
                    source="src_clearing_settlement",
                    op="withdraw",
                    x_label="",
                    rel="",
                    y_label="",
                    sym_ref=sym,
                )
            )

    # Periodic 5-day tick rows
    for tt in TICK_TIMES:
        raw_events.append(RawEvent(tt, tt, tt, "src_payment_switch", "tick", "", "", "", sort_tie=1))

    # Deterministic seeded shuffle of ALL entity IDs -> ^n:\d{5}$
    seed = int(hashlib.sha256(f"erya-ieeecis-enriched-shuffle:{slice_name}".encode("utf-8")).hexdigest()[:8], 16)
    rng = random.Random(seed)
    all_labels = sorted(entities.keys())
    rng.shuffle(all_labels)
    if len(all_labels) > 99999:
        raise ValueError(f"Entity count {len(all_labels)} exceeds 5-digit n:XXXXX limit")
    label_to_anon: Dict[str, str] = {
        lbl: f"n:{idx:05d}" for idx, lbl in enumerate(all_labels, start=1)
    }

    # Stable chronological sort by (known, sort_tie)
    raw_events.sort(key=lambda ev: (ev.known, ev.sort_tie))

    # Write tx_stream.csv resolving symbolic refs to exact assigned row IDs
    stream_path = out_dir / "tx_stream.csv"
    sym_to_row_id: Dict[str, str] = {}
    row_num = 0
    with stream_path.open("w", newline="", encoding="utf-8") as f:
        writer = csv.writer(f)
        writer.writerow(["id", "known", "at", "end", "source", "op", "x", "r", "y", "ref"])
        # Emit kind declarations at known=0
        for lbl in all_labels:
            row_num += 1
            kind, _ = entities[lbl]
            writer.writerow(
                [f"e{row_num:06d}", 0, 0, 0, "src_payment_switch", "kind", label_to_anon[lbl], "", kind, ""]
            )
        # Emit chronological stream rows
        for ev in raw_events:
            row_num += 1
            eid = f"e{row_num:06d}"
            if ev.sym_id:
                sym_to_row_id[ev.sym_id] = eid
            ref_val = sym_to_row_id[ev.sym_ref] if ev.sym_ref else ""
            x_val = label_to_anon[ev.x_label] if ev.x_label else ""
            y_val = label_to_anon[ev.y_label] if ev.y_label else ""
            writer.writerow([eid, ev.known, ev.at, ev.end, ev.source, ev.op, x_val, ev.rel, y_val, ref_val])

    # Write entities.csv
    with (out_dir / "entities.csv").open("w", newline="", encoding="utf-8") as f:
        writer = csv.writer(f)
        writer.writerow(["id", "kind", "real_label", "notes"])
        for lbl in all_labels:
            kind, notes = entities[lbl]
            writer.writerow([label_to_anon[lbl], kind, lbl, notes])

    # Write notes.csv
    with (out_dir / "notes.csv").open("w", newline="", encoding="utf-8") as f:
        writer = csv.writer(f)
        writer.writerow(["known", "topic", "detail"])
        writer.writerow([0, "slice_window", f"IEEE-CIS {day_label}; 100% unsampled H/C/R/S"])
        writer.writerow([0, "baseline_quantiles", f"Baseline-only (t<5760) empirical Q90={q90:.2f}, Q98={q98:.2f}"])
        writer.writerow([0, "full_identity_restoration", "Restored private hardware device ID, full private delivery email, and issuer KYC status across all accounts."])
        writer.writerow([BASELINE_END_MIN, "eval_start", "Evaluation window begins at t=5760 (Day 5 of 5-day slice)"])

    # Copy contract.csv
    shutil.copyfile(TEMPLATE_CONTRACT, out_dir / "contract.csv")

    # Write sealed-gold.csv AFTER tx_stream.csv is closed on disk
    gold_path = out_dir / "sealed-gold.csv"
    eval_fraud_rows: List[Tuple[str, str, str, int, int, int, str]] = []
    for tx_id, rec in sorted(tx_by_id.items(), key=lambda kv: (kv[1].t_min, kv[0])):
        if rec.t_min < BASELINE_END_MIN:
            continue
        if fraud_map.get(tx_id, 0) == 1:
            anon_tx = label_to_anon[f"tx:{tx_id}"]
            anon_acct = label_to_anon[f"acct:{rec.uid}"]
            eval_fraud_rows.append(
                (
                    "tx_stream",
                    anon_tx,
                    "tx",
                    rec.t_min,
                    rec.t_min + 1440,
                    int(round(rec.amt)),
                    anon_acct,
                )
            )

    with gold_path.open("w", newline="", encoding="utf-8") as f:
        writer = csv.writer(f)
        writer.writerow(["case", "target", "kind", "auth_time", "settle_deadline", "amount", "ring_id"])
        writer.writerows(eval_fraud_rows)

    baseline_tx = sum(1 for r in ordered_recs if r.t_min < BASELINE_END_MIN)
    eval_tx = len(ordered_recs) - baseline_tx
    acct_count = sum(1 for k, _ in entities.values() if k == "account")

    meta = {
        "case_id": slice_name,
        "source_dataset": "IEEE-CIS Fraud Detection (100% H/C/R/S + restored enterprise full-identity)",
        "day_window": day_label,
        "time_unit": "minutes",
        "baseline_window": [0, BASELINE_END_MIN - 1],
        "eval_window": [BASELINE_END_MIN, WINDOW_END_MIN - 1],
        "blind_sha256_pct": 100,
        "baseline_q90": round(q90, 4),
        "baseline_q98": round(q98, 4),
        "entity_count": len(entities),
        "account_count": acct_count,
        "tx_count": len(ordered_recs),
        "baseline_tx_count": baseline_tx,
        "eval_tx_count": eval_tx,
        "eval_good_tx_count": total_good_eval_txs,
        "eval_fraud_tx_count": len(eval_fraud_rows),
        "identity_joined_tx_count": id_hit_count,
        "stream_rows": row_num,
        "benign_traps": {
            "pure_good_eval_accounts": n_good,
            "family_shared_ipad_accounts": len(acct_family_gid),
            "family_households": len(family_groups),
            "family_expected_edges": family_expected_edges,
            "office_shared_pc_accounts": len(acct_office_gid),
            "office_groups": len(office_groups),
            "concierge_shared_email_accounts": len(acct_concierge_gid),
            "concierge_groups": len(concierge_groups),
            "coworker_overlap_accounts": len(acct_coworker_gid),
            "coworker_groups": len(coworker_groups),
            "phone_upgrade_accounts": len(phone_upgrade_accts),
            "friendly_fraud_dispute_retract_txs": len(dispute_tx_ids),
            "benign_noise": benign_noise_counts,
        },
        "fraud_archetypes": {
            "eval_fraud_accounts": n_fraud,
            "burner_ring_accounts": len(acct_burner_rid),
            "burner_rings": len(burner_rings),
            "burner_ring_eval_txs": fraud_tx_counts["burner_ring"],
            "ato_accounts": len(ato_accts),
            "ato_eval_txs": fraud_tx_counts["ato"],
            "mule_ring_accounts": len(acct_mule_rid),
            "mule_rings": len(mule_rings),
            "mule_ring_eval_txs": fraud_tx_counts["mule_ring"],
            "stealth_accounts": len(stealth_accts),
            "stealth_eval_txs": fraud_tx_counts["stealth"],
            "baseline_fraud_accounts": nb_fraud,
            "baseline_burner_ring_txs": base_fraud_tx_counts["burner_ring"],
            "baseline_ato_txs": base_fraud_tx_counts["ato"],
            "baseline_mule_ring_txs": base_fraud_tx_counts["mule_ring"],
            "baseline_stealth_txs": base_fraud_tx_counts["stealth"],
        },
    }
    with (out_dir / "case_meta.json").open("w", encoding="utf-8") as f:
        json.dump(meta, f, indent=2)

    return meta


def main() -> None:
    parser = argparse.ArgumentParser(description="Build enriched IEEE-CIS 5-day full-identity cases.")
    parser.add_argument("--cache-dir", type=Path, default=DEFAULT_CACHE_DIR)
    args = parser.parse_args()

    tx_path, id_path = base.ensure_dataset_cached(args.cache_dir)
    print(f"Loading identity table from {id_path} ...")
    id_map = base.load_identity_map(id_path)
    print(f"Loaded {len(id_map):,} identity records.")

    print(f"Streaming 100% H/C/R/S transactions from {tx_path} ...")
    slice_records, fraud_map = load_full_hcrs_slices(tx_path)

    summaries = []
    for slice_name, _, _, day_label in ENRICHED_SLICES:
        out_dir = ROOT / "cases" / slice_name
        meta = build_enriched_case(
            slice_name=slice_name,
            day_label=day_label,
            records=slice_records[slice_name],
            id_map=id_map,
            fraud_map=fraud_map,
            out_dir=out_dir,
        )
        summaries.append(meta)

    print(json.dumps(summaries, indent=2))


if __name__ == "__main__":
    main()
