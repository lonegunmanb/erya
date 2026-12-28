#!/usr/bin/env python3
"""IEEE-CIS Fraud Detection adapter for `examples/fraud/cases/ieeecis-*`.

Zero-Hindsight Scrub v2:
- IRON RULE 3: `isFraud` is popped into a sealed in-memory map immediately on read and
  NEVER passed to stream generation. `sealed-gold.csv` is written ONLY after
  `tx_stream.csv` is closed on disk.
- IRON RULE 4: Banned columns (`C1..C14`, `D2..D15`, `V1..V339`) are NEVER read.
- IRON RULE 5: Blind deterministic `sha256(uid)` sampling with a single fixed `pct`
  across all 3 continuous 10-day slices.
- IRON RULE 6: Amount quantiles (`Q90`, `Q98`) are computed strictly from baseline
  transactions (`t < 11520`).
"""

from __future__ import annotations

import argparse
import csv
import hashlib
import json
import random
import shutil
import urllib.request
from dataclasses import dataclass
from pathlib import Path
from typing import Dict, List, Optional, Tuple

ROOT = Path(__file__).resolve().parent
TEMPLATE_CONTRACT = ROOT / "templates" / "contract.csv"
DEFAULT_CACHE_DIR = Path(
    r"C:\Users\hezijie\.gemini\antigravity\brain\c4ec5e85-6a9c-40c8-8244-379854e85fe3\scratch\ieeecis-data"
)

HF_BASE_URL = "https://huggingface.co/datasets/aliceczr/ieee-fraud-detection/resolve/main"
USER_AGENT = "erya-research/1.0"

DAY_SEC = 86400
SLICE_DAYS = 10
SLICE_SEC = SLICE_DAYS * DAY_SEC  # 864,000s = 14,400m
BASELINE_END_MIN = 8 * 1440  # 11520 (baseline: 0..11519, eval: 11520..14399)

SLICES: List[Tuple[str, int, int, str]] = [
    ("ieeecis-day01-dev", DAY_SEC, DAY_SEC + SLICE_SEC, "Day 1..10"),
    ("ieeecis-day30-holdout", DAY_SEC + 29 * DAY_SEC, DAY_SEC + 39 * DAY_SEC, "Day 30..39"),
    ("ieeecis-day60-holdout", DAY_SEC + 59 * DAY_SEC, DAY_SEC + 69 * DAY_SEC, "Day 60..69"),
]

# Strictly allow-listed columns (NEVER touch C1..C14, D2..D15, V1..V339)
ALLOWED_TX_COLS = (
    "TransactionID",
    "TransactionDT",
    "TransactionAmt",
    "ProductCD",
    "card1",
    "card2",
    "card3",
    "card4",
    "card5",
    "card6",
    "addr1",
    "addr2",
    "P_emaildomain",
    "R_emaildomain",
    "D1",
    "M1",
    "M2",
    "M3",
    "M4",
    "M5",
    "M6",
    "M7",
    "M8",
    "M9",
)
ALLOWED_ID_COLS = ("TransactionID", "DeviceInfo", "id_19", "id_20", "id_23")

BANNED_COL_PREFIXES = ("C", "V")
BANNED_D_COLS = {f"D{i}" for i in range(2, 16)}


def _assert_no_banned_columns() -> None:
    for col in ALLOWED_TX_COLS:
        if col in BANNED_D_COLS:
            raise AssertionError(f"Banned column in allow-list: {col}")
        if col.startswith(BANNED_COL_PREFIXES) and col[1:].isdigit():
            raise AssertionError(f"Banned column in allow-list: {col}")


@dataclass(frozen=True)
class TxRecord:
    tx_id: str
    t_min: int
    amt: float
    product_cd: str
    uid: str
    addr1: str
    addr2: str
    p_email: str
    r_email: str
    kyc_m_f_count: int


@dataclass(frozen=True)
class IdRecord:
    device_info: str
    id_19: str
    id_20: str
    id_23: str


