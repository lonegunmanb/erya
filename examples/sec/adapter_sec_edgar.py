#!/usr/bin/env python3
"""SEC EDGAR Bulk Data Adapter for `examples/sec/cases/`.

Builds three real, zero-survivorship-bias, strictly anonymized SEC EDGAR
temporal graph benchmarks directly from cached SEC bulk archives:
  1. sec-2023h2-dev      (Baseline 2023-04-01..2023-09-30, Eval 2023-10-01..2024-03-31, Blowup ..2024-09-27)
  2. sec-2024h2-holdout  (Baseline 2024-01-01..2024-06-30, Eval 2024-07-01..2025-03-31, Blowup ..2025-09-27)
  3. sec-2025h2-holdout  (Baseline 2025-01-01..2025-06-30, Eval 2025-07-01..2026-03-31, Blowup ..2026-09-27)

IRON LAWS ENFORCED:
  - `known` is ALWAYS the public SEC filing timestamp (`FILING_DATE` / `filingDate` / `acceptanceDateTime`).
    NEVER `TRANS_DATE`, `reportDate`, or XBRL `end`.
  - Any 8-K / 8-K/A containing item 4.02, 1.03, or 3.01 is 100% PHYSICALLY STRIPPED
    from `tx_stream.csv` across BOTH baseline and eval, and used ONLY for `sealed-gold.csv`.
  - Sale size quantiles (Q90, Q98) are computed STRICTLY from baseline (`known < baseline_end`)
    non-10b5-1 open-market sales (`TRANS_CODE == 'S'`).
  - All entity IDs are anonymized `n:<8hex>` via per-slice salted SHA-256. Zero names/tickers/CIKs.
"""

from __future__ import annotations

import csv
import datetime as dt
import hashlib
import io
import json
import math
import os
import re
import shutil
import sys
import zipfile
from collections import Counter, defaultdict
from dataclasses import dataclass
from pathlib import Path

ROOT = Path(__file__).resolve().parent
CONTRACT_SRC = ROOT / "contract.csv"
CACHE_DIR = Path(os.environ.get("ERYA_SEC_CACHE_DIR", str(ROOT / ".cache" / "sec-edgar-data")))
SUBMISSIONS_ZIP = CACHE_DIR / "submissions.zip"

BLOWUP_ITEMS = {
    "4.02": "4.02_restatement",
    "1.03": "1.03_bankruptcy",
    "3.01": "3.01_delisting",
}
PRECURSOR_8K_ITEMS = {
    "4.01": "Item_4_01",
    "5.02": "Item_5_02",
    "2.04": "Item_2_04",
    "1.02": "Item_1_02",
    "8.01": "Item_8_01",
}
CORP_FORM_STATES = {
    "NT 10-K": "NT_10K",
    "NT 10-K/A": "NT_10K",
    "NT 10-Q": "NT_10Q",
    "NT 10-Q/A": "NT_10Q",
    "10-K/A": "Form_10KA",
    "10-Q/A": "Form_10QA",
}
BLOCKHOLDER_FORMS = {
    "SC 13D": "SC_13D",
    "SC 13D/A": "SC_13D_A",
    "SCHEDULE 13D": "SC_13D",
    "SCHEDULE 13D/A": "SC_13D_A",
    "SC 13G": "SC_13G",
    "SC 13G/A": "SC_13G",
    "SCHEDULE 13G": "SC_13G",
    "SCHEDULE 13G/A": "SC_13G",
}

MONTH_MAP = {
    "JAN": 1, "FEB": 2, "MAR": 3, "APR": 4, "MAY": 5, "JUN": 6,
    "JUL": 7, "AUG": 8, "SEP": 9, "OCT": 10, "NOV": 11, "DEC": 12,
}

NAME_STRIP_RE = re.compile(
    r"\b(INC|INCORPORATED|CORP|CORPORATION|CO|COMPANY|LTD|LIMITED|PLC|LLC|LP|HOLDINGS|HOLDING|GROUP|THE|NEW|DE|DELAWARE)\b"
)
NON_ALNUM_RE = re.compile(r"[^A-Z0-9]+")


@dataclass(frozen=True)
class SliceSpec:
    name: str
    salt: str
    epoch_date: dt.date
    baseline_end_date: dt.date
    eval_end_date: dt.date
    blowup_horizon_days: int
    sample_size: int
    baseline_f345_zips: tuple[str, ...]
    all_f345_zips: tuple[str, ...]
    f13_zips: tuple[str, ...]
    description: str

    @property
    def epoch_dt(self) -> dt.datetime:
        return dt.datetime(self.epoch_date.year, self.epoch_date.month, self.epoch_date.day, tzinfo=dt.timezone.utc)

    @property
    def baseline_end_hours(self) -> int:
        # Exclusive end of baseline_end_date (i.e. +1 day at 00:00Z)
        d = self.baseline_end_date + dt.timedelta(days=1)
        return (d - self.epoch_date).days * 24

    @property
    def eval_end_hours(self) -> int:
        d = self.eval_end_date + dt.timedelta(days=1)
        return (d - self.epoch_date).days * 24

    @property
    def blowup_end_hours(self) -> int:
        return self.eval_end_hours + self.blowup_horizon_days * 24


