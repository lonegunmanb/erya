"""Pre-blowup lead-time, Cortex token-reduction & held-enrichment grader for examples/sec."""
from __future__ import annotations

import csv
import math
import statistics
from pathlib import Path
from typing import Iterable

HARD_CODES = ("4.02", "1.03")
SOFT_CODES = ("3.01",)


def classify_blowup_stratum(raw_type: str) -> str:
    """Map raw gold item tags (e.g. '4.02|3.01', '4.02_restatement', '1.03') to stratum."""
    s = (raw_type or "").strip()
    has_402 = "4.02" in s
    has_103 = "1.03" in s
    if has_402 and has_103:
        return "hard_both"
    if has_402:
        return "hard_402"
    if has_103:
        return "hard_103"
    if "3.01" in s:
        return "delisting_301_only"
    return "other"


def hypergeom_pvalue_at_least(N: int, K: int, n: int, k: int) -> float | None:
    """Exact one-sided hypergeometric p-value P(X >= k) using stdlib math.comb."""
    if N <= 0 or K <= 0 or n <= 0 or k <= 0:
        return 1.0 if k <= 0 else None
    denom = math.comb(N, n)
    if denom == 0:
        return None
    upper = min(K, n)
    if k > upper:
        return 0.0
    num = sum(math.comb(K, i) * math.comb(N - K, n - i) for i in range(k, upper + 1))
    return round(min(1.0, num / denom), 6)


def grade_sec_strata(
    all_issuers: set[str],
    first_alert_time: dict[str, float],
    gold_records: dict[str, dict],
    hours_per_day: float = 24.0,
) -> dict[str, dict]:
    """Stratify pre-blowup recall, lead days, full-queue lift, and clean-control lift."""
    N = len(all_issuers)
    alerted = {x: t for x, t in first_alert_time.items() if x in all_issuers}
    n_alerted = len(alerted)
    clean_issuers = {x for x in all_issuers if x not in gold_records}
    fp_clean = {x for x in alerted if x in clean_issuers}

    strata_defs: dict[str, set[str]] = {
        "all_blowups": set(gold_records.keys()) & all_issuers,
        "hard_402_103": {
            x for x, g in gold_records.items()
            if x in all_issuers and g["stratum"] in ("hard_402", "hard_103", "hard_both")
        },
        "hard_402_restatement": {
            x for x, g in gold_records.items()
            if x in all_issuers and g["stratum"] in ("hard_402", "hard_both")
        },
        "hard_103_bankruptcy": {
            x for x, g in gold_records.items()
            if x in all_issuers and g["stratum"] in ("hard_103", "hard_both")
        },
        "delisting_301_only": {
            x for x, g in gold_records.items()
            if x in all_issuers and g["stratum"] == "delisting_301_only"
        },
    }

    out: dict[str, dict] = {}
    wake_rate = (n_alerted / N) if N > 0 else 0.0

    for name, targets in strata_defs.items():
        K = len(targets)
        base_full = (K / N) if N > 0 else 0.0
        clean_universe = K + len(clean_issuers)
        base_clean = (K / clean_universe) if clean_universe > 0 else 0.0

        pre_hits: list[str] = []
        late_hits: list[str] = []
        lead_days: list[float] = []
        hits_30d = 0
        hits_90d = 0
        hits_180d = 0

        for x in targets:
            if x not in alerted:
                continue
            t_alert = alerted[x]
            g = gold_records[x]
            use_hard_ts = name.startswith("hard_") and g.get("hard_deadline") is not None
            deadline = g["hard_deadline"] if use_hard_ts else g["any_deadline"]

            # Strict pre-blowup causality: t_alert < deadline
            if t_alert < deadline:
                pre_hits.append(x)
                ld = (deadline - t_alert) / hours_per_day
                lead_days.append(ld)
                if ld <= 30.0:
                    hits_30d += 1
                if ld <= 90.0:
                    hits_90d += 1
                if ld <= 180.0:
                    hits_180d += 1
            else:
                late_hits.append(x)

        tp = len(pre_hits)
        recall = (tp / K) if K > 0 else None
        full_q_prec = (tp / n_alerted) if n_alerted > 0 else None
        full_q_lift = (full_q_prec / base_full) if (full_q_prec is not None and base_full > 0) else None

        clean_denom = tp + len(fp_clean)
        vs_clean_prec = (tp / clean_denom) if clean_denom > 0 else None
        vs_clean_lift = (vs_clean_prec / base_clean) if (vs_clean_prec is not None and base_clean > 0) else None

        out[name] = dict(
            universe_n=N,
            stratum_positives=K,
            base_rate_full=round(base_full, 5),
            alerted_total=n_alerted,
            wake_rate=round(wake_rate, 4),
            pre_blowup_hits=tp,
            post_blowup_late_hits=len(late_hits),
            pre_blowup_recall=round(recall, 4) if recall is not None else None,
            hits_within_30d=hits_30d,
            hits_within_90d=hits_90d,
            hits_within_180d=hits_180d,
            median_lead_days=round(statistics.median(lead_days), 1) if lead_days else None,
            full_queue_precision=round(full_q_prec, 4) if full_q_prec is not None else None,
            full_queue_lift=round(full_q_lift, 2) if full_q_lift is not None else None,
            vs_clean_precision=round(vs_clean_prec, 4) if vs_clean_prec is not None else None,
            vs_clean_lift=round(vs_clean_lift, 2) if vs_clean_lift is not None else None,
            hypergeom_p_value=hypergeom_pvalue_at_least(N, K, n_alerted, tp),
        )
    return out


