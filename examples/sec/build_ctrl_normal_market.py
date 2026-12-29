#!/usr/bin/env python3
"""Build the benign capital-market control case `cases/ctrl-normal-market`.

Constructs a synthetic SEC EDGAR-schema control stream containing all 7
benign capital-market false-positive traps and ZERO blowup labels
(`sealed-gold.csv` is header-only).
"""

from __future__ import annotations

import csv
import hashlib
import json
import shutil
from pathlib import Path

ROOT = Path(__file__).resolve().parent
CASE_NAME = "ctrl-normal-market"
CASE_DIR = ROOT / "cases" / CASE_NAME
CONTRACT_SRC = ROOT / "contract.csv"

BASELINE_END = 2160   # 90 days in hours
EVAL_END = 4320       # 180 days in hours
WINDOW_HOURS = 2160

SALT = "erya-sec-ctrl-v1"


class IdPool:
    def __init__(self) -> None:
        self._key_to_id: dict[str, str] = {}
        self._id_to_meta: dict[str, tuple[str, int, str]] = {}

    def get(self, key: str, kind: str, first_seen: int, note: str) -> str:
        if key not in self._key_to_id:
            digest = hashlib.sha256(f"{SALT}:{key}".encode("utf-8")).hexdigest()[:8]
            nid = f"n:{digest}"
            # Avoid accidental collision
            salt_i = 0
            while nid in self._id_to_meta:
                salt_i += 1
                digest = hashlib.sha256(f"{SALT}:{key}:{salt_i}".encode("utf-8")).hexdigest()[:8]
                nid = f"n:{digest}"
            self._key_to_id[key] = nid
            self._id_to_meta[nid] = (kind, first_seen, note)
        else:
            nid = self._key_to_id[key]
            old_kind, old_seen, old_note = self._id_to_meta[nid]
            if first_seen < old_seen:
                self._id_to_meta[nid] = (old_kind, first_seen, old_note)
        return self._key_to_id[key]

    def all_entities(self) -> list[tuple[str, str, int, str]]:
        return sorted(
            [(eid, kind, fs, note) for eid, (kind, fs, note) in self._id_to_meta.items()],
            key=lambda row: (row[2], row[0]),
        )