def ensure_dataset_cached(cache_dir: Path) -> Tuple[Path, Path]:
    cache_dir.mkdir(parents=True, exist_ok=True)
    tx_path = cache_dir / "train_transaction.csv"
    id_path = cache_dir / "train_identity.csv"
    for filename, dest in (("train_identity.csv", id_path), ("train_transaction.csv", tx_path)):
        if dest.exists() and dest.stat().st_size > 0:
            continue
        url = f"{HF_BASE_URL}/{filename}"
        req = urllib.request.Request(url, headers={"User-Agent": USER_AGENT})
        print(f"Downloading {url} -> {dest} ...")
        with urllib.request.urlopen(req) as resp, dest.open("wb") as out:
            shutil.copyfileobj(resp, out, length=1024 * 1024)
    return tx_path, id_path


def load_identity_map(id_path: Path) -> Dict[str, IdRecord]:
    id_map: Dict[str, IdRecord] = {}
    with id_path.open("r", encoding="utf-8", newline="") as f:
        reader = csv.reader(f)
        header = next(reader)
        idx = {col: header.index(col) for col in ALLOWED_ID_COLS}
        i_tx = idx["TransactionID"]
        i_dev = idx["DeviceInfo"]
        i_19 = idx["id_19"]
        i_20 = idx["id_20"]
        i_23 = idx["id_23"]
        for row in reader:
            tx_id = row[i_tx].strip()
            if not tx_id:
                continue
            id_map[tx_id] = IdRecord(
                device_info=row[i_dev].strip(),
                id_19=row[i_19].strip(),
                id_20=row[i_20].strip(),
                id_23=row[i_23].strip(),
            )
    return id_map


def blind_sample_uid(uid: str, pct: int) -> bool:
    digest = hashlib.sha256(uid.encode("utf-8")).hexdigest()[:8]
    return (int(digest, 16) % 100) < pct