SLICES: list[SliceSpec] = [
    SliceSpec(
        name="sec-2023h2-dev",
        salt="erya-sec-2023h2-dev-v1",
        epoch_date=dt.date(2023, 4, 1),
        baseline_end_date=dt.date(2023, 9, 30),
        eval_end_date=dt.date(2024, 3, 31),
        blowup_horizon_days=180,
        sample_size=800,
        baseline_f345_zips=("2023q2_form345.zip", "2023q3_form345.zip"),
        all_f345_zips=("2023q2_form345.zip", "2023q3_form345.zip", "2023q4_form345.zip", "2024q1_form345.zip"),
        f13_zips=("2023q2_form13f.zip", "2023q4_form13f.zip"),
        description="SEC EDGAR 2023H2 dev slice: Baseline 2023-04-01..2023-09-30, Eval 2023-10-01..2024-03-31, 180d blowup horizon",
    ),
    SliceSpec(
        name="sec-2024h2-holdout",
        salt="erya-sec-2024h2-holdout-v1",
        epoch_date=dt.date(2024, 1, 1),
        baseline_end_date=dt.date(2024, 6, 30),
        eval_end_date=dt.date(2025, 3, 31),
        blowup_horizon_days=180,
        sample_size=800,
        baseline_f345_zips=("2024q1_form345.zip", "2024q2_form345.zip"),
        all_f345_zips=(
            "2024q1_form345.zip",
            "2024q2_form345.zip",
            "2024q3_form345.zip",
            "2024q4_form345.zip",
            "2025q1_form345.zip",
        ),
        f13_zips=("01mar2024-31may2024_form13f.zip", "01sep2024-30nov2024_form13f.zip"),
        description="SEC EDGAR 2024H2 holdout slice: Baseline 2024-01-01..2024-06-30, Eval 2024-07-01..2025-03-31, 180d blowup horizon",
    ),
    SliceSpec(
        name="sec-2025h2-holdout",
        salt="erya-sec-2025h2-holdout-v1",
        epoch_date=dt.date(2025, 1, 1),
        baseline_end_date=dt.date(2025, 6, 30),
        eval_end_date=dt.date(2026, 3, 31),
        blowup_horizon_days=180,
        sample_size=800,
        baseline_f345_zips=("2025q1_form345.zip", "2025q2_form345.zip"),
        all_f345_zips=(
            "2025q1_form345.zip",
            "2025q2_form345.zip",
            "2025q3_form345.zip",
            "2025q4_form345.zip",
            "2026q1_form345.zip",
        ),
        f13_zips=(
            "01mar2025-31may2025_form13f.zip",
            "01sep2025-30nov2025_form13f.zip",
            "01dec2025-28feb2026_form13f.zip",
        ),
        description="SEC EDGAR 2025H2 holdout slice: Baseline 2025-01-01..2025-06-30, Eval 2025-07-01..2026-03-31, 180d blowup horizon",
    ),
]


def norm_cik(raw: str) -> str:
    s = raw.strip()
    if not s or not s.isdigit():
        return ""
    return s.zfill(10)


def parse_dd_mon_yyyy(s: str) -> dt.date | None:
    s = s.strip().upper()
    if not s:
        return None
    parts = s.split("-")
    if len(parts) != 3:
        return None
    try:
        day = int(parts[0])
        mon = MONTH_MAP.get(parts[1])
        year = int(parts[2])
        if mon is None:
            return None
        return dt.date(year, mon, day)
    except ValueError:
        return None


def parse_iso_date(s: str) -> dt.date | None:
    s = s.strip()
    if len(s) < 10:
        return None
    try:
        return dt.date(int(s[0:4]), int(s[5:7]), int(s[8:10]))
    except ValueError:
        return None


