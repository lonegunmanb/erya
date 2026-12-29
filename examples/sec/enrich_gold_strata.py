"""Zero-rerun gold stratification script for examples/sec.

Checks for the 'first-blowup masking effect' (where a company received a 3.01
$1 delisting notice BEFORE filing 1.03 bankruptcy or 4.02 restatement) by
re-scanning ONLY the 800 sampled CIKs per slice in cached `submissions.zip`.
Writes `cases/<slice>/sealed-gold-strata.csv` without modifying `tx_stream.csv`
by a single byte!
"""
from __future__ import annotations

import csv
import hashlib
import json
import zipfile
from pathlib import Path

from adapter_sec_edgar import (
    BLOWUP_ITEMS,
    SLICES,
    SUBMISSIONS_ZIP,
    collect_baseline_active_ciks,
    parse_filing_hours,
    parse_items_field,
)
from grade import classify_blowup_stratum
from schema import ROOT


def anon_issuer(salt: str, cik: str) -> str:
    return "n:" + hashlib.sha256(f"{salt}:issuer:{cik}".encode("utf-8")).hexdigest()[:8]


def _iter_filings(sub_zf: zipfile.ZipFile, cik: str, valid_files: set[str]):
    fname = f"CIK{cik}.json"
    if fname not in valid_files:
        return
    data = json.loads(sub_zf.read(fname).decode("utf-8", errors="replace"))
    filings = data.get("filings", {})
    blocks = []
    if "recent" in filings and isinstance(filings["recent"], dict):
        blocks.append(filings["recent"])
    for fmeta in filings.get("files", []):
        pname = fmeta.get("name", "")
        if pname and pname in valid_files:
            blocks.append(json.loads(sub_zf.read(pname).decode("utf-8", errors="replace")))
    seen_acc: set[str] = set()
    for blk in blocks:
        accs = blk.get("accessionNumber", [])
        forms = blk.get("form", [])
        fdates = blk.get("filingDate", [])
        adts = blk.get("acceptanceDateTime", [])
        items_list = blk.get("items", [])
        n_rows = min(len(accs), len(forms), len(fdates))
        for i in range(n_rows):
            acc = str(accs[i]).strip()
            if not acc or acc in seen_acc:
                continue
            seen_acc.add(acc)
            form = str(forms[i]).strip().upper()
            fdate_s = str(fdates[i]).strip()
            adt_s = str(adts[i]).strip() if i < len(adts) else ""
            raw_items = items_list[i] if i < len(items_list) else []
            yield form, fdate_s, adt_s, raw_items


def main():
    with zipfile.ZipFile(SUBMISSIONS_ZIP) as sub_zf:
        valid_files = set(sub_zf.namelist())
        for spec in SLICES:
            ciks = collect_baseline_active_ciks(spec, valid_files)
            baseline_end = spec.baseline_end_hours
            blowup_end = spec.blowup_end_hours

            out_rows = []
            masked_count = 0
            for cik in ciks:
                iss_id = anon_issuer(spec.salt, cik)
                hard_ts: int | None = None
                soft_ts: int | None = None
                any_ts: int | None = None
                seen_types: set[str] = set()

                for form, fdate_s, adt_s, raw_items in _iter_filings(sub_zf, cik, valid_files):
                    if form not in ("8-K", "8-K/A"):
                        continue
                    known_h = parse_filing_hours(spec.epoch_dt, fdate_s, adt_s)
                    if known_h is None or not (baseline_end < known_h <= blowup_end):
                        continue
                    item_set = parse_items_field(raw_items)
                    matched = [BLOWUP_ITEMS[it] for it in ("4.02", "1.03", "3.01") if it in item_set]
                    if not matched:
                        continue
                    for ev in matched:
                        seen_types.add(ev)
                        if any_ts is None or known_h < any_ts:
                            any_ts = known_h
                        if ev in ("4.02_restatement", "1.03_bankruptcy"):
                            if hard_ts is None or known_h < hard_ts:
                                hard_ts = known_h
                        elif ev == "3.01_delisting":
                            if soft_ts is None or known_h < soft_ts:
                                soft_ts = known_h

                if not seen_types:
                    continue
                if hard_ts is not None and soft_ts is not None and soft_ts < hard_ts:
                    masked_count += 1
                raw_types = "|".join(sorted(seen_types))
                stratum = classify_blowup_stratum(raw_types)
                out_rows.append(
                    dict(
                        case=spec.name,
                        entity_id=iss_id,
                        stratum=stratum,
                        hard_deadline="" if hard_ts is None else str(hard_ts),
                        soft_301_deadline="" if soft_ts is None else str(soft_ts),
                        any_deadline=str(any_ts),
                        all_types=raw_types,
                    )
                )

            out_path = ROOT / "cases" / spec.name / "sealed-gold-strata.csv"
            with open(out_path, "w", encoding="utf8", newline="") as f:
                w = csv.DictWriter(
                    f,
                    fieldnames="case entity_id stratum hard_deadline soft_301_deadline any_deadline all_types".split(),
                )
                w.writeheader()
                w.writerows(out_rows)

            n_hard = sum(1 for r in out_rows if r["stratum"] in ("hard_402", "hard_103", "hard_both"))
            n_402 = sum(1 for r in out_rows if r["stratum"] in ("hard_402", "hard_both"))
            n_103 = sum(1 for r in out_rows if r["stratum"] in ("hard_103", "hard_both"))
            n_301 = sum(1 for r in out_rows if r["stratum"] == "delisting_301_only")
            print(
                f"{spec.name:20s}: total={len(out_rows):3d} | hard_402_103={n_hard:2d} (4.02={n_402}, 1.03={n_103}) "
                f"| 3.01_only={n_301:3d} | unmasked_301_before_hard={masked_count}"
            )


if __name__ == "__main__":
    main()