def load_slices_and_sealed_labels(
    tx_path: Path, pct: int
) -> Tuple[Dict[str, List[TxRecord]], Dict[str, int]]:
    """Single streaming pass over train_transaction.csv.

    Pops `isFraud` immediately into `sealed_fraud_map` (IRON RULE 3) and never reads
    any banned columns (IRON RULE 4).
    """
    _assert_no_banned_columns()
    slice_records: Dict[str, List[TxRecord]] = {name: [] for name, _, _, _ in SLICES}
    sealed_fraud_map: Dict[str, int] = {}

    with tx_path.open("r", encoding="utf-8", newline="") as f:
        reader = csv.reader(f)
        header = next(reader)
        idx = {col: header.index(col) for col in ALLOWED_TX_COLS}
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

        min_dt = min(start for _, start, _, _ in SLICES)
        max_dt = max(end for _, _, end, _ in SLICES)

        for row in reader:
            dt_val = float(row[i_dt])
            if dt_val < min_dt or dt_val >= max_dt:
                continue

            # Find matching slice (if any)
            matched_slice: Optional[Tuple[str, int]] = None
            for name, start, end, _ in SLICES:
                if start <= dt_val < end:
                    matched_slice = (name, start)
                    break
            if matched_slice is None:
                continue

            tx_id = row[i_tx].strip()
            # IRON RULE 3: pop isFraud into sealed map immediately, never touch during stream build
            is_fraud = int(float(row[i_fraud]))
            sealed_fraud_map[tx_id] = is_fraud

            d1_raw = row[i_d1].strip()
            if d1_raw:
                card_parts = [row[ci].strip() for ci in i_cards]
                anchor_day = round(dt_val / DAY_SEC - float(d1_raw))
                uid = "|".join(card_parts + [str(anchor_day)])
            else:
                uid = f"anon_card|{tx_id}"

            if not blind_sample_uid(uid, pct):
                continue

            slice_name, slice_start = matched_slice
            t_min = int((dt_val - slice_start) // 60)
            m_f_count = sum(1 for mi in i_ms if row[mi].strip() == "F")

            slice_records[slice_name].append(
                TxRecord(
                    tx_id=tx_id,
                    t_min=t_min,
                    amt=float(row[i_amt]),
                    product_cd=row[i_prod].strip() or "UNK",
                    uid=uid,
                    addr1=row[i_addr1].strip(),
                    addr2=row[i_addr2].strip(),
                    p_email=row[i_pemail].strip(),
                    r_email=row[i_remail].strip(),
                    kyc_m_f_count=m_f_count,
                )
            )

    return slice_records, sealed_fraud_map


def compute_baseline_quantiles(records: List[TxRecord]) -> Tuple[float, float]:
    """IRON RULE 6: Empirical Q90 and Q98 strictly from baseline (t < 11520)."""
    base_amts = sorted(rec.amt for rec in records if rec.t_min < BASELINE_END_MIN)
    if not base_amts:
        raise ValueError("No baseline transactions found for quantile computation")
    n = len(base_amts)
    q90 = base_amts[int(0.90 * (n - 1))]
    q98 = base_amts[int(0.98 * (n - 1))]
    return q90, q98


def build_tx_stream_for_slice(
    *,
    slice_name: str,
    day_label: str,
    records: List[TxRecord],
    id_map: Dict[str, IdRecord],
    out_dir: Path,
    pct: int,
) -> Tuple[Dict[str, str], Dict[str, TxRecord], dict]:
    """Build and write `tx_stream.csv`, `entities.csv`, `notes.csv`, `contract.csv`, `case_meta.json`.

    Notice `sealed_fraud_map` is NOT an argument — physically impossible to leak `isFraud`!
    Returns `(label_to_anon, tx_by_id, meta)` so `write_sealed_gold` can run AFTER disk write.
    """
    out_dir.mkdir(parents=True, exist_ok=True)
    q90, q98 = compute_baseline_quantiles(records)

    entities: Dict[str, Tuple[str, str]] = {}  # real_label -> (kind, notes)

    def ensure(label: str, kind: str, notes: str = "") -> str:
        if label not in entities:
            entities[label] = (kind, notes)
        return label

    amt_low = ensure("amt_tier:lt_q90", "value", f"amt < {q90:.2f}")
    amt_mid = ensure("amt_tier:q90_q98", "value", f"{q90:.2f} <= amt < {q98:.2f}")
    amt_high = ensure("amt_tier:ge_q98", "value", f"amt >= {q98:.2f}")
    kyc_mismatch_node = ensure("kyc:m1_m9_mismatch_ge2", "value", "at least 2 of M1..M9 == F")

    raw_rows: List[Tuple[int, str, str, str, str, str]] = []
    # tuple: (known, source, op, x_label, r, y_label)

    # Sort records chronologically by t_min, then tx_id for determinism
    ordered_recs = sorted(records, key=lambda rec: (rec.t_min, rec.tx_id))
    tx_by_id: Dict[str, TxRecord] = {}
    id_hit_count = 0

    for rec in ordered_recs:
        tx_by_id[rec.tx_id] = rec
        t = rec.t_min
        acct_lbl = ensure(f"acct:{rec.uid}", "account", "card_uid")
        tx_lbl = ensure(f"tx:{rec.tx_id}", "tx", f"tx|ProductCD={rec.product_cd}")
        prod_lbl = ensure(f"product_cd:{rec.product_cd}", "value", f"ProductCD={rec.product_cd}")

        if rec.amt < q90:
            amt_lbl = amt_low
        elif rec.amt < q98:
            amt_lbl = amt_mid
        else:
            amt_lbl = amt_high

        # 1. src_payment_switch
        raw_rows.append((t, "src_payment_switch", "edge", acct_lbl, "sends", tx_lbl))
        raw_rows.append((t, "src_payment_switch", "edge", tx_lbl, "state", amt_lbl))
        raw_rows.append((t, "src_payment_switch", "edge", tx_lbl, "part_of", prod_lbl))
        if rec.addr1:
            a1_lbl = ensure(f"addr1:{rec.addr1}", "endpoint", "addr1")
            raw_rows.append((t, "src_payment_switch", "edge", acct_lbl, "at", a1_lbl))
        if rec.addr2:
            a2_lbl = ensure(f"addr2:{rec.addr2}", "endpoint", "addr2")
            raw_rows.append((t, "src_payment_switch", "edge", acct_lbl, "at", a2_lbl))
        if rec.p_email:
            pe_lbl = ensure(f"p_email:{rec.p_email}", "endpoint", "P_emaildomain")
            raw_rows.append((t, "src_payment_switch", "edge", acct_lbl, "uses", pe_lbl))

        # 2. src_device_telemetry (ONLY for transactions present in train_identity.csv)
        id_rec = id_map.get(rec.tx_id)
        if id_rec is not None:
            id_hit_count += 1
            if id_rec.device_info:
                dev_lbl = ensure(f"device:{id_rec.device_info}", "device", "DeviceInfo")
                raw_rows.append((t, "src_device_telemetry", "edge", acct_lbl, "uses", dev_lbl))
                raw_rows.append((t, "src_device_telemetry", "edge", tx_lbl, "depends_on", dev_lbl))
            if id_rec.id_19 and id_rec.id_20:
                sub_lbl = ensure(f"subnet:{id_rec.id_19}|{id_rec.id_20}", "endpoint", "id_19|id_20")
                raw_rows.append((t, "src_device_telemetry", "edge", acct_lbl, "uses", sub_lbl))
            if id_rec.id_23:
                prox_lbl = ensure(f"proxy:{id_rec.id_23}", "value", "id_23")
                raw_rows.append((t, "src_device_telemetry", "edge", tx_lbl, "state", prox_lbl))

        # 3. src_account_kyc
        if rec.kyc_m_f_count >= 2:
            raw_rows.append((t, "src_account_kyc", "edge", tx_lbl, "state", kyc_mismatch_node))

        # 4. src_merchant_delivery
        if rec.r_email:
            re_lbl = ensure(f"r_email:{rec.r_email}", "endpoint", "R_emaildomain")
            raw_rows.append((t, "src_merchant_delivery", "edge", tx_lbl, "receives", re_lbl))

    # Periodic tick rows: baseline boundaries + every 180m in eval
    tick_times = [2880, 5760, 8640, 11520] + list(range(11700, 14401, 180))
    for tt in tick_times:
        raw_rows.append((tt, "src_payment_switch", "tick", "", "", ""))

    # Deterministic seeded shuffle of ALL entity IDs -> ^n:\d{5}$
    seed = int(hashlib.sha256(f"erya-ieeecis-shuffle:{slice_name}".encode("utf-8")).hexdigest()[:8], 16)
    rng = random.Random(seed)
    all_labels = sorted(entities.keys())
    rng.shuffle(all_labels)
    label_to_anon: Dict[str, str] = {
        lbl: f"n:{idx:05d}" for idx, lbl in enumerate(all_labels, start=1)
    }

    # Sort event rows stably by known
    raw_rows.sort(key=lambda item: item[0])

    # Write tx_stream.csv
    stream_path = out_dir / "tx_stream.csv"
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
        for known, source, op, x_lbl, rel, y_lbl in raw_rows:
            row_num += 1
            x_val = label_to_anon[x_lbl] if x_lbl else ""
            y_val = label_to_anon[y_lbl] if y_lbl else ""
            writer.writerow(
                [f"e{row_num:06d}", known, known, known, source, op, x_val, rel, y_val, ""]
            )

    # Write entities.csv
    entities_path = out_dir / "entities.csv"
    with entities_path.open("w", newline="", encoding="utf-8") as f:
        writer = csv.writer(f)
        writer.writerow(["id", "kind", "real_label", "notes"])
        for lbl in all_labels:
            kind, notes = entities[lbl]
            writer.writerow([label_to_anon[lbl], kind, lbl, notes])

    # Write notes.csv
    notes_path = out_dir / "notes.csv"
    with notes_path.open("w", newline="", encoding="utf-8") as f:
        writer = csv.writer(f)
        writer.writerow(["known", "topic", "detail"])
        writer.writerow([0, "slice_window", f"IEEE-CIS {day_label}; blind sha256 sampling pct={pct}%"])
        writer.writerow([0, "baseline_quantiles", f"Baseline-only (t<11520) empirical Q90={q90:.2f}, Q98={q98:.2f}"])
        writer.writerow([BASELINE_END_MIN, "eval_start", "Evaluation window begins at t=11520 (last 2 days of 10-day slice)"])

    # Copy contract.csv
    shutil.copyfile(TEMPLATE_CONTRACT, out_dir / "contract.csv")

    baseline_tx = sum(1 for r in ordered_recs if r.t_min < BASELINE_END_MIN)
    eval_tx = len(ordered_recs) - baseline_tx
    acct_count = sum(1 for k, _ in entities.values() if k == "account")
    meta = {
        "case_id": slice_name,
        "source_dataset": "IEEE-CIS Fraud Detection (public Kaggle/HF mirror)",
        "day_window": day_label,
        "time_unit": "minutes",
        "baseline_window": [0, BASELINE_END_MIN - 1],
        "eval_window": [BASELINE_END_MIN, 14399],
        "blind_sha256_pct": pct,
        "baseline_q90": round(q90, 4),
        "baseline_q98": round(q98, 4),
        "entity_count": len(entities),
        "account_count": acct_count,
        "tx_count": len(ordered_recs),
        "baseline_tx_count": baseline_tx,
        "eval_tx_count": eval_tx,
        "identity_joined_tx_count": id_hit_count,
        "stream_rows": row_num,
    }
    with (out_dir / "case_meta.json").open("w", encoding="utf-8") as f:
        json.dump(meta, f, indent=2)

    return label_to_anon, tx_by_id, meta


def write_sealed_gold(
    *,
    out_dir: Path,
    label_to_anon: Dict[str, str],
    tx_by_id: Dict[str, TxRecord],
    sealed_fraud_map: Dict[str, int],
) -> int:
    """IRON RULE 3: Called ONLY after `tx_stream.csv` is written and closed on disk."""
    gold_path = out_dir / "sealed-gold.csv"
    eval_fraud_rows: List[Tuple[str, str, str, int, int, int, str]] = []
    for tx_id, rec in sorted(tx_by_id.items(), key=lambda kv: (kv[1].t_min, kv[0])):
        if rec.t_min < BASELINE_END_MIN:
            continue
        if sealed_fraud_map.get(tx_id, 0) == 1:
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
    return len(eval_fraud_rows)


def main() -> None:
    parser = argparse.ArgumentParser(description="Build 3 IEEE-CIS 10-day fraud cases.")
    parser.add_argument("--cache-dir", type=Path, default=DEFAULT_CACHE_DIR)
    parser.add_argument("--pct", type=int, default=6, help="Blind sha256 sampling percentage (default: 6)")
    args = parser.parse_args()

    tx_path, id_path = ensure_dataset_cached(args.cache_dir)
    print(f"Loading identity table from {id_path} ...")
    id_map = load_identity_map(id_path)
    print(f"Loaded {len(id_map):,} identity records.")

    print(f"Streaming transactions from {tx_path} with blind sha256 pct={args.pct}% ...")
    slice_records, sealed_fraud_map = load_slices_and_sealed_labels(tx_path, args.pct)

    summaries = []
    for slice_name, _, _, day_label in SLICES:
        out_dir = ROOT / "cases" / slice_name
        label_to_anon, tx_by_id, meta = build_tx_stream_for_slice(
            slice_name=slice_name,
            day_label=day_label,
            records=slice_records[slice_name],
            id_map=id_map,
            out_dir=out_dir,
            pct=args.pct,
        )
        eval_fraud = write_sealed_gold(
            out_dir=out_dir,
            label_to_anon=label_to_anon,
            tx_by_id=tx_by_id,
            sealed_fraud_map=sealed_fraud_map,
        )
        meta["eval_fraud_tx_count"] = eval_fraud
        summaries.append(meta)

    print(json.dumps(summaries, indent=2))


if __name__ == "__main__":
    main()