def parse_filing_hours(epoch_dt: dt.datetime, filing_date: str, acceptance_dt: str = "") -> int | None:
    if acceptance_dt and len(acceptance_dt) >= 19:
        try:
            clean = acceptance_dt.replace("Z", "+00:00")
            parsed = dt.datetime.fromisoformat(clean)
            if parsed.tzinfo is None:
                parsed = parsed.replace(tzinfo=dt.timezone.utc)
            delta_h = int((parsed - epoch_dt).total_seconds() // 3600)
            return delta_h
        except ValueError:
            pass
    d = parse_iso_date(filing_date)
    if d is None:
        return None
    # Use 16:00Z for date-only filings
    parsed = dt.datetime(d.year, d.month, d.day, 16, 0, tzinfo=dt.timezone.utc)
    return int((parsed - epoch_dt).total_seconds() // 3600)


def date_to_hours(epoch_date: dt.date, d: dt.date) -> int:
    return (d - epoch_date).days * 24 + 16


def norm_issuer_name(name: str) -> str:
    s = NON_ALNUM_RE.sub(" ", name.upper()).strip()
    s = NAME_STRIP_RE.sub(" ", s)
    return " ".join(s.split())


def parse_items_field(raw_items) -> set[str]:
    if not raw_items:
        return set()
    if isinstance(raw_items, list):
        return {str(x).strip() for x in raw_items if str(x).strip()}
    if isinstance(raw_items, str):
        return {x.strip() for x in raw_items.split(",") if x.strip()}
    return set()


def quantile(vals: list[float], q: float) -> float:
    if not vals:
        return 0.0
    s = sorted(vals)
    idx = min(len(s) - 1, max(0, int(math.floor(q * (len(s) - 1)))))
    return s[idx]


class IdPool:
    def __init__(self, salt: str) -> None:
        self._salt = salt
        self._key_to_id: dict[str, str] = {}
        self._id_to_meta: dict[str, tuple[str, int, str]] = {}

    def get(self, key: str, kind: str, first_seen: int, note: str) -> str:
        if key not in self._key_to_id:
            digest = hashlib.sha256(f"{self._salt}:{key}".encode("utf-8")).hexdigest()[:8]
            nid = f"n:{digest}"
            salt_i = 0
            while nid in self._id_to_meta:
                salt_i += 1
                digest = hashlib.sha256(f"{self._salt}:{key}:{salt_i}".encode("utf-8")).hexdigest()[:8]
                nid = f"n:{digest}"
            self._key_to_id[key] = nid
            self._id_to_meta[nid] = (kind, max(0, first_seen), note)
        else:
            nid = self._key_to_id[key]
            old_kind, old_seen, old_note = self._id_to_meta[nid]
            if first_seen < old_seen:
                self._id_to_meta[nid] = (old_kind, max(0, first_seen), old_note)
        return self._key_to_id[key]

    def all_entities(self) -> list[tuple[str, str, int, str]]:
        return sorted(
            [(eid, kind, fs, note) for eid, (kind, fs, note) in self._id_to_meta.items()],
            key=lambda row: (row[2], row[0]),
        )


def read_tsv_from_zip(zf: zipfile.ZipFile, member: str):
    with zf.open(member) as raw:
        wrapper = io.TextIOWrapper(raw, encoding="utf-8", errors="replace", newline="")
        reader = csv.DictReader(wrapper, delimiter="\t")
        for row in reader:
            yield row


def collect_baseline_active_ciks(spec: SliceSpec, valid_sub_files: set[str]) -> list[str]:
    """Collect ALL issuers with >=1 Form 3/4/5 filing in [epoch, baseline_end] and present in submissions.zip."""
    active: set[str] = set()
    for zname in spec.baseline_f345_zips:
        zpath = CACHE_DIR / zname
        with zipfile.ZipFile(zpath) as zf:
            for row in read_tsv_from_zip(zf, "SUBMISSION.tsv"):
                fdate = parse_dd_mon_yyyy(row.get("FILING_DATE", ""))
                if fdate is None:
                    continue
                if not (spec.epoch_date <= fdate <= spec.baseline_end_date):
                    continue
                cik = norm_cik(row.get("ISSUERCIK", ""))
                if not cik:
                    continue
                if f"CIK{cik}.json" in valid_sub_files:
                    active.add(cik)
    ordered = sorted(
        active,
        key=lambda c: hashlib.sha256(f"{spec.salt}:sample:{c}".encode("utf-8")).hexdigest(),
    )
    return ordered[: spec.sample_size]


def build_slice(spec: SliceSpec, sub_zf: zipfile.ZipFile, valid_sub_files: set[str]) -> dict[str, object]:
    case_dir = ROOT / "cases" / spec.name
    case_dir.mkdir(parents=True, exist_ok=True)
    if CONTRACT_SRC.exists():
        shutil.copy2(CONTRACT_SRC, case_dir / "contract.csv")

    baseline_end = spec.baseline_end_hours
    eval_end = spec.eval_end_hours
    blowup_end = spec.blowup_end_hours

    sampled_ciks = collect_baseline_active_ciks(spec, valid_sub_files)
    sampled_set = set(sampled_ciks)

    pool = IdPool(spec.salt)
    rows: list[tuple[int, int, int, str, str, str, str, str, str]] = []
    emitted_kinds: set[str] = set()

    def ensure_kind(eid: str, kind: str, t: int, source: str) -> None:
        if eid not in emitted_kinds:
            emitted_kinds.add(eid)
            t_clamped = max(0, t)
            rows.append((t_clamped, t_clamped, t_clamped, source, "kind", eid, "", kind, ""))

    def emit(known: int, at: int, end: int, source: str, op: str, x: str, r: str, y: str, ref: str = "") -> None:
        if known < 0 or at < 0 or end < at or known < at:
            return
        rows.append((known, at, end, source, op, x, r, y, ref))

    def get_val(tag: str, source: str = "src_corporate_8k_nt") -> str:
        vid = pool.get(f"val:{tag}", "value", 0, f"state_{tag.lower()}")
        ensure_kind(vid, "value", 0, source)
        return vid

    # Register all sampled issuers at t=0 + extract metadata, 8-K/NT, SC 13D/13G, and sealed-gold blowups
    issuer_name_to_cik: dict[str, str] = {}
    gold_blowups: dict[str, tuple[int, str]] = {}  # cik -> (earliest_blowup_h, event_type)
    stripped_8k_count = 0

    for cik in sampled_ciks:
        iss_id = pool.get(f"issuer:{cik}", "issuer", 0, "sec_issuer")
        ensure_kind(iss_id, "issuer", 0, "src_filer_audit_xbrl")

        raw_json = json.loads(sub_zf.read(f"CIK{cik}.json"))
        cname = str(raw_json.get("name", "")).strip()
        if cname:
            nk = norm_issuer_name(cname)
            if len(nk) >= 4 and nk not in issuer_name_to_cik:
                issuer_name_to_cik[nk] = cik

        # src_filer_audit_xbrl hubs (SIC, state of incorporation, filer category)
        sic = str(raw_json.get("sic", "")).strip()
        if sic:
            hub_sic = pool.get(f"hub:sic:{sic}", "hub", 0, "sic_hub")
            ensure_kind(hub_sic, "hub", 0, "src_filer_audit_xbrl")
            emit(0, 0, 0, "src_filer_audit_xbrl", "edge", iss_id, "uses", hub_sic)
        state_inc = str(raw_json.get("stateOfIncorporation", "")).strip().upper()
        if state_inc:
            hub_st = pool.get(f"hub:state:{state_inc}", "hub", 0, "state_inc_hub")
            ensure_kind(hub_st, "hub", 0, "src_filer_audit_xbrl")
            emit(0, 0, 0, "src_filer_audit_xbrl", "edge", iss_id, "at", hub_st)

        # Collect recent + paginated filing blocks
        filing_blocks = [raw_json.get("filings", {}).get("recent", {})]
        for fmeta in raw_json.get("filings", {}).get("files", []):
            fname = fmeta.get("name", "")
            f_from = parse_iso_date(str(fmeta.get("filingFrom", "")))
            f_to = parse_iso_date(str(fmeta.get("filingTo", "")))
            if f_to and f_to < spec.epoch_date:
                continue
            if f_from and f_from > (spec.eval_end_date + dt.timedelta(days=spec.blowup_horizon_days + 5)):
                continue
            if fname in valid_sub_files:
                try:
                    filing_blocks.append(json.loads(sub_zf.read(fname)))
                except Exception:
                    pass

        seen_acc: set[str] = set()
        for blk in filing_blocks:
            accs = blk.get("accessionNumber", [])
            forms = blk.get("form", [])
            fdates = blk.get("filingDate", [])
            adts = blk.get("acceptanceDateTime", [])
            items_arr = blk.get("items", [])
            n_rows = min(len(accs), len(forms), len(fdates))
            for i in range(n_rows):
                acc = str(accs[i]).strip()
                if not acc or acc in seen_acc:
                    continue
                seen_acc.add(acc)
                form = str(forms[i]).strip().upper()
                fdate_s = str(fdates[i]).strip()
                adt_s = str(adts[i]).strip() if i < len(adts) else ""
                known_h = parse_filing_hours(spec.epoch_dt, fdate_s, adt_s)
                if known_h is None or known_h < 0 or known_h > blowup_end:
                    continue

                # 8-K / 8-K/A handling
                if form in ("8-K", "8-K/A"):
                    item_set = parse_items_field(items_arr[i] if i < len(items_arr) else [])
                    matched_blowups = [it for it in ("4.02", "1.03", "3.01") if it in item_set]
                    if matched_blowups:
                        # IRON LAW 4: 100% physically strip from tx_stream.csv across BOTH baseline and eval!
                        stripped_8k_count += 1
                        if baseline_end < known_h <= blowup_end:
                            ev = BLOWUP_ITEMS[matched_blowups[0]]
                            prev = gold_blowups.get(cik)
                            if prev is None or known_h < prev[0]:
                                gold_blowups[cik] = (known_h, ev)
                        continue

                    if known_h > eval_end:
                        continue

                    matched_pre = [PRECURSOR_8K_ITEMS[it] for it in item_set if it in PRECURSOR_8K_ITEMS]
                    if matched_pre:
                        doc_id = pool.get(f"filing:8k:{acc}", "filing", known_h, "corp_8k_filing")
                        ensure_kind(doc_id, "filing", known_h, "src_corporate_8k_nt")
                        emit(known_h, known_h, known_h, "src_corporate_8k_nt", "edge", iss_id, "sends", doc_id)
                        emit(known_h, known_h, known_h, "src_corporate_8k_nt", "edge", doc_id, "at", iss_id)
                        for st_name in sorted(set(matched_pre)):
                            vid = get_val(st_name, "src_corporate_8k_nt")
                            emit(known_h, known_h, known_h, "src_corporate_8k_nt", "edge", doc_id, "state", vid)
                    continue

                if known_h > eval_end:
                    continue

                # NT 10-K / NT 10-Q / 10-K/A / 10-Q/A
                if form in CORP_FORM_STATES:
                    st_name = CORP_FORM_STATES[form]
                    doc_id = pool.get(f"filing:corp:{acc}", "filing", known_h, "corp_nt_amend_filing")
                    ensure_kind(doc_id, "filing", known_h, "src_corporate_8k_nt")
                    emit(known_h, known_h, known_h, "src_corporate_8k_nt", "edge", iss_id, "sends", doc_id)
                    emit(known_h, known_h, known_h, "src_corporate_8k_nt", "edge", doc_id, "at", iss_id)
                    vid = get_val(st_name, "src_corporate_8k_nt")
                    emit(known_h, known_h, known_h, "src_corporate_8k_nt", "edge", doc_id, "state", vid)
                    continue

                # SC 13D / SC 13D/A / SC 13G
                if form in BLOCKHOLDER_FORMS:
                    st_name = BLOCKHOLDER_FORMS[form]
                    sub_prefix = acc.split("-")[0]
                    fund_id = pool.get(f"inst:sc13:{sub_prefix}", "institution", known_h, "blockholder_filer")
                    ensure_kind(fund_id, "institution", known_h, "src_blockholder_13d_13f")
                    doc_id = pool.get(f"filing:sc13:{acc}", "filing", known_h, "blockholder_13dg_filing")
                    ensure_kind(doc_id, "filing", known_h, "src_blockholder_13d_13f")
                    emit(known_h, known_h, known_h, "src_blockholder_13d_13f", "edge", fund_id, "sends", doc_id)
                    emit(known_h, known_h, known_h, "src_blockholder_13d_13f", "edge", doc_id, "at", iss_id)
                    vid = get_val(st_name, "src_blockholder_13d_13f")
                    emit(known_h, known_h, known_h, "src_blockholder_13d_13f", "edge", doc_id, "state", vid)

    # -------------------------------------------------------------------------
    # Section 16 Insider Transactions (Form 3/4/5)
    # Pass 1: Read relevant accessions, owners, and nonderiv transactions
    # -------------------------------------------------------------------------
    f4_subs: dict[str, tuple[int, dt.date, str, bool]] = {}  # acc -> (known_h, fdate, issuer_cik, aff10b5)
    f4_owners: dict[str, set[str]] = defaultdict(set)
    f4_trans: dict[str, list[tuple[str, float, dt.date | None]]] = defaultdict(list)

    for zname in spec.all_f345_zips:
        zpath = CACHE_DIR / zname
        with zipfile.ZipFile(zpath) as zf:
            local_accs: set[str] = set()
            for row in read_tsv_from_zip(zf, "SUBMISSION.tsv"):
                cik = norm_cik(row.get("ISSUERCIK", ""))
                if cik not in sampled_set:
                    continue
                fdate = parse_dd_mon_yyyy(row.get("FILING_DATE", ""))
                if fdate is None:
                    continue
                if not (spec.epoch_date <= fdate <= spec.eval_end_date):
                    continue
                acc = row.get("ACCESSION_NUMBER", "").strip()
                if not acc:
                    continue
                known_h = date_to_hours(spec.epoch_date, fdate)
                if known_h < 0 or known_h > eval_end:
                    continue
                aff10b5 = row.get("AFF10B5ONE", "").strip() == "1"
                f4_subs[acc] = (known_h, fdate, cik, aff10b5)
                local_accs.add(acc)

            if not local_accs:
                continue

            for row in read_tsv_from_zip(zf, "REPORTINGOWNER.tsv"):
                acc = row.get("ACCESSION_NUMBER", "").strip()
                if acc not in local_accs:
                    continue
                ocik = norm_cik(row.get("RPTOWNERCIK", ""))
                if ocik:
                    f4_owners[acc].add(ocik)

            for row in read_tsv_from_zip(zf, "NONDERIV_TRANS.tsv"):
                acc = row.get("ACCESSION_NUMBER", "").strip()
                if acc not in local_accs:
                    continue
                tcode = row.get("TRANS_CODE", "").strip().upper()
                tdate = parse_dd_mon_yyyy(row.get("TRANS_DATE", ""))
                val = 0.0
                try:
                    sh = float(row.get("TRANS_SHARES", "") or 0.0)
                    px = float(row.get("TRANS_PRICEPERSHARE", "") or 0.0)
                    if sh > 0 and px > 0:
                        val = sh * px
                except ValueError:
                    val = 0.0
                f4_trans[acc].append((tcode, val, tdate))

    # Compute Q90 and Q98 strictly on BASELINE (known < baseline_end) non-10b5-1 'S' sales!
    baseline_s_values: list[float] = []
    for acc, (known_h, _fdate, _cik, aff10b5) in f4_subs.items():
        if known_h >= baseline_end or aff10b5:
            continue
        for tcode, val, _tdate in f4_trans.get(acc, []):
            if tcode == "S" and val > 0:
                baseline_s_values.append(val)

    q90 = quantile(baseline_s_values, 0.90) if baseline_s_values else 500_000.0
    q98 = quantile(baseline_s_values, 0.98) if baseline_s_values else 5_000_000.0

    seen_part_of: set[tuple[str, str]] = set()
    seen_10b5_expected: set[tuple[str, str]] = set()

    for acc, (known_h, fdate, cik, aff10b5) in sorted(f4_subs.items(), key=lambda kv: (kv[1][0], kv[0])):
        owners = sorted(f4_owners.get(acc, set()))
        if not owners:
            continue
        iss_id = pool.get(f"issuer:{cik}", "issuer", 0, "sec_issuer")
        doc_id = pool.get(f"filing:f4:{acc}", "filing", known_h, "section16_filing")
        ensure_kind(doc_id, "filing", known_h, "src_section16_insider")
        emit(known_h, known_h, known_h, "src_section16_insider", "edge", doc_id, "at", iss_id)

        for ocik in owners:
            ins_id = pool.get(f"insider:{ocik}", "insider", known_h, "section16_insider")
            ensure_kind(ins_id, "insider", known_h, "src_section16_insider")
            if (ocik, cik) not in seen_part_of:
                seen_part_of.add((ocik, cik))
                emit(known_h, known_h, known_h, "src_section16_insider", "edge", ins_id, "part_of", iss_id)
            emit(known_h, known_h, known_h, "src_section16_insider", "edge", ins_id, "sends", doc_id)

        txs = f4_trans.get(acc, [])
        is_late = any(tdate is not None and (fdate - tdate).days > 4 for _tc, _v, tdate in txs)

        if aff10b5:
            vid = get_val("Routine_10b5_1", "src_section16_insider")
            emit(known_h, known_h, known_h, "src_section16_insider", "edge", doc_id, "state", vid)
            plan_hub = pool.get(f"hub:plan10b5:{cik}", "hub", known_h, "plan_10b5_1_hub")
            ensure_kind(plan_hub, "hub", known_h, "src_section16_insider")
            for ocik in owners:
                ins_id = pool.get(f"insider:{ocik}", "insider", known_h, "section16_insider")
                emit(known_h, known_h, known_h, "src_section16_insider", "edge", ins_id, "uses", plan_hub)
                if (ocik, cik) not in seen_10b5_expected:
                    seen_10b5_expected.add((ocik, cik))
                    emit(known_h, known_h, eval_end, "src_section16_insider", "expected", ins_id, "uses", plan_hub)
        else:
            s_vals = [val for tc, val, _td in txs if tc == "S" and val > 0]
            codes = {tc for tc, _v, _td in txs}
            if s_vals:
                max_s = max(s_vals)
                if max_s >= q98:
                    tier = "S_Extreme"
                elif max_s >= q90:
                    tier = "S_Large"
                else:
                    tier = "S_Routine"
            elif "F" in codes:
                tier = "Routine_Tax_F"
            elif "A" in codes or "M" in codes:
                tier = "Routine_Grant_Award"
            elif "G" in codes or "J" in codes:
                tier = "Routine_Gift_Transfer"
            elif "P" in codes:
                tier = "Open_Market_Buy"
            else:
                tier = "Section16_Other"
            vid = get_val(tier, "src_section16_insider")
            emit(known_h, known_h, known_h, "src_section16_insider", "edge", doc_id, "state", vid)

        if is_late:
            vid_late = get_val("Late_Form4", "src_section16_insider")
            emit(known_h, known_h, known_h, "src_section16_insider", "edge", doc_id, "state", vid_late)

    # -------------------------------------------------------------------------
    # Form 13F Institutional Supernodes (src_blockholder_13d_13f)
    # Include top 40 institutional managers holding our sampled issuers
    # -------------------------------------------------------------------------
    mgr_hits: dict[str, set[str]] = defaultdict(set)  # mgr_cik -> set(issuer_cik)
    f13_events: list[tuple[int, str, str, str]] = []  # (known_h, acc, mgr_cik, issuer_cik)
    f13_mgr_groups: dict[str, set[str]] = defaultdict(set)  # mgr_cik -> set(other_mgr_cik)

    for zname in spec.f13_zips:
        zpath = CACHE_DIR / zname
        if not zpath.exists():
            continue
        with zipfile.ZipFile(zpath) as zf:
            acc_meta: dict[str, tuple[int, str]] = {}
            for row in read_tsv_from_zip(zf, "SUBMISSION.tsv"):
                fdate = parse_dd_mon_yyyy(row.get("FILING_DATE", ""))
                if fdate is None:
                    continue
                if not (spec.epoch_date <= fdate <= spec.eval_end_date):
                    continue
                acc = row.get("ACCESSION_NUMBER", "").strip()
                mcik = norm_cik(row.get("CIK", ""))
                if acc and mcik:
                    kh = date_to_hours(spec.epoch_date, fdate)
                    if 0 <= kh <= eval_end:
                        acc_meta[acc] = (kh, mcik)

            seen_pair: set[tuple[str, str]] = set()
            for row in read_tsv_from_zip(zf, "INFOTABLE.tsv"):
                acc = row.get("ACCESSION_NUMBER", "").strip()
                meta = acc_meta.get(acc)
                if meta is None:
                    continue
                nk = norm_issuer_name(row.get("NAMEOFISSUER", ""))
                icik = issuer_name_to_cik.get(nk)
                if icik is None:
                    continue
                kh, mcik = meta
                if (acc, icik) in seen_pair:
                    continue
                seen_pair.add((acc, icik))
                mgr_hits[mcik].add(icik)
                f13_events.append((kh, acc, mcik, icik))

            if "OTHERMANAGER.tsv" in zf.namelist():
                for row in read_tsv_from_zip(zf, "OTHERMANAGER.tsv"):
                    acc = row.get("ACCESSION_NUMBER", "").strip()
                    meta = acc_meta.get(acc)
                    if meta is None:
                        continue
                    om_cik = norm_cik(row.get("CIK", ""))
                    if om_cik:
                        f13_mgr_groups[meta[1]].add(om_cik)

    # Select top 40 institutional managers by breadth across our sampled issuers
    top_mgrs = {
        mcik
        for mcik, iset in sorted(mgr_hits.items(), key=lambda kv: (-len(kv[1]), kv[0]))[:40]
        if len(iset) >= 5
    }
    emitted_mgr_group: set[tuple[str, str]] = set()
    vid_13f = get_val("Passive_13F", "src_blockholder_13d_13f")
    for kh, acc, mcik, icik in sorted(f13_events, key=lambda x: (x[0], x[1], x[3])):
        if mcik not in top_mgrs:
            continue
        fund_id = pool.get(f"inst:13f:{mcik}", "institution", kh, "institution_13f")
        ensure_kind(fund_id, "institution", kh, "src_blockholder_13d_13f")
        iss_id = pool.get(f"issuer:{icik}", "issuer", 0, "sec_issuer")
        doc_id = pool.get(f"filing:13f:{acc}:{icik}", "filing", kh, "filing_13f")
        ensure_kind(doc_id, "filing", kh, "src_blockholder_13d_13f")
        emit(kh, kh, kh, "src_blockholder_13d_13f", "edge", fund_id, "sends", doc_id)
        emit(kh, kh, kh, "src_blockholder_13d_13f", "edge", doc_id, "at", iss_id)
        emit(kh, kh, kh, "src_blockholder_13d_13f", "edge", doc_id, "state", vid_13f)
        for om_cik in sorted(f13_mgr_groups.get(mcik, set()))[:3]:
            if (mcik, om_cik) not in emitted_mgr_group:
                emitted_mgr_group.add((mcik, om_cik))
                grp_hub = pool.get(f"hub:adv:{om_cik}", "hub", kh, "advisor_group_hub")
                ensure_kind(grp_hub, "hub", kh, "src_blockholder_13d_13f")
                emit(kh, kh, kh, "src_blockholder_13d_13f", "edge", fund_id, "uses", grp_hub)

    # -------------------------------------------------------------------------
    # Ticks: 4 baseline ticks + weekly (168h) eval ticks
    # -------------------------------------------------------------------------
    baseline_ticks = [
        baseline_end // 4,
        baseline_end // 2,
        (3 * baseline_end) // 4,
        baseline_end,
    ]
    eval_ticks = list(range(baseline_end + 168, eval_end + 1, 168))
    if not eval_ticks or eval_ticks[-1] != eval_end:
        eval_ticks.append(eval_end)
    for tk in baseline_ticks + eval_ticks:
        emit(tk, tk, tk, "src_corporate_8k_nt", "tick", "", "", "")

    # Sort deterministically
    op_order = {"kind": 0, "expected": 1, "edge": 2, "tick": 9}
    rows.sort(key=lambda row: (row[0], op_order.get(row[4], 5), row[1], row[2], row[3], row[5], row[6], row[7]))

    # Write tx_stream.csv
    with (case_dir / "tx_stream.csv").open("w", newline="", encoding="utf-8") as f:
        w = csv.writer(f)
        w.writerow(["id", "known", "at", "end", "source", "op", "x", "r", "y", "ref"])
        for idx, (known, at, end, source, op, x, r, y, ref) in enumerate(rows, start=1):
            w.writerow([f"s{idx:06d}", known, at, end, source, op, x, r, y, ref])

    # Write entities.csv
    all_ents = pool.all_entities()
    with (case_dir / "entities.csv").open("w", newline="", encoding="utf-8") as f:
        w = csv.writer(f)
        w.writerow(["entity_id", "kind", "first_seen", "note"])
        for eid, kind, fs, note in all_ents:
            w.writerow([eid, kind, fs, note])

    # Write sealed-gold.csv
    gold_rows: list[list[object]] = []
    ev_counts: Counter[str] = Counter()
    for cik, (bt, ev) in sorted(gold_blowups.items(), key=lambda kv: (kv[1][0], kv[0])):
        iss_id = pool.get(f"issuer:{cik}", "issuer", 0, "sec_issuer")
        ep = max(baseline_end, bt - 180 * 24)
        gold_rows.append([spec.name, iss_id, bt, ep, ev, "issuer"])
        ev_counts[ev] += 1

    with (case_dir / "sealed-gold.csv").open("w", newline="", encoding="utf-8") as f:
        w = csv.writer(f)
        w.writerow(["case", "entity_id", "blowup_time", "earliest_precursor", "event_type", "kind"])
        w.writerows(gold_rows)

    # Write case_meta.json
    meta = {
        "case": spec.name,
        "domain": "sec_edgar",
        "time_unit": "hours",
        "baseline_end": baseline_end,
        "eval_end": eval_end,
        "window_hours": 2160,
        "description": spec.description,
    }
    with (case_dir / "case_meta.json").open("w", encoding="utf-8") as f:
        json.dump(meta, f, indent=2)
        f.write("\n")

    return {
        "case": spec.name,
        "baseline_dates": f"{spec.epoch_date}..{spec.baseline_end_date}",
        "eval_dates": f"{spec.baseline_end_date + dt.timedelta(days=1)}..{spec.eval_end_date}",
        "blowup_horizon_end": str(spec.eval_end_date + dt.timedelta(days=spec.blowup_horizon_days)),
        "issuers": len(sampled_ciks),
        "rows": len(rows),
        "entities": len(all_ents),
        "blowups": len(gold_rows),
        "blowup_breakdown": dict(ev_counts),
        "stripped_8k_blowup_filings": stripped_8k_count,
        "baseline_q90_usd": round(q90, 2),
        "baseline_q98_usd": round(q98, 2),
        "top_13f_managers": len(top_mgrs),
    }


def main() -> int:
    if not SUBMISSIONS_ZIP.exists():
        print(f"ERROR: missing {SUBMISSIONS_ZIP}", file=sys.stderr)
        return 1
    with zipfile.ZipFile(SUBMISSIONS_ZIP) as sub_zf:
        valid_sub_files = set(sub_zf.namelist())
        for spec in SLICES:
            summary = build_slice(spec, sub_zf, valid_sub_files)
            print(json.dumps(summary, sort_keys=True), flush=True)
    return 0


if __name__ == "__main__":
    sys.exit(main())
