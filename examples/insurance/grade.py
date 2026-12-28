"""Insurance anti-fraud grader v2: separates duplicate post-hit alerts from true
false positives, and reports claim/person/org recall & precision + saved payout.
"""
from __future__ import annotations

import argparse
import csv
import json
import statistics
from pathlib import Path


def grade(gold: Path, out: Path, mode: str) -> list[dict]:
    with open(gold, encoding="utf-8-sig", newline="") as f:
        rows = [r for r in csv.DictReader(f) if any((v or "").strip() for v in r.values())]
    if not rows:
        raise ValueError("no labels")
    for row in rows:
        if "case" not in row and "stream" in row:
            row["case"] = row["stream"]
    report = []
    for case in sorted({d["case"] for d in rows}):
        if Path(case).name != case:
            raise ValueError(case)
        g = [d for d in rows if d["case"] == case]
        trace = [
            json.loads(s)
            for s in (out / (case + "." + mode + ".jsonl")).read_text(encoding="utf8").splitlines()
            if s.strip()
        ]
        wakes = [(s["known"], w) for s in trace for w in s["wake"]]
        claim_calls = [(t, c) for t, w in wakes for c in w.get("claims", [])]
        person_calls = [(t, x) for t, w in wakes for x in w.get("people", [])]
        org_calls = [(t, x) for t, w in wakes for x in w.get("orgs", [])]
        lead_calls = [
            (s["known"], x)
            for s in trace
            for x in set([v[0] for v in s["opened"]] + [x for pair in s["hints"] for x in pair])
        ]

        gold_claim_ids = {d["target"] for d in g if d["kind"] == "claim"}
        gold_person_ids = {d["target"] for d in g if d["kind"] == "person"}
        gold_org_ids = {d["target"] for d in g if d["kind"] == "org"}

        used_claims: set[int] = set()
        used_people: set[int] = set()
        used_orgs: set[int] = set()
        detail = []
        total_fraud_amount = 0
        saved_amount = 0
        rings_total: set[str] = set()
        rings_hit: set[str] = set()
        lead_times = []

        for d in g:
            kind = d["kind"]
            x = d["target"]
            if kind == "none":
                if len(g) != 1:
                    raise ValueError("none cannot be mixed")
                continue
            if kind not in ("claim", "person", "org", "clue"):
                raise ValueError(kind)
            a, b = int(d["earliest"]), int(d["deadline"])
            amt = int(d.get("amount") or 0)
            ring = (d.get("ring_id") or "").strip()
            if ring:
                rings_total.add(ring)
            if kind == "claim":
                total_fraud_amount += amt

            if kind == "claim":
                stream, used = claim_calls, used_claims
            elif kind == "person":
                stream, used = person_calls, used_people
            elif kind == "org":
                stream, used = org_calls, used_orgs
            else:
                stream, used = lead_calls, None

            hits = [(i, t) for i, (t, y) in enumerate(stream) if y == x and a <= t <= b]
            first = hits[0][1] if hits else None
            if hits:
                if used is not None:
                    used.add(hits[0][0])
                if ring:
                    rings_hit.add(ring)
                if kind == "claim":
                    saved_amount += amt
                    lead_times.append(b - first)
            detail.append(
                dict(
                    target=x,
                    kind=kind,
                    amount=amt,
                    ring_id=ring,
                    first=first,
                    lead_time=None if first is None else b - first,
                )
            )

        # Separate duplicate post-hit alerts from true false positives
        dup_claims = [v for i, v in enumerate(claim_calls) if i not in used_claims and v[1] in gold_claim_ids]
        fp_claims = [v for i, v in enumerate(claim_calls) if i not in used_claims and v[1] not in gold_claim_ids]
        fp_people = [v for i, v in enumerate(person_calls) if i not in used_people and v[1] not in gold_person_ids]
        fp_orgs = [v for i, v in enumerate(org_calls) if i not in used_orgs and v[1] not in gold_org_ids]

        claim_targets = [t for t in detail if t["kind"] == "claim"]
        claim_hits = sum(1 for t in claim_targets if t["first"] is not None)
        person_targets = [t for t in detail if t["kind"] == "person"]
        person_hits = sum(1 for t in person_targets if t["first"] is not None)
        org_targets = [t for t in detail if t["kind"] == "org"]
        org_hits = sum(1 for t in org_targets if t["first"] is not None)

        unique_claim_alerts = len(used_claims) + len(fp_claims)
        unique_org_alerts = len(used_orgs) + len(fp_orgs)
        unique_person_alerts = len(used_people) + len(fp_people)
        uniq_fp_org_ids = {x for _, x in fp_orgs}
        uniq_hit_org_ids = {t["target"] for t in org_targets if t["first"] is not None}
        uniq_org_total = len(uniq_hit_org_ids) + len(uniq_fp_org_ids)

        report.append(
            dict(
                case=case,
                wake_calls=len(wakes),
                claim_alerts=len(claim_calls),
                matched_claim_alerts=len(used_claims),
                duplicate_post_hit_alerts=dup_claims,
                false_positive_claims=fp_claims,
                person_alerts=len(person_calls),
                matched_person_alerts=len(used_people),
                false_positive_people=fp_people,
                org_alerts=len(org_calls),
                matched_org_alerts=len(used_orgs),
                false_positive_orgs=fp_orgs,
                unique_org_alerts=uniq_org_total,
                unique_fp_orgs=len(uniq_fp_org_ids),
                claim_recall=(claim_hits / len(claim_targets)) if claim_targets else None,
                claim_precision=(len(used_claims) / unique_claim_alerts) if unique_claim_alerts > 0 else None,
                person_recall=(person_hits / len(person_targets)) if person_targets else None,
                person_precision=(len(used_people) / unique_person_alerts) if unique_person_alerts > 0 else None,
                org_recall=(org_hits / len(org_targets)) if org_targets else None,
                org_precision=(len(used_orgs) / unique_org_alerts) if unique_org_alerts > 0 else None,
                unique_org_precision=(len(uniq_hit_org_ids) / uniq_org_total) if uniq_org_total > 0 else None,
                saved_payout_ratio=(saved_amount / total_fraud_amount) if total_fraud_amount > 0 else None,
                saved_amount=saved_amount,
                total_fraud_amount=total_fraud_amount,
                ring_recall=(len(rings_hit) / len(rings_total)) if rings_total else None,
                median_claim_lead_time=statistics.median(lead_times) if lead_times else None,
                targets=detail,
            )
        )
    return report


if __name__ == "__main__":
    p = argparse.ArgumentParser()
    p.add_argument("gold", type=Path)
    p.add_argument("--out", type=Path, default=Path("out"))
    p.add_argument("--checked", action="store_true")
    a = p.parse_args()
    print(json.dumps(grade(a.gold, a.out, "checked" if a.checked else "reference"), ensure_ascii=False, indent=2))
