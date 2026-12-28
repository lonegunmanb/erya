#!/usr/bin/env python3
"""Generate the benign control case `cases/ctrl-normal-payments` with 7 hard normal-payment traps.

Zero fraud in sealed-gold.csv. Strictly adheres to the 10-column tx_stream.csv contract
and full entity anonymity (^n:\\d{5}$).
"""

from __future__ import annotations

import csv
import json
import random
import shutil
from dataclasses import dataclass
from pathlib import Path
from typing import Dict, List, Tuple

ROOT = Path(__file__).resolve().parent
TEMPLATE_CONTRACT = ROOT / "templates" / "contract.csv"
OUT_DIR = ROOT / "cases" / "ctrl-normal-payments"

ALLOWED_OPS = {
    "edge", "kind", "functional", "different", "forbidden", "expected",
    "coverage", "same_as", "possibly_same", "cannot_link", "copy",
    "confirm", "refute", "withdraw", "tick",
}
ALLOWED_RELS = {
    "at", "part_of", "member_of", "controls", "uses", "depends_on",
    "assigned_to", "contacts", "sends", "receives", "accesses", "affects",
    "state", "related",
}
ALLOWED_KINDS = {
    "account", "tx", "device", "merchant", "endpoint", "value", "person", "unknown",
}
ALLOWED_SOURCES = {
    "src_payment_switch",
    "src_device_telemetry",
    "src_account_kyc",
    "src_merchant_delivery",
    "src_clearing_settlement",
}


@dataclass
class EntitySpec:
    real_label: str
    kind: str
    notes: str


