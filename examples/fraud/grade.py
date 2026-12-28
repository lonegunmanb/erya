"""Financial transaction anti-fraud grader v2.

Computes T+0 auth-time block recall, T+1 pre-settlement saved GMV ratio,
Tx Queue Bad Ratio (Precision & Lift over natural fraud base rate), False
Decline Rate (FDR), Insult Rate, and separate metrics for multi-source
ProductCD (H/C/R/S) vs all transactions (including single-source W).
"""
from __future__ import annotations

import csv
import json
from pathlib import Path


def _grade_subset(
    tx_calls: list[tuple[int, str]],
    gold_txs: dict[str, dict],
    all_eval_txs: dict[str, int],
    subset_ids: set[str] | None = None,
) -> dict:
    if subset_ids is not None:
        sub_gold = {tid: g for tid, g in gold_txs.items() if tid in subset_ids}
        sub_all = {tid: amt for tid, amt in all_eval_txs.items() if tid in subset_ids}
        sub_calls = [(t, tid) for t, tid in tx_calls if tid in subset_ids]
    else:
        sub_gold = gold_txs
        sub_all = all_eval_txs
        sub_calls = tx_calls

    total_txs = len(sub_all)
    total_fraud_txs = len(sub_gold)
    total_benign_txs = max(total_txs - total_fraud_txs, 0)
    total_fraud_amt = sum(g["amount"] for g in sub_gold.values())
    total_benign_amt = sum(amt for tid, amt in sub_all.items() if tid not in sub_gold)
    base_rate = (total_fraud_txs / total_txs) if total_txs > 0 else 0.0

    # First alert time per tx
    first_hit: dict[str, int] = {}
    dup_post_hit = []
    for t, tid in sub_calls:
        if tid in sub_gold:
            g = sub_gold[tid]
            if g["auth_time"] <= t <= g["settle_deadline"]:
                if tid not in first_hit:
                    first_hit[tid] = t
                else:
                    dup_post_hit.append((t, tid))
            else:
                dup_post_hit.append((t, tid))

    auth_hits = {tid for tid, t in first_hit.items() if t == sub_gold[tid]["auth_time"]}
    pre_settle_hits = set(first_hit.keys())
    fp_txs = {tid for t, tid in sub_calls if tid in sub_all and tid not in sub_gold}

    auth_saved = sum(sub_gold[tid]["amount"] for tid in auth_hits)
    pre_settle_saved = sum(sub_gold[tid]["amount"] for tid in pre_settle_hits)
    fp_amt = sum(sub_all[tid] for tid in fp_txs)

    alerted_unique = len(pre_settle_hits) + len(fp_txs)
    queue_bad_ratio = (len(pre_settle_hits) / alerted_unique) if alerted_unique > 0 else None
    precision_lift = (queue_bad_ratio / base_rate) if (queue_bad_ratio is not None and base_rate > 0) else None

    return dict(
        eval_txs=total_txs,
        fraud_txs=total_fraud_txs,
        base_fraud_rate=round(base_rate, 5),
        alerted_unique_txs=alerted_unique,
        auth_block_hits=len(auth_hits),
        auth_block_recall=(len(auth_hits) / total_fraud_txs) if total_fraud_txs else None,
        auth_saved_gmv_ratio=(auth_saved / total_fraud_amt) if total_fraud_amt else None,
        pre_settle_hits=len(pre_settle_hits),
        pre_settle_recall=(len(pre_settle_hits) / total_fraud_txs) if total_fraud_txs else None,
        pre_settle_saved_gmv=pre_settle_saved,
        total_fraud_gmv=total_fraud_amt,
        pre_settle_saved_gmv_ratio=(pre_settle_saved / total_fraud_amt) if total_fraud_amt else None,
        tx_queue_bad_ratio=queue_bad_ratio,
        precision_lift=round(precision_lift, 2) if precision_lift is not None else None,
        false_decline_txs=len(fp_txs),
        false_decline_rate=(len(fp_txs) / total_benign_txs) if total_benign_txs else 0.0,
        insult_gmv_ratio=(fp_amt / total_benign_amt) if total_benign_amt else 0.0,
        duplicate_post_hit_alerts=len(dup_post_hit),
    )


def grade_trace(
    trace: list[dict],
    gold_path: Path,
    entities_path: Path | None = None,
    stream_rows: list[dict] | None = None,
    eval_start: int = 0,
) -> dict:
    gold_txs: dict[str, dict] = {}
    if gold_path.exists():
        with open(gold_path, encoding="utf-8-sig", newline="") as f:
            for r in csv.DictReader(f):
                if not any((v or "").strip() for v in r.values()):
                    continue
                if r.get("kind") == "tx":
                    gold_txs[r["target"]] = dict(
                        auth_time=int(r["auth_time"]),
                        settle_deadline=int(r["settle_deadline"]),
                        amount=int(float(r.get("amount") or 0)),
                        ring_id=r.get("ring_id") or "",
                    )

    # Collect all eval tx IDs, amounts (from entities.csv or gold), and ProductCD split
    all_eval_txs: dict[str, int] = {}
    hcrs_txs: set[str] = set()
    w_txs: set[str] = set()
    if stream_rows is not None:
        tx_nodes = {r["x"] for r in stream_rows if r["op"] == "kind" and r["y"] == "tx"}
        for r in stream_rows:
            if r["op"] == "edge" and r["r"] == "sends" and r["y"] in tx_nodes and r["k"] >= eval_start:
                all_eval_txs[r["y"]] = gold_txs[r["y"]]["amount"] if r["y"] in gold_txs else 100
    if entities_path and entities_path.exists():
        with open(entities_path, encoding="utf-8-sig", newline="") as f:
            for r in csv.DictReader(f):
                tid = r["id"]
                if tid in all_eval_txs:
                    notes = r.get("notes") or ""
                    for part in notes.split("|"):
                        if part.startswith("amt="):
                            try:
                                all_eval_txs[tid] = int(round(float(part.split("=", 1)[1])))
                            except ValueError:
                                pass
                        elif part.startswith("ProductCD="):
                            pcd = part.split("=", 1)[1].strip()
                            if pcd == "W":
                                w_txs.add(tid)
                            elif pcd in ("H", "C", "R", "S"):
                                hcrs_txs.add(tid)

    wakes = [(s["known"], wk) for s in trace for wk in s.get("wake", [])]
    tx_calls = [(t, tx) for t, wk in wakes for tx in wk.get("txs", [])]

    res = dict(
        wake_calls=len(wakes),
        held_steps=sum(len(s.get("held", [])) for s in trace),
        overall=_grade_subset(tx_calls, gold_txs, all_eval_txs, None),
    )
    if hcrs_txs:
        res["multisource_hcrs"] = _grade_subset(tx_calls, gold_txs, all_eval_txs, hcrs_txs)
    if w_txs:
        res["single_source_w"] = _grade_subset(tx_calls, gold_txs, all_eval_txs, w_txs)
    return res