def pool_strata_counts(slice_reports: Iterable[dict]) -> dict:
    """Pool 2024 + 2025 holdout counts for high-power significance check on hard blowups."""
    rows = list(slice_reports)
    N = sum(r["universe_n"] for r in rows)
    K = sum(r["stratum_positives"] for r in rows)
    n = sum(r["alerted_total"] for r in rows)
    tp = sum(r["pre_blowup_hits"] for r in rows)
    recall = (tp / K) if K > 0 else None
    wake_rate = (n / N) if N > 0 else 0.0
    lift = (recall / wake_rate) if (recall is not None and wake_rate > 0) else None
    leads = [r["median_lead_days"] for r in rows if r.get("median_lead_days") is not None]
    return dict(
        pooled_universe_n=N,
        pooled_positives=K,
        pooled_alerted=n,
        pooled_pre_hits=tp,
        pooled_recall=round(recall, 4) if recall is not None else None,
        pooled_full_queue_lift=round(lift, 2) if lift is not None else None,
        pooled_hypergeom_p_value=hypergeom_pvalue_at_least(N, K, n, tp),
        pooled_median_lead_days=round(statistics.median(leads), 1) if leads else None,
    )


def load_gold(gold_path: Path) -> dict[str, dict]:
    """Load sealed-gold.csv: issuer_id -> {blowup_time, earliest_precursor, event_type}."""
    gold: dict[str, dict] = {}
    if not gold_path.exists():
        return gold
    with open(gold_path, encoding="utf-8-sig", newline="") as f:
        for r in csv.DictReader(f):
            eid = (r.get("entity_id") or "").strip()
            if not eid:
                continue
            bt = int(r["blowup_time"])
            ep = int(r.get("earliest_precursor") or 0)
            et = (r.get("event_type") or "").strip()
            # Keep earliest blowup timestamp per issuer
            if eid not in gold or bt < gold[eid]["blowup_time"]:
                gold[eid] = dict(blowup_time=bt, earliest_precursor=ep, event_type=et)
    return gold


def load_active_issuers(entities_path: Path, rows: list[dict], eval_start: int) -> set[str]:
    """Count all issuers active in the evaluation period (or present in entities.csv)."""
    all_issuers: set[str] = set()
    if entities_path.exists():
        with open(entities_path, encoding="utf-8-sig", newline="") as f:
            for r in csv.DictReader(f):
                if (r.get("kind") or "").strip() == "issuer":
                    all_issuers.add(r["entity_id"].strip())
    if not all_issuers:
        for r in rows:
            if r["op"] == "kind" and r["y"] == "issuer":
                all_issuers.add(r["x"])
    return all_issuers