def build() -> None:
    CASE_DIR.mkdir(parents=True, exist_ok=True)
    if CONTRACT_SRC.exists():
        shutil.copy2(CONTRACT_SRC, CASE_DIR / "contract.csv")

    pool = IdPool()
    rows: list[tuple[int, int, int, str, str, str, str, str, str]] = []
    emitted_kinds: set[str] = set()

    def ensure_kind(eid: str, kind: str, t: int, source: str) -> None:
        if eid not in emitted_kinds:
            emitted_kinds.add(eid)
            rows.append((t, t, t, source, "kind", eid, "", kind, ""))

    def emit(known: int, at: int, end: int, source: str, op: str, x: str, r: str, y: str, ref: str = "") -> int:
        assert known >= 0 and at >= 0 and end >= at
        rows.append((known, at, end, source, op, x, r, y, ref))
        return len(rows) - 1

    # Shared canonical state/value nodes
    val_routine_10b5 = pool.get("val:Routine_10b5_1", "value", 0, "state_tier_routine_10b5_1")
    val_routine_tax_f = pool.get("val:Routine_Tax_F", "value", 0, "state_tier_routine_tax_f")
    val_routine_gift = pool.get("val:Routine_Gift_Transfer", "value", 0, "state_tier_routine_gift")
    val_routine_s = pool.get("val:S_Routine", "value", 0, "state_tier_s_routine")
    val_item_502 = pool.get("val:Item_5_02", "value", 0, "state_8k_item_5_02")
    val_item_801 = pool.get("val:Item_8_01", "value", 0, "state_8k_item_8_01")
    val_passive_13g = pool.get("val:Passive_13G_13F", "value", 0, "state_passive_blockholder")
    val_planned_succ = pool.get("val:Planned_Succession", "value", 0, "state_planned_succession")

    for v in (
        val_routine_10b5,
        val_routine_tax_f,
        val_routine_gift,
        val_routine_s,
        val_item_502,
        val_item_801,
        val_passive_13g,
        val_planned_succ,
    ):
        ensure_kind(v, "value", 0, "src_corporate_8k_nt")

    # Create 36 benign issuers across 3 SIC hubs
    sic_hubs = [
        pool.get(f"hub:sic_{i}", "hub", 0, f"sic_sector_hub_{i}")
        for i in range(3)
    ]
    for h in sic_hubs:
        ensure_kind(h, "hub", 0, "src_filer_audit_xbrl")

    issuers: list[str] = []
    for i in range(36):
        iss = pool.get(f"issuer:{i:02d}", "issuer", 24, f"benign_issuer_{i:02d}")
        issuers.append(iss)
        ensure_kind(iss, "issuer", 24, "src_filer_audit_xbrl")
        # Assign to SIC hub (first 15 share sic_hubs[0] for Trap 6)
        hub = sic_hubs[0] if i < 15 else sic_hubs[1 + (i % 2)]
        emit(24, 24, 24, "src_filer_audit_xbrl", "edge", iss, "uses", hub)

        # Baseline routine Form 4 activity so every issuer is active in baseline
        ins = pool.get(f"insider:base_{i:02d}", "insider", 120 + (i * 12) % 480, f"routine_officer_{i:02d}")
        t_b = 120 + (i * 24) % 1200
        ensure_kind(ins, "insider", t_b, "src_section16_insider")
        emit(t_b, t_b, t_b, "src_section16_insider", "edge", ins, "part_of", iss)
        doc = pool.get(f"filing:base_f4_{i:02d}", "filing", t_b, "routine_form4_baseline")
        ensure_kind(doc, "filing", t_b, "src_section16_insider")
        emit(t_b, t_b, t_b, "src_section16_insider", "edge", ins, "sends", doc)
        emit(t_b, t_b, t_b, "src_section16_insider", "edge", doc, "at", iss)
        emit(t_b, t_b, t_b, "src_section16_insider", "edge", doc, "state", val_routine_s)

    # -------------------------------------------------------------------------
    # TRAP 1: 30-issuer passive index fund supernode (2 institutional giants)
    # -------------------------------------------------------------------------
    index_group = pool.get("hub:passive_index_advisor", "hub", 48, "passive_index_advisor_group")
    ensure_kind(index_group, "hub", 48, "src_blockholder_13d_13f")
    for f_idx in range(2):
        fund = pool.get(f"inst:index_supernode_{f_idx}", "institution", 48, f"passive_index_fund_{f_idx}")
        ensure_kind(fund, "institution", 48, "src_blockholder_13d_13f")
        emit(48, 48, 48, "src_blockholder_13d_13f", "edge", fund, "uses", index_group)
        # File baseline 13F/13G and eval 13F/13G across 30 issuers
        for t_filing, phase in ((360 + f_idx * 24, "base"), (2520 + f_idx * 24, "eval")):
            for iss_i in range(30):
                iss = issuers[iss_i]
                doc = pool.get(f"filing:idx_{f_idx}_{phase}_{iss_i:02d}", "filing", t_filing, "passive_13f_13g")
                ensure_kind(doc, "filing", t_filing, "src_blockholder_13d_13f")
                emit(t_filing, t_filing, t_filing, "src_blockholder_13d_13f", "edge", fund, "sends", doc)
                emit(t_filing, t_filing, t_filing, "src_blockholder_13d_13f", "edge", doc, "at", iss)
                emit(t_filing, t_filing, t_filing, "src_blockholder_13d_13f", "edge", doc, "state", val_passive_13g)

    # -------------------------------------------------------------------------
    # TRAP 2: 8-officer RSU tax-withholding F / 10b5-1 wave on one issuer
    # -------------------------------------------------------------------------
    rsu_issuer = issuers[30]
    rsu_plan = pool.get("hub:rsu_vesting_plan", "hub", 240, "scheduled_rsu_tax_plan")
    ensure_kind(rsu_plan, "hub", 240, "src_section16_insider")
    for off_i in range(8):
        off = pool.get(f"insider:rsu_off_{off_i}", "insider", 240, f"rsu_officer_{off_i}")
        ensure_kind(off, "insider", 240, "src_section16_insider")
        emit(240, 240, 240, "src_section16_insider", "edge", off, "part_of", rsu_issuer)
        emit(240, 240, EVAL_END, "src_section16_insider", "expected", off, "uses", rsu_plan)
        # Baseline vest at t=720, eval vest wave at t=2880 (all 8 officers same day)
        for t_vest, tag in ((720, "b"), (2880, "e")):
            doc = pool.get(f"filing:rsu_{tag}_{off_i}", "filing", t_vest, "rsu_tax_withholding_form4")
            ensure_kind(doc, "filing", t_vest, "src_section16_insider")
            emit(t_vest, t_vest, t_vest, "src_section16_insider", "edge", off, "sends", doc)
            emit(t_vest, t_vest, t_vest, "src_section16_insider", "edge", doc, "at", rsu_issuer)
            emit(t_vest, t_vest, t_vest, "src_section16_insider", "edge", off, "uses", rsu_plan)
            emit(t_vest, t_vest, t_vest, "src_section16_insider", "edge", doc, "state", val_routine_tax_f)

    # -------------------------------------------------------------------------
    # TRAP 3: Blue-chip interlocking independent director + benign CEO retirement 5.02
    # -------------------------------------------------------------------------
    ind_dir = pool.get("insider:interlock_dir", "insider", 96, "independent_interlocking_director")
    ensure_kind(ind_dir, "insider", 96, "src_section16_insider")
    for k in range(4):
        bc_iss = issuers[31 + k]
        emit(96, 96, 96, "src_section16_insider", "edge", ind_dir, "part_of", bc_iss)
        emit(96, 96, EVAL_END, "src_section16_insider", "expected", ind_dir, "part_of", bc_iss)
        # Routine director grant/holding filing in eval
        t_dir = 2640 + k * 48
        doc = pool.get(f"filing:dir_routine_{k}", "filing", t_dir, "director_routine_form4")
        ensure_kind(doc, "filing", t_dir, "src_section16_insider")
        emit(t_dir, t_dir, t_dir, "src_section16_insider", "edge", ind_dir, "sends", doc)
        emit(t_dir, t_dir, t_dir, "src_section16_insider", "edge", doc, "at", bc_iss)
        emit(t_dir, t_dir, t_dir, "src_section16_insider", "edge", doc, "state", val_routine_10b5)

    # Benign planned CEO retirement 8-K Item 5.02 on issuers[31]
    retire_iss = issuers[31]
    retire_doc = pool.get("filing:benign_502_retire", "filing", 3120, "benign_ceo_retirement_8k")
    ensure_kind(retire_doc, "filing", 3120, "src_corporate_8k_nt")
    emit(1440, 1440, EVAL_END, "src_corporate_8k_nt", "expected", retire_iss, "state", val_planned_succ)
    emit(3120, 3120, 3120, "src_corporate_8k_nt", "edge", retire_iss, "sends", retire_doc)
    emit(3120, 3120, 3120, "src_corporate_8k_nt", "edge", retire_doc, "at", retire_iss)
    emit(3120, 3120, 3120, "src_corporate_8k_nt", "edge", retire_doc, "state", val_item_502)
    emit(3120, 3120, 3120, "src_corporate_8k_nt", "edge", retire_iss, "state", val_planned_succ)

    # -------------------------------------------------------------------------
    # TRAP 4: Founder large 10b5-1 scheduled sales (6 periodic tranches)
    # -------------------------------------------------------------------------
    founder_iss = issuers[35]
    founder = pool.get("insider:founder_10b5", "insider", 168, "founder_scheduled_10b5_seller")
    founder_plan = pool.get("hub:founder_10b5_plan", "hub", 168, "founder_10b5_1_trading_plan")
    ensure_kind(founder, "insider", 168, "src_section16_insider")
    ensure_kind(founder_plan, "hub", 168, "src_section16_insider")
    emit(168, 168, 168, "src_section16_insider", "edge", founder, "part_of", founder_iss)
    emit(168, 168, EVAL_END, "src_section16_insider", "expected", founder, "uses", founder_plan)
    for tranche in range(6):
        t_sale = 360 + tranche * 672  # every 4 weeks across baseline & eval
        doc = pool.get(f"filing:founder_10b5_{tranche}", "filing", t_sale, "founder_scheduled_10b5_form4")
        ensure_kind(doc, "filing", t_sale, "src_section16_insider")
        emit(t_sale, t_sale, t_sale, "src_section16_insider", "edge", founder, "sends", doc)
        emit(t_sale, t_sale, t_sale, "src_section16_insider", "edge", doc, "at", founder_iss)
        emit(t_sale, t_sale, t_sale, "src_section16_insider", "edge", founder, "uses", founder_plan)
        emit(t_sale, t_sale, t_sale, "src_section16_insider", "edge", doc, "state", val_routine_10b5)

    # -------------------------------------------------------------------------
    # TRAP 5: 4-trust joint Form 4 G/J internal gift/estate transfers
    # -------------------------------------------------------------------------
    trust_iss = issuers[32]
    trusts = [
        pool.get(f"insider:family_trust_{ti}", "insider", 300, f"family_trust_{ti}")
        for ti in range(4)
    ]
    for tr in trusts:
        ensure_kind(tr, "insider", 300, "src_section16_insider")
        emit(300, 300, 300, "src_section16_insider", "edge", tr, "part_of", trust_iss)
    for t_joint, tag in ((960, "base"), (3360, "eval")):
        jdoc = pool.get(f"filing:joint_gj_{tag}", "filing", t_joint, "joint_trust_gift_transfer_form4")
        ensure_kind(jdoc, "filing", t_joint, "src_section16_insider")
        for tr in trusts:
            emit(t_joint, t_joint, t_joint, "src_section16_insider", "edge", tr, "sends", jdoc)
        emit(t_joint, t_joint, t_joint, "src_section16_insider", "edge", jdoc, "at", trust_iss)
        emit(t_joint, t_joint, t_joint, "src_section16_insider", "edge", jdoc, "state", val_routine_gift)

    # -------------------------------------------------------------------------
    # TRAP 6: 15-issuer industry-wide technical 8-K Item 8.01 storm
    # -------------------------------------------------------------------------
    for i in range(15):
        iss = issuers[i]
        t_storm = 3600 + (i % 3) * 12  # all within 36 hours in eval
        doc = pool.get(f"filing:storm_801_{i:02d}", "filing", t_storm, "benign_8k_item_8_01")
        ensure_kind(doc, "filing", t_storm, "src_corporate_8k_nt")
        emit(t_storm, t_storm, t_storm, "src_corporate_8k_nt", "edge", iss, "sends", doc)
        emit(t_storm, t_storm, t_storm, "src_corporate_8k_nt", "edge", doc, "at", iss)
        emit(t_storm, t_storm, t_storm, "src_corporate_8k_nt", "edge", doc, "state", val_item_801)

    # -------------------------------------------------------------------------
    # TRAP 7: possibly_same -> cannot_link retraction
    # -------------------------------------------------------------------------
    ent_a = pool.get("inst:retract_a", "institution", 600, "distinct_filer_a")
    ent_b = pool.get("inst:retract_b", "institution", 600, "distinct_filer_b")
    shared_agent = pool.get("hub:shared_filing_agent", "hub", 600, "third_party_filing_agent")
    ensure_kind(ent_a, "institution", 600, "src_blockholder_13d_13f")
    ensure_kind(ent_b, "institution", 600, "src_blockholder_13d_13f")
    ensure_kind(shared_agent, "hub", 600, "src_blockholder_13d_13f")
    emit(600, 600, 600, "src_blockholder_13d_13f", "edge", ent_a, "uses", shared_agent)
    emit(600, 600, 600, "src_blockholder_13d_13f", "edge", ent_b, "uses", shared_agent)
    # Tentative link in baseline, then explicitly retracted + cannot_link in eval
    tentative_tag = "tentative_same_ab"
    emit(1800, 1800, 1800, "src_blockholder_13d_13f", "edge", ent_a, "related", ent_b, ref=tentative_tag)
    emit(3000, 3000, 3000, "src_blockholder_13d_13f", "cannot_link", ent_a, "", ent_b)
    emit(3000, 3000, 3000, "src_blockholder_13d_13f", "withdraw", ent_a, "related", ent_b, ref=tentative_tag)

    # -------------------------------------------------------------------------
    # Ticks: 4 baseline ticks + weekly (168h) eval ticks
    # -------------------------------------------------------------------------
    baseline_ticks = [
        BASELINE_END // 4,
        BASELINE_END // 2,
        (3 * BASELINE_END) // 4,
        BASELINE_END,
    ]
    eval_ticks = list(range(BASELINE_END + 168, EVAL_END + 1, 168))
    if eval_ticks[-1] != EVAL_END:
        eval_ticks.append(EVAL_END)
    for tk in baseline_ticks + eval_ticks:
        emit(tk, tk, tk, "src_corporate_8k_nt", "tick", "", "", "")

    # Sort deterministically by (known, op_priority, at, end, source, x, r, y)
    op_order = {
        "kind": 0,
        "expected": 1,
        "edge": 2,
        "cannot_link": 3,
        "withdraw": 4,
        "tick": 9,
    }
    rows.sort(key=lambda row: (row[0], op_order.get(row[4], 5), row[1], row[2], row[3], row[5], row[6], row[7]))

    # Resolve symbolic ref tags to actual assigned sNNNNNN IDs
    tag_to_sid: dict[str, str] = {}
    final_rows: list[list[object]] = []
    for idx, (known, at, end, source, op, x, r, y, ref) in enumerate(rows, start=1):
        sid = f"s{idx:06d}"
        out_ref = ""
        if ref:
            if op == "withdraw":
                out_ref = tag_to_sid.get(ref, "")
            else:
                tag_to_sid[ref] = sid
        final_rows.append([sid, known, at, end, source, op, x, r, y, out_ref])

    # Write tx_stream.csv
    with (CASE_DIR / "tx_stream.csv").open("w", newline="", encoding="utf-8") as f:
        w = csv.writer(f)
        w.writerow(["id", "known", "at", "end", "source", "op", "x", "r", "y", "ref"])
        w.writerows(final_rows)

    # Write entities.csv
    with (CASE_DIR / "entities.csv").open("w", newline="", encoding="utf-8") as f:
        w = csv.writer(f)
        w.writerow(["entity_id", "kind", "first_seen", "note"])
        for eid, kind, fs, note in pool.all_entities():
            w.writerow([eid, kind, fs, note])

    # Write sealed-gold.csv (header-only: zero blowups)
    with (CASE_DIR / "sealed-gold.csv").open("w", newline="", encoding="utf-8") as f:
        w = csv.writer(f)
        w.writerow(["case", "entity_id", "blowup_time", "earliest_precursor", "event_type", "kind"])

    # Write case_meta.json
    meta = {
        "case": CASE_NAME,
        "domain": "sec_edgar",
        "time_unit": "hours",
        "baseline_end": BASELINE_END,
        "eval_end": EVAL_END,
        "window_hours": WINDOW_HOURS,
        "description": "Benign capital-market control case with 7 false-positive traps and zero blowups",
    }
    with (CASE_DIR / "case_meta.json").open("w", encoding="utf-8") as f:
        json.dump(meta, f, indent=2)
        f.write("\n")

    print(
        f"Built {CASE_NAME}: rows={len(final_rows)} entities={len(pool.all_entities())} "
        f"issuers={len(issuers)} blowups=0"
    )


if __name__ == "__main__":
    build()