class StreamBuilder:
    def __init__(self, seed: int = 20260401) -> None:
        self.rng = random.Random(seed)
        self._entities: Dict[str, EntitySpec] = {}
        self._raw_rows: List[dict] = []
        self._notes: List[Tuple[int, str, str]] = []
        self._tx_counter = 0

    def ensure_entity(self, real_label: str, kind: str, notes: str = "") -> str:
        assert kind in ALLOWED_KINDS, f"invalid kind: {kind}"
        if real_label not in self._entities:
            self._entities[real_label] = EntitySpec(real_label=real_label, kind=kind, notes=notes)
        return real_label

    def new_tx(self, tag: str, product_cd: str, notes_extra: str = "") -> str:
        self._tx_counter += 1
        label = f"tx:{tag}:{self._tx_counter:04d}"
        note = f"tx|ProductCD={product_cd}" + (f"|{notes_extra}" if notes_extra else "")
        self.ensure_entity(label, "tx", note)
        return label

    def add_row(
        self,
        *,
        known: int,
        at: int,
        end: int,
        source: str,
        op: str,
        x: str = "",
        r: str = "",
        y: str = "",
        ref_key: str = "",
        row_key: str = "",
    ) -> str:
        assert source in ALLOWED_SOURCES, f"invalid source: {source}"
        assert op in ALLOWED_OPS, f"invalid op: {op}"
        if r:
            assert r in ALLOWED_RELS, f"invalid rel: {r}"
        assert 0 <= at <= end, f"invalid interval at={at} end={end}"
        if op in ("edge", "coverage"):
            assert end <= known, f"edge/coverage end={end} > known={known}"
        key = row_key or f"_k{len(self._raw_rows) + 1:06d}"
        self._raw_rows.append(
            {
                "row_key": key,
                "known": known,
                "at": at,
                "end": end,
                "source": source,
                "op": op,
                "x": x,
                "r": r,
                "y": y,
                "ref_key": ref_key,
            }
        )
        return key

    def add_note(self, known: int, topic: str, detail: str) -> None:
        self._notes.append((known, topic, detail))

    def emit_payment(
        self,
        *,
        t: int,
        acct: str,
        tx: str,
        amt_tier: str,
        product_cd_node: str,
        addr1: str = "",
        addr2: str = "",
        p_email: str = "",
        device: str = "",
        subnet: str = "",
        merchant: str = "",
        r_email: str = "",
    ) -> str:
        """Emit standard multi-source payment rows and return the sends edge row_key."""
        sends_key = self.add_row(
            known=t, at=t, end=t, source="src_payment_switch", op="edge",
            x=acct, r="sends", y=tx,
        )
        self.add_row(
            known=t, at=t, end=t, source="src_payment_switch", op="edge",
            x=tx, r="state", y=amt_tier,
        )
        self.add_row(
            known=t, at=t, end=t, source="src_payment_switch", op="edge",
            x=tx, r="part_of", y=product_cd_node,
        )
        if addr1:
            self.add_row(
                known=t, at=t, end=t, source="src_payment_switch", op="edge",
                x=acct, r="at", y=addr1,
            )
        if addr2:
            self.add_row(
                known=t, at=t, end=t, source="src_payment_switch", op="edge",
                x=acct, r="at", y=addr2,
            )
        if p_email:
            self.add_row(
                known=t, at=t, end=t, source="src_payment_switch", op="edge",
                x=acct, r="uses", y=p_email,
            )
        if device:
            self.add_row(
                known=t, at=t, end=t, source="src_device_telemetry", op="edge",
                x=acct, r="uses", y=device,
            )
            self.add_row(
                known=t, at=t, end=t, source="src_device_telemetry", op="edge",
                x=tx, r="depends_on", y=device,
            )
        if subnet:
            self.add_row(
                known=t, at=t, end=t, source="src_device_telemetry", op="edge",
                x=acct, r="uses", y=subnet,
            )
        if merchant:
            self.add_row(
                known=t, at=t, end=t, source="src_merchant_delivery", op="edge",
                x=tx, r="at", y=merchant,
            )
        if r_email:
            self.add_row(
                known=t, at=t, end=t, source="src_merchant_delivery", op="edge",
                x=tx, r="receives", y=r_email,
            )
        return sends_key

    def build_and_write(self, out_dir: Path) -> dict:
        out_dir.mkdir(parents=True, exist_ok=True)

        # Assign shuffled anonymous IDs ^n:\d{5}$ to every entity
        labels = sorted(self._entities.keys())
        self.rng.shuffle(labels)
        label_to_anon: Dict[str, str] = {
            lbl: f"n:{idx:05d}" for idx, lbl in enumerate(labels, start=1)
        }

        # Prepend kind declarations at known=0 (sorted by anon id)
        kind_rows: List[dict] = []
        for anon_idx, lbl in enumerate(labels, start=1):
            spec = self._entities[lbl]
            kind_rows.append(
                {
                    "row_key": f"_kind_{anon_idx:06d}",
                    "known": 0,
                    "at": 0,
                    "end": 0,
                    "source": "src_payment_switch",
                    "op": "kind",
                    "x": label_to_anon[lbl],
                    "r": "",
                    "y": spec.kind,
                    "ref_key": "",
                }
            )

        # Stable sort of non-kind rows by known
        ordered_events = sorted(self._raw_rows, key=lambda row: row["known"])
        all_rows = kind_rows + ordered_events

        # Assign final sequential IDs and resolve ref_key -> final row id
        key_to_id: Dict[str, str] = {}
        final_rows: List[dict] = []
        for idx, row in enumerate(all_rows, start=1):
            rid = f"e{idx:06d}"
            key_to_id[row["row_key"]] = rid
            x_val = label_to_anon[row["x"]] if row["x"] in label_to_anon else row["x"]
            if row["op"] == "kind":
                y_val = row["y"]
            else:
                y_val = label_to_anon[row["y"]] if row["y"] in label_to_anon else row["y"]
            ref_val = key_to_id[row["ref_key"]] if row["ref_key"] else ""
            final_rows.append(
                {
                    "id": rid,
                    "known": row["known"],
                    "at": row["at"],
                    "end": row["end"],
                    "source": row["source"],
                    "op": row["op"],
                    "x": x_val,
                    "r": row["r"],
                    "y": y_val,
                    "ref": ref_val,
                }
            )

        # Write tx_stream.csv
        stream_path = out_dir / "tx_stream.csv"
        with stream_path.open("w", newline="", encoding="utf-8") as f:
            writer = csv.DictWriter(
                f, fieldnames=["id", "known", "at", "end", "source", "op", "x", "r", "y", "ref"]
            )
            writer.writeheader()
            writer.writerows(final_rows)

        # Write entities.csv
        entities_path = out_dir / "entities.csv"
        with entities_path.open("w", newline="", encoding="utf-8") as f:
            writer = csv.writer(f)
            writer.writerow(["id", "kind", "real_label", "notes"])
            for lbl in labels:
                spec = self._entities[lbl]
                writer.writerow([label_to_anon[lbl], spec.kind, spec.real_label, spec.notes])

        # Write sealed-gold.csv (0 fraud — header only)
        gold_path = out_dir / "sealed-gold.csv"
        with gold_path.open("w", newline="", encoding="utf-8") as f:
            writer = csv.writer(f)
            writer.writerow(["case", "target", "kind", "auth_time", "settle_deadline", "amount", "ring_id"])

        # Write notes.csv
        notes_path = out_dir / "notes.csv"
        with notes_path.open("w", newline="", encoding="utf-8") as f:
            writer = csv.writer(f)
            writer.writerow(["known", "topic", "detail"])
            for known, topic, detail in sorted(self._notes, key=lambda item: item[0]):
                writer.writerow([known, topic, detail])

        # Copy contract.csv
        shutil.copyfile(TEMPLATE_CONTRACT, out_dir / "contract.csv")

        # Count tx stats
        tx_count = sum(1 for spec in self._entities.values() if spec.kind == "tx")
        acct_count = sum(1 for spec in self._entities.values() if spec.kind == "account")
        meta = {
            "case_id": "ctrl-normal-payments",
            "description": "Benign control case embedding 7 hard normal-payment traps with 0 fraud.",
            "time_unit": "minutes",
            "baseline_window": [0, 239],
            "eval_window": [240, 480],
            "entity_count": len(self._entities),
            "account_count": acct_count,
            "tx_count": tx_count,
            "stream_rows": len(final_rows),
            "fraud_tx_count": 0,
            "traps": [
                "1_supernode_cooccurrence",
                "2_flash_sale_burst",
                "3_family_shared_ipad",
                "4_corporate_procurement_card",
                "5_customer_international_travel",
                "6_friendly_fraud_dispute_retraction",
                "7_same_name_collision_rollback",
            ],
        }
        with (out_dir / "case_meta.json").open("w", encoding="utf-8") as f:
            json.dump(meta, f, indent=2)

        return meta