def grade_trace(
    trace: list[dict],
    gold_path: Path,
    entities_path: Path,
    rows: list[dict],
    eval_start: int,
) -> dict:
    """Grade an SEC trace strictly requiring t_wake < blowup_time (zero hindsight credit)."""
    gold = load_gold(gold_path)
    all_issuers = load_active_issuers(entities_path, rows, eval_start)
    n_total = len(all_issuers)
    n_gold = len(gold)
    base_rate = (n_gold / n_total) if n_total else 0.0

    # Earliest wake timestamp per issuer during eval (>= eval_start)
    first_wake: dict[str, int] = {}
    held_only_issuers: set[str] = set()
    for step in trace:
        t = step["known"]
        if t < eval_start:
            continue
        for wk in step.get("wake", ()):
            for iss in wk.get("issuers", ()):
                if iss not in first_wake or t < first_wake[iss]:
                    first_wake[iss] = t
        for iss in step.get("held_issuers", ()):
            held_only_issuers.add(iss)

    held_only_issuers -= set(first_wake)

    # Strict pre-blowup check: only t_wake < blowup_time counts as TP!
    tp_180: list[str] = []
    tp_90: list[str] = []
    tp_30: list[str] = []
    lead_days: list[float] = []
    late_only: list[str] = []
    fp_issuers: list[str] = []

    for iss, t_w in sorted(first_wake.items()):
        if iss in gold:
            bt = gold[iss]["blowup_time"]
            if t_w < bt:
                lead_h = bt - t_w
                lead_d = lead_h / 24.0
                if lead_d <= 180.0:
                    tp_180.append(iss)
                    lead_days.append(lead_d)
                else:
                    # Earlier than 180d still counts as valid pre-blowup warning
                    tp_180.append(iss)
                    lead_days.append(lead_d)
                if lead_d >= 90.0:
                    tp_90.append(iss)
                if lead_d >= 30.0:
                    tp_30.append(iss)
            else:
                late_only.append(iss)
        else:
            fp_issuers.append(iss)

    n_woken = len(first_wake)
    n_tp = len(tp_180)
    n_fp = len(fp_issuers) + len(late_only)
    n_benign = max(0, n_total - n_gold)

    recall_180 = (n_tp / n_gold) if n_gold else None
    recall_ge_30d = (len(tp_30) / n_gold) if n_gold else None
    recall_ge_90d = (len(tp_90) / n_gold) if n_gold else None
    precision = (n_tp / n_woken) if n_woken else None
    lift = (precision / base_rate) if (precision is not None and base_rate > 0) else None
    false_wake_rate = (len(fp_issuers) / n_benign) if n_benign else 0.0
    cortex_reduction = (1.0 - (n_woken / n_total)) if n_total else 1.0
    median_lead_days = round(statistics.median(lead_days), 1) if lead_days else None

    # Held sub-threshold enrichment ratio
    held_tp = sum(1 for iss in held_only_issuers if iss in gold)
    held_prec = (held_tp / len(held_only_issuers)) if held_only_issuers else None
    held_lift = (held_prec / base_rate) if (held_prec is not None and base_rate > 0) else None

    return dict(
        total_issuers=n_total,
        gold_blowups=n_gold,
        base_rate=round(base_rate, 4),
        woken_issuers=n_woken,
        tp_pre_blowup=n_tp,
        tp_ge_30d_lead=len(tp_30),
        tp_ge_90d_lead=len(tp_90),
        late_invalid=len(late_only),
        fp_benign=len(fp_issuers),
        recall_pre_blowup=round(recall_180, 4) if recall_180 is not None else None,
        recall_ge_30d_lead=round(recall_ge_30d, 4) if recall_ge_30d is not None else None,
        recall_ge_90d_lead=round(recall_ge_90d, 4) if recall_ge_90d is not None else None,
        median_lead_days=median_lead_days,
        precision=round(precision, 4) if precision is not None else None,
        precision_lift=round(lift, 2) if lift is not None else None,
        false_wake_rate=round(false_wake_rate, 4),
        cortex_review_reduction=round(cortex_reduction, 4),
        held_only_issuers=len(held_only_issuers),
        held_gold_hits=held_tp,
        held_precision=round(held_prec, 4) if held_prec is not None else None,
        held_enrichment_lift=round(held_lift, 2) if held_lift is not None else None,
    )
