#!/usr/bin/env python3
"""Slice 100% unsampled multi-source (H/C/R/S) real IEEE-CIS holdout windows.

Zero synthetic data, zero `isFraud` leakage, zero banned columns (`C*/D2..15/V*`).
Uses 5-day continuous windows (4x1440m baseline `0..5759` + 1-day eval `5760..7199`)
keeping 100% of real multi-source (`ProductCD in {H,C,R,S}`) transactions so fraud
rings sharing devices/endpoints are never fragmented by account sampling.
"""
from __future__ import annotations

import csv
import json
from pathlib import Path

import adapter_ieeecis as base

FULL_SLICES = [
    ("ieeecis-day90-full", base.DAY_SEC + 89 * base.DAY_SEC, base.DAY_SEC + 94 * base.DAY_SEC, "Day 90..94 (100% H/C/R/S)"),
    ("ieeecis-day120-full", base.DAY_SEC + 119 * base.DAY_SEC, base.DAY_SEC + 124 * base.DAY_SEC, "Day 120..124 (100% H/C/R/S)"),
]


def main() -> None:
    base._assert_no_banned_columns()
    # Temporarily set 5-day window (4x1440m baseline, 1x1440m eval)
    base.SLICE_DAYS = 5
    base.SLICE_SEC = 5 * base.DAY_SEC
    base.BASELINE_END_MIN = 4 * 1440  # 5760m (Day 1..4 baseline, Day 5 eval)

    tx_path, id_path = base.ensure_dataset_cached(base.DEFAULT_CACHE_DIR)
    id_map = base.load_identity_map(id_path)

    slice_records: dict[str, list[base.TxRecord]] = {name: [] for name, _, _, _ in FULL_SLICES}
    sealed_fraud_map: dict[str, int] = {}
    max_end = max(end for _, _, end, _ in FULL_SLICES)

    with tx_path.open("r", encoding="utf-8-sig", newline="") as f:
        reader = csv.DictReader(f)
        for row in reader:
            dt_val = int(float(row["TransactionDT"]))
            if dt_val >= max_end:
                break
            matched = None
            for name, s_start, s_end, _ in FULL_SLICES:
                if s_start <= dt_val < s_end:
                    matched = (name, s_start)
                    break
            if matched is None:
                continue
            pcd = (row.get("ProductCD") or "").strip()
            if pcd not in ("H", "C", "R", "S"):
                continue
            # Pop isFraud immediately into sealed map (Iron Rule 3)
            tx_id = row["TransactionID"].strip()
            sealed_fraud_map[tx_id] = int(float(row.get("isFraud") or 0))

            s_name, s_start = matched
            t_min = (dt_val - s_start) // 60
            amt = float(row["TransactionAmt"])
            d1_raw = (row.get("D1") or "").strip()
            if d1_raw:
                card_birth = round(dt_val / 86400.0 - float(d1_raw))
                uid = "|".join(
                    [(row.get(f"card{k}") or "").strip() for k in range(1, 7)] + [str(card_birth)]
                )
            else:
                uid = f"anon_card|{tx_id}"

            m_f_count = sum(1 for k in range(1, 10) if (row.get(f"M{k}") or "").strip() == "F")
            slice_records[s_name].append(
                base.TxRecord(
                    tx_id=tx_id,
                    t_min=t_min,
                    amt=amt,
                    product_cd=pcd,
                    uid=uid,
                    addr1=(row.get("addr1") or "").strip(),
                    addr2=(row.get("addr2") or "").strip(),
                    p_email=(row.get("P_emaildomain") or "").strip(),
                    r_email=(row.get("R_emaildomain") or "").strip(),
                    kyc_m_f_count=m_f_count,
                )
            )

    summaries = []
    for s_name, _, _, day_label in FULL_SLICES:
        out_dir = base.ROOT / "cases" / s_name
        label_to_anon, tx_by_id, meta = base.build_tx_stream_for_slice(
            slice_name=s_name,
            day_label=day_label,
            records=slice_records[s_name],
            id_map=id_map,
            out_dir=out_dir,
            pct=100,
        )
        # Replace 10-day tick rows with 5-day ticks (baseline 1440..5760, eval every 180m in 5760..7200)
        stream_path = out_dir / "tx_stream.csv"
        with stream_path.open("r", encoding="utf-8-sig", newline="") as f:
            hdr = next(csv.reader(f))
        with stream_path.open("r", encoding="utf-8-sig", newline="") as f:
            kept = [r for r in csv.reader(f)][1:]
            kept = [r for r in kept if r[5] != "tick"]
        tick_times = [1440, 2880, 4320, 5760] + list(range(5940, 7201, 180))
        for ti, tk in enumerate(tick_times, 1):
            kept.append([f"tk5_{ti:03d}", str(tk), str(tk), str(tk), "src_payment_switch", "tick", "", "", "", ""])
        kept.sort(key=lambda r: (int(r[1]), 1 if r[5] == "tick" else 0, r[0]))
        with stream_path.open("w", encoding="utf-8", newline="") as f:
            w = csv.writer(f)
            w.writerow(hdr)
            w.writerows(kept)
        eval_fraud = base.write_sealed_gold(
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