def generate_ctrl_normal_payments() -> dict:
    b = StreamBuilder(seed=20260401)
    rng = b.rng

    # Shared value nodes
    amt_low = b.ensure_entity("amt_tier:lt_q90", "value", "amount tier < Q90")
    amt_mid = b.ensure_entity("amt_tier:q90_q98", "value", "amount tier [Q90, Q98)")
    amt_high = b.ensure_entity("amt_tier:ge_q98", "value", "amount tier >= Q98")
    prod_w = b.ensure_entity("product_cd:W", "value", "ProductCD=W")
    prod_h = b.ensure_entity("product_cd:H", "value", "ProductCD=H")
    prod_c = b.ensure_entity("product_cd:C", "value", "ProductCD=C")
    prod_r = b.ensure_entity("product_cd:R", "value", "ProductCD=R")

    # ------------------------------------------------------------------
    # Trap 1: Supernode co-occurrence (Alibaba GDB §6.0)
    # 28 normal buyers sharing addr2=87.0, addr1=315.0, ProductCD=W,
    # common browser, and gmail.com
    # ------------------------------------------------------------------
    addr2_87 = b.ensure_entity("addr2:87.0", "endpoint", "supernode country 87.0")
    addr1_315 = b.ensure_entity("addr1:315.0", "endpoint", "supernode metro 315.0")
    gmail = b.ensure_entity("p_email:gmail.com", "endpoint", "supernode email gmail.com")
    common_browser = b.ensure_entity("device:Chrome_Win10_Desktop", "device", "supernode common browser")

    b.add_note(0, "trap1_supernode", "28 normal buyers sharing addr2=87.0, addr1=315.0, ProductCD=W, gmail.com, Chrome/Win10")
    for i in range(1, 29):
        acct = b.ensure_entity(f"acct:supernode_buyer_{i:02d}", "account", "trap1 supernode buyer")
        # 1-2 baseline txs and 1-2 eval txs with jittered times
        base_times = sorted(rng.sample(range(5, 236), k=rng.choice([1, 2])))
        eval_times = sorted(rng.sample(range(243, 474), k=rng.choice([1, 2])))
        for t in base_times + eval_times:
            tx = b.new_tx(f"t1_b{i:02d}", "W", "trap1_supernode")
            tier = amt_mid if rng.random() < 0.15 else amt_low
            b.emit_payment(
                t=t, acct=acct, tx=tx, amt_tier=tier, product_cd_node=prod_w,
                addr1=addr1_315, addr2=addr2_87, p_email=gmail,
                device=common_browser if rng.random() < 0.7 else "",
            )

    # ------------------------------------------------------------------
    # Trap 2: Black Friday / Double-11 flash sale
    # 20 unrelated normal buyers purchasing same high-priced item at same
    # flagship merchant within 15 minutes (t in [293, 307])
    # ------------------------------------------------------------------
    flagship = b.ensure_entity("merchant:flagship_electronics", "merchant", "trap2 flash-sale flagship merchant")
    b.add_note(293, "trap2_flash_sale", "20 unrelated buyers hit flagship merchant with amt_high in [293, 307]")
    for i in range(1, 21):
        acct = b.ensure_entity(f"acct:flash_buyer_{i:02d}", "account", "trap2 flash-sale buyer")
        dev = b.ensure_entity(f"device:flash_phone_{i:02d}", "device", "unique buyer phone")
        a1 = b.ensure_entity(f"addr1:flash_city_{i:02d}", "endpoint", "buyer city")
        em = b.ensure_entity(f"p_email:flash_isp_{i:02d}.net", "endpoint", "buyer email domain")
        sub = b.ensure_entity(f"subnet:flash_net_{i:02d}", "endpoint", "buyer subnet")
        # Baseline purchase for ~half of the buyers so merchant & buyers have history
        if i <= 12:
            tb = rng.randint(11, 229)
            tx_b = b.new_tx(f"t2_base_{i:02d}", "H", "trap2_baseline")
            b.emit_payment(
                t=tb, acct=acct, tx=tx_b, amt_tier=amt_low, product_cd_node=prod_h,
                addr1=a1, addr2=addr2_87, p_email=em, device=dev, subnet=sub,
                merchant=flagship if i <= 6 else "",
            )
        # Flash sale burst purchase in [293, 307]
        tf = rng.randint(293, 307)
        tx_f = b.new_tx(f"t2_flash_{i:02d}", "H", "trap2_flash_sale")
        b.emit_payment(
            t=tf, acct=acct, tx=tx_f, amt_tier=amt_high, product_cd_node=prod_h,
            addr1=a1, addr2=addr2_87, p_email=em, device=dev, subnet=sub,
            merchant=flagship,
        )

    # ------------------------------------------------------------------
    # Trap 3: Registered family sharing living-room iPad
    # 3 family accounts with expected(related) + cannot_link at t=0
    # ------------------------------------------------------------------
    fam_accts = [
        b.ensure_entity("acct:family_mom", "account", "trap3 registered family"),
        b.ensure_entity("acct:family_dad", "account", "trap3 registered family"),
        b.ensure_entity("acct:family_teen", "account", "trap3 registered family"),
    ]
    family_ipad = b.ensure_entity("device:family_livingroom_ipad", "device", "trap3 shared family iPad")
    family_addr = b.ensure_entity("addr1:family_home_204", "endpoint", "trap3 family home address")
    family_subnet = b.ensure_entity("subnet:family_home_wifi", "endpoint", "trap3 family home wifi")
    family_email = b.ensure_entity("p_email:icloud.com", "endpoint", "family email provider")

    b.add_note(0, "trap3_family_ipad", "3 registered family accounts (expected related + cannot_link) sharing living-room iPad")
    for idx_a in range(len(fam_accts)):
        for idx_b in range(idx_a + 1, len(fam_accts)):
            a, c = fam_accts[idx_a], fam_accts[idx_b]
            b.add_row(
                known=0, at=0, end=480, source="src_account_kyc", op="expected",
                x=a, r="related", y=c,
            )
            b.add_row(
                known=0, at=0, end=480, source="src_account_kyc", op="expected",
                x=c, r="related", y=a,
            )
            b.add_row(
                known=0, at=0, end=0, source="src_account_kyc", op="cannot_link",
                x=a, y=c,
            )

    fam_schedules = [
        (fam_accts[0], [19, 134, 267, 391]),
        (fam_accts[1], [47, 178, 281, 424]),
        (fam_accts[2], [93, 211, 349, 453]),
    ]
    for acct, times in fam_schedules:
        for t in times:
            tx = b.new_tx("t3_fam", "R", "trap3_family_ipad")
            b.emit_payment(
                t=t, acct=acct, tx=tx,
                amt_tier=amt_mid if t > 350 else amt_low,
                product_cd_node=prod_r,
                addr1=family_addr, addr2=addr2_87, p_email=family_email,
                device=family_ipad, subnet=family_subnet,
            )

    # ------------------------------------------------------------------
    # Trap 4: Corporate procurement card
    # Regular jittered periodic high-value travel/cloud payments across baseline & eval
    # ------------------------------------------------------------------
    corp_acct = b.ensure_entity("acct:corp_procurement_01", "account", "trap4 corporate procurement card")
    corp_dev = b.ensure_entity("device:corp_finance_workstation", "device", "trap4 corporate workstation")
    corp_addr = b.ensure_entity("addr1:corp_hq_441", "endpoint", "trap4 corporate HQ")
    corp_subnet = b.ensure_entity("subnet:corp_vpn_gateway", "endpoint", "trap4 corporate VPN")
    corp_email = b.ensure_entity("p_email:acme-corp.example", "endpoint", "trap4 corporate domain")
    cloud_vendor = b.ensure_entity("merchant:cloud_infra_vendor", "merchant", "trap4 cloud vendor")
    travel_vendor = b.ensure_entity("merchant:corp_travel_agency", "merchant", "trap4 travel vendor")

    b.add_note(27, "trap4_corp_card", "Corporate procurement card periodic jittered high-value payments in baseline and eval")
    corp_times = [27, 89, 152, 214, 278, 341, 403, 461]
    for idx, t in enumerate(corp_times):
        tx = b.new_tx("t4_corp", "C", "trap4_corp_procurement")
        vendor = cloud_vendor if idx % 2 == 0 else travel_vendor
        b.emit_payment(
            t=t, acct=corp_acct, tx=tx, amt_tier=amt_high, product_cd_node=prod_c,
            addr1=corp_addr, addr2=addr2_87, p_email=corp_email,
            device=corp_dev, subnet=corp_subnet, merchant=vendor,
        )

    # ------------------------------------------------------------------
    # Trap 5: Long-time customer international travel
    # New foreign addr1/addr2 + high-tier hotel/flight, but SAME unique personal phone
    # ------------------------------------------------------------------
    trav_acct = b.ensure_entity("acct:loyal_traveler_01", "account", "trap5 international traveler")
    trav_phone = b.ensure_entity("device:loyal_traveler_iphone15", "device", "trap5 unique personal phone")
    trav_home_a1 = b.ensure_entity("addr1:home_boston_112", "endpoint", "trap5 home city")
    trav_home_sub = b.ensure_entity("subnet:home_fiber_112", "endpoint", "trap5 home subnet")
    trav_email = b.ensure_entity("p_email:fastmail.com", "endpoint", "trap5 personal email")
    trav_intl_a1 = b.ensure_entity("addr1:tokyo_shinjuku_881", "endpoint", "trap5 foreign city")
    trav_intl_a2 = b.ensure_entity("addr2:60.0", "endpoint", "trap5 foreign country")
    trav_intl_sub = b.ensure_entity("subnet:tokyo_hotel_roam", "endpoint", "trap5 foreign subnet")
    hotel_merch = b.ensure_entity("merchant:tokyo_grand_hotel", "merchant", "trap5 foreign hotel")
    airline_merch = b.ensure_entity("merchant:pacific_airlines", "merchant", "trap5 airline")

    b.add_note(312, "trap5_intl_travel", "Loyal customer travels to foreign addr1/addr2 with amt_high on same personal phone")
    for t in [18, 74, 139, 196]:
        tx = b.new_tx("t5_home", "H", "trap5_home_baseline")
        b.emit_payment(
            t=t, acct=trav_acct, tx=tx, amt_tier=amt_low, product_cd_node=prod_h,
            addr1=trav_home_a1, addr2=addr2_87, p_email=trav_email,
            device=trav_phone, subnet=trav_home_sub,
        )
    for t, merch in [(312, airline_merch), (368, hotel_merch)]:
        tx = b.new_tx("t5_intl", "H", "trap5_intl_travel")
        b.emit_payment(
            t=t, acct=trav_acct, tx=tx, amt_tier=amt_high, product_cd_node=prod_h,
            addr1=trav_intl_a1, addr2=trav_intl_a2, p_email=trav_email,
            device=trav_phone, subnet=trav_intl_sub, merchant=merch,
        )

    # ------------------------------------------------------------------
    # Trap 6: Friendly-fraud dispute + retraction
    # Parent mistakenly raises dispute (refute + forbidden), then submits
    # withdraw before settlement, followed by normal subscription payment
    # ------------------------------------------------------------------
    ff_acct = b.ensure_entity("acct:friendly_parent_01", "account", "trap6 friendly-fraud parent")
    ff_dev = b.ensure_entity("device:friendly_parent_macbook", "device", "trap6 parent laptop")
    ff_addr = b.ensure_entity("addr1:suburb_oak_332", "endpoint", "trap6 parent address")
    ff_sub = b.ensure_entity("subnet:suburb_oak_isp", "endpoint", "trap6 parent subnet")
    ff_email = b.ensure_entity("p_email:yahoo.com", "endpoint", "trap6 parent email")
    game_merch = b.ensure_entity("merchant:digital_game_sub", "merchant", "trap6 subscription merchant")
    game_remail = b.ensure_entity("r_email:receipts.gamesub.example", "endpoint", "trap6 delivery email")

    for t in [33, 147]:
        tx = b.new_tx("t6_base", "H", "trap6_sub_baseline")
        b.emit_payment(
            t=t, acct=ff_acct, tx=tx, amt_tier=amt_low, product_cd_node=prod_h,
            addr1=ff_addr, addr2=addr2_87, p_email=ff_email,
            device=ff_dev, subnet=ff_sub, merchant=game_merch, r_email=game_remail,
        )

    tx_disp = b.new_tx("t6_disputed", "H", "trap6_disputed_then_retracted")
    sends_disp_key = b.emit_payment(
        t=261, acct=ff_acct, tx=tx_disp, amt_tier=amt_mid, product_cd_node=prod_h,
        addr1=ff_addr, addr2=addr2_87, p_email=ff_email,
        device=ff_dev, subnet=ff_sub, merchant=game_merch, r_email=game_remail,
    )
    b.add_note(284, "trap6_dispute", "Parent mistakenly disputes tx at t=284 (refute + forbidden)")
    refute_key = b.add_row(
        known=284, at=261, end=261, source="src_clearing_settlement", op="refute",
        ref_key=sends_disp_key,
    )
    forbid_key = b.add_row(
        known=284, at=261, end=261, source="src_clearing_settlement", op="forbidden",
        x=ff_acct, r="sends", y=tx_disp,
    )
    b.add_note(319, "trap6_retraction", "Parent withdraws dispute at t=319 before settlement")
    b.add_row(
        known=319, at=319, end=319, source="src_clearing_settlement", op="withdraw",
        ref_key=refute_key,
    )
    b.add_row(
        known=319, at=319, end=319, source="src_clearing_settlement", op="withdraw",
        ref_key=forbid_key,
    )
    tx_follow = b.new_tx("t6_followup", "H", "trap6_normal_followup")
    b.emit_payment(
        t=388, acct=ff_acct, tx=tx_follow, amt_tier=amt_low, product_cd_node=prod_h,
        addr1=ff_addr, addr2=addr2_87, p_email=ff_email,
        device=ff_dev, subnet=ff_sub, merchant=game_merch, r_email=game_remail,
    )

    # ------------------------------------------------------------------
    # Trap 7: Same-name customer collision rollback
    # Shallow possibly_same + accidental same_as followed by cannot_link
    # from src_account_kyc, cleanly rolling back before concurrent payments
    # ------------------------------------------------------------------
    js_east = b.ensure_entity("acct:john_smith_east", "account", "trap7 same-name east")
    js_west = b.ensure_entity("acct:john_smith_west", "account", "trap7 same-name west")
    dev_east = b.ensure_entity("device:js_east_pixel", "device", "trap7 east phone")
    dev_west = b.ensure_entity("device:js_west_galaxy", "device", "trap7 west phone")
    addr_east = b.ensure_entity("addr1:nyc_east_101", "endpoint", "trap7 east city")
    addr_west = b.ensure_entity("addr1:la_west_902", "endpoint", "trap7 west city")
    sub_east = b.ensure_entity("subnet:east_telco_101", "endpoint", "trap7 east subnet")
    sub_west = b.ensure_entity("subnet:west_telco_902", "endpoint", "trap7 west subnet")
    em_east = b.ensure_entity("p_email:outlook.com", "endpoint", "trap7 east email")
    em_west = b.ensure_entity("p_email:protonmail.com", "endpoint", "trap7 west email")

    for t in [22, 111, 189]:
        tx = b.new_tx("t7_east_b", "R", "trap7_east_baseline")
        b.emit_payment(
            t=t, acct=js_east, tx=tx, amt_tier=amt_low, product_cd_node=prod_r,
            addr1=addr_east, addr2=addr2_87, p_email=em_east,
            device=dev_east, subnet=sub_east,
        )
    for t in [41, 128, 203]:
        tx = b.new_tx("t7_west_b", "R", "trap7_west_baseline")
        b.emit_payment(
            t=t, acct=js_west, tx=tx, amt_tier=amt_low, product_cd_node=prod_r,
            addr1=addr_west, addr2=addr2_87, p_email=em_west,
            device=dev_west, subnet=sub_west,
        )

    b.add_note(255, "trap7_collision", "Shallow possibly_same at t=255, accidental same_as at t=268, cannot_link rollback at t=277")
    b.add_row(
        known=255, at=255, end=255, source="src_account_kyc", op="possibly_same",
        x=js_east, y=js_west,
    )
    same_key = b.add_row(
        known=268, at=268, end=268, source="src_account_kyc", op="same_as",
        x=js_east, y=js_west,
    )
    b.add_row(
        known=277, at=277, end=277, source="src_account_kyc", op="cannot_link",
        x=js_east, y=js_west,
    )
    b.add_row(
        known=277, at=277, end=277, source="src_account_kyc", op="withdraw",
        ref_key=same_key,
    )

    # Concurrent payments from both distinct people after rollback
    for t_e, t_w in [(304, 306), (412, 415)]:
        tx_e = b.new_tx("t7_east_e", "R", "trap7_east_concurrent")
        b.emit_payment(
            t=t_e, acct=js_east, tx=tx_e, amt_tier=amt_low, product_cd_node=prod_r,
            addr1=addr_east, addr2=addr2_87, p_email=em_east,
            device=dev_east, subnet=sub_east,
        )
        tx_w = b.new_tx("t7_west_e", "R", "trap7_west_concurrent")
        b.emit_payment(
            t=t_w, acct=js_west, tx=tx_w, amt_tier=amt_low, product_cd_node=prod_r,
            addr1=addr_west, addr2=addr2_87, p_email=em_west,
            device=dev_west, subnet=sub_west,
        )

    # Periodic tick rows: baseline boundaries and every 30m in eval
    for tick_t in [60, 120, 180, 240, 270, 300, 330, 360, 390, 420, 450, 480]:
        b.add_row(known=tick_t, at=tick_t, end=tick_t, source="src_payment_switch", op="tick")

    return b.build_and_write(OUT_DIR)


if __name__ == "__main__":
    summary = generate_ctrl_normal_payments()
    print(json.dumps(summary, indent=2))
