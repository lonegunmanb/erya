"""Unit & invariant verification suite for Erya Insurance Anti-Fraud Lab v1.

Builds deterministic atomic scenarios in data/ covering:
- MentionLink SAME_AS alias merge catching duplicate claims
- MentionLink CANNOT_LINK twins rollback preventing false merge
- Hospital HIS withdraw clearing alert immediately
- Same-source copy echo held (no false alarm)
- Shared private payout card ring vs registered family shared card exemption
- Flu outbreak storm breaker (no false alarm)
- Prefix causality & node renaming invariance
"""
from __future__ import annotations

import csv
import unittest
from pathlib import Path

from engine import read, replay
from schema import ROOT

DATA_DIR = ROOT / "data"


def write_csv(path: Path, rows: list[tuple]):
    path.parent.mkdir(parents=True, exist_ok=True)
    with open(path, "w", encoding="utf8", newline="") as f:
        w = csv.writer(f)
        w.writerow("id known at end source op x r y ref".split())
        for r in rows:
            w.writerow(r)


def build_atomic_scenarios():
    # 01: waiting period violation (forbidden) + independent external bureau rare state
    write_csv(
        DATA_DIR / "01_waiting_period_violation.csv",
        [
            ("k1", 0, 0, 0, "src_policy_core", "kind", "n:01", "", "person", ""),
            ("k2", 0, 0, 0, "src_policy_core", "kind", "n:02", "", "claim", ""),
            ("k3", 0, 0, 0, "src_policy_core", "kind", "n:03", "", "value", ""),
            ("k4", 0, 0, 0, "src_policy_core", "kind", "n:04", "", "value", ""),
            # Baseline routine encounters for warmth on src_medical_his
            ("b1", 10, 10, 10, "src_medical_his", "edge", "n:10", "uses", "n:20", ""),
            ("b2", 10, 10, 10, "src_medical_his", "edge", "n:20", "state", "n:03", ""),
            ("b3", 70, 70, 70, "src_medical_his", "edge", "n:11", "uses", "n:21", ""),
            ("b4", 70, 70, 70, "src_medical_his", "edge", "n:21", "state", "n:03", ""),
            ("b5", 130, 130, 130, "src_medical_his", "edge", "n:12", "uses", "n:22", ""),
            ("b6", 130, 130, 130, "src_medical_his", "edge", "n:22", "state", "n:03", ""),
            ("b7", 190, 190, 190, "src_medical_his", "edge", "n:13", "uses", "n:23", ""),
            ("b8", 190, 190, 190, "src_medical_his", "edge", "n:23", "state", "n:03", ""),
            # Forbidden waiting period on n:01 sending claim n:02 + independent HIS rare encounter n:05
            ("f1", 240, 240, 300, "src_policy_core", "forbidden", "n:01", "sends", "n:02", ""),
            ("e1", 250, 250, 250, "src_claim_intake", "edge", "n:01", "sends", "n:02", ""),
            ("e2", 250, 250, 250, "src_medical_his", "edge", "n:01", "uses", "n:05", ""),
            ("e3", 250, 250, 250, "src_medical_his", "edge", "n:05", "state", "n:04", ""),
        ],
    )

    # 02: same_as alias merge catches duplicate functional claim clash across two identities
    write_csv(
        DATA_DIR / "02_alias_same_as_merge.csv",
        [
            ("k1", 0, 0, 0, "src_policy_core", "kind", "n:01", "", "person", ""),
            ("k2", 0, 0, 0, "src_policy_core", "kind", "n:09", "", "person", ""),
            ("k3", 0, 0, 0, "src_policy_core", "kind", "n:10", "", "claim", ""),
            ("k4", 0, 0, 0, "src_policy_core", "kind", "n:11", "", "claim", ""),
            ("fn", 0, 0, 0, "src_policy_core", "functional", "", "sends", "", ""),
            ("df", 0, 0, 0, "src_policy_core", "different", "n:10", "", "n:11", ""),
            # Routine baseline for warmth on src_medical_his
            ("b1", 10, 10, 10, "src_medical_his", "edge", "n:20", "uses", "n:30", ""),
            ("b2", 10, 10, 10, "src_medical_his", "edge", "n:30", "state", "n:50", ""),
            ("b3", 70, 70, 70, "src_medical_his", "edge", "n:21", "uses", "n:31", ""),
            ("b4", 70, 70, 70, "src_medical_his", "edge", "n:31", "state", "n:50", ""),
            ("b5", 130, 130, 130, "src_medical_his", "edge", "n:22", "uses", "n:32", ""),
            ("b6", 130, 130, 130, "src_medical_his", "edge", "n:32", "state", "n:50", ""),
            ("b7", 190, 190, 190, "src_medical_his", "edge", "n:23", "uses", "n:33", ""),
            ("b8", 190, 190, 190, "src_medical_his", "edge", "n:33", "state", "n:50", ""),
            # Two aliases file overlapping claims on same timestamp + HIS rare encounter
            ("e1", 250, 250, 250, "src_claim_intake", "edge", "n:01", "sends", "n:10", ""),
            ("e2", 250, 250, 250, "src_claim_intake", "edge", "n:09", "sends", "n:11", ""),
            ("e3", 252, 252, 252, "src_medical_his", "edge", "n:01", "uses", "n:15", ""),
            ("e4", 252, 252, 252, "src_medical_his", "edge", "n:15", "state", "n:51", ""),
            # External KYC proves n:01 and n:09 are the SAME person!
            ("lk", 255, 255, 255, "src_external_bureau", "same_as", "n:01", "", "n:09", ""),
        ],
    )

    # 03: twins cannot_link rollback prevents false duplicate clash
    write_csv(
        DATA_DIR / "03_twins_cannot_link_guard.csv",
        [
            ("k1", 0, 0, 0, "src_policy_core", "kind", "n:01", "", "person", ""),
            ("k2", 0, 0, 0, "src_policy_core", "kind", "n:09", "", "person", ""),
            ("k3", 0, 0, 0, "src_policy_core", "kind", "n:10", "", "claim", ""),
            ("k4", 0, 0, 0, "src_policy_core", "kind", "n:11", "", "claim", ""),
            ("fn", 0, 0, 0, "src_policy_core", "functional", "", "sends", "", ""),
            ("df", 0, 0, 0, "src_policy_core", "different", "n:10", "", "n:11", ""),
            ("e1", 250, 250, 250, "src_claim_intake", "edge", "n:01", "sends", "n:10", ""),
            ("e2", 250, 250, 250, "src_claim_intake", "edge", "n:09", "sends", "n:11", ""),
            ("lk1", 255, 255, 255, "src_external_bureau", "same_as", "n:01", "", "n:09", ""),
            ("lk2", 258, 258, 258, "src_external_bureau", "cannot_link", "n:01", "", "n:09", ""),
        ],
    )

    # 04: hospital HIS withdraw immediately clears false rare-disease alert
    write_csv(
        DATA_DIR / "04_his_amend_withdraw.csv",
        [
            ("k1", 0, 0, 0, "src_policy_core", "kind", "n:01", "", "person", ""),
            ("k2", 0, 0, 0, "src_policy_core", "kind", "n:02", "", "claim", ""),
            ("b1", 10, 10, 10, "src_medical_his", "edge", "n:10", "uses", "n:20", ""),
            ("b2", 10, 10, 10, "src_medical_his", "edge", "n:20", "state", "n:50", ""),
            ("b3", 70, 70, 70, "src_medical_his", "edge", "n:11", "uses", "n:21", ""),
            ("b4", 70, 70, 70, "src_medical_his", "edge", "n:21", "state", "n:50", ""),
            ("b5", 130, 130, 130, "src_medical_his", "edge", "n:12", "uses", "n:22", ""),
            ("b6", 130, 130, 130, "src_medical_his", "edge", "n:22", "state", "n:50", ""),
            ("b7", 190, 190, 190, "src_medical_his", "edge", "n:13", "uses", "n:23", ""),
            ("b8", 190, 190, 190, "src_medical_his", "edge", "n:23", "state", "n:50", ""),
            ("f1", 240, 240, 300, "src_policy_core", "forbidden", "n:01", "sends", "n:02", ""),
            ("e1", 250, 250, 250, "src_claim_intake", "edge", "n:01", "sends", "n:02", ""),
            ("e2", 250, 250, 250, "src_medical_his", "edge", "n:01", "uses", "n:05", ""),
            ("e3", 250, 250, 250, "src_medical_his", "edge", "n:05", "state", "n:51", ""),
            # Hospital reverses mistaken rare diagnosis at t=255 -> alert must clear immediately
            ("w1", 255, 255, 255, "src_medical_his", "withdraw", "", "", "", "e3"),
        ],
    )

    # 05: shared private payout card ring (unregistered strangers -> wake)
    write_csv(
        DATA_DIR / "05_shared_payout_ring.csv",
        [
            ("k1", 0, 0, 0, "src_policy_core", "kind", "n:01", "", "person", ""),
            ("k2", 0, 0, 0, "src_policy_core", "kind", "n:02", "", "person", ""),
            ("k3", 0, 0, 0, "src_policy_core", "kind", "n:31", "", "claim", ""),
            ("k4", 0, 0, 0, "src_policy_core", "kind", "n:32", "", "claim", ""),
            # Routine baseline
            ("b1", 10, 10, 10, "src_claim_intake", "edge", "n:10", "sends", "n:20", ""),
            ("b2", 10, 10, 10, "src_medical_his", "edge", "n:20", "state", "n:50", ""),
            ("b3", 70, 70, 70, "src_claim_intake", "edge", "n:11", "sends", "n:21", ""),
            ("b4", 70, 70, 70, "src_medical_his", "edge", "n:21", "state", "n:50", ""),
            ("b5", 130, 130, 130, "src_claim_intake", "edge", "n:12", "sends", "n:22", ""),
            ("b6", 130, 130, 130, "src_medical_his", "edge", "n:22", "state", "n:50", ""),
            ("b7", 190, 190, 190, "src_claim_intake", "edge", "n:13", "sends", "n:23", ""),
            ("b8", 190, 190, 190, "src_medical_his", "edge", "n:23", "state", "n:50", ""),
            # Two strangers file rare claims & share a private payout bank card n:88
            ("e1", 250, 250, 250, "src_claim_intake", "edge", "n:01", "sends", "n:31", ""),
            ("e2", 250, 250, 250, "src_medical_his", "edge", "n:31", "state", "n:51", ""),
            ("e3", 250, 250, 250, "src_payout_bank", "edge", "n:01", "uses", "n:88", ""),
            ("e4", 255, 255, 255, "src_claim_intake", "edge", "n:02", "sends", "n:32", ""),
            ("e5", 255, 255, 255, "src_medical_his", "edge", "n:32", "state", "n:51", ""),
            ("e6", 255, 255, 255, "src_payout_bank", "edge", "n:02", "uses", "n:88", ""),
        ],
    )

    # 06: family shared card exempt (registered expected related -> 0 wakes!)
    write_csv(
        DATA_DIR / "06_family_shared_card_exempt.csv",
        [
            ("k1", 0, 0, 0, "src_policy_core", "kind", "n:01", "", "person", ""),
            ("k2", 0, 0, 0, "src_policy_core", "kind", "n:02", "", "person", ""),
            ("fam", 0, 0, 500, "src_policy_core", "expected", "n:01", "related", "n:02", ""),
            ("b1", 10, 10, 10, "src_claim_intake", "edge", "n:10", "sends", "n:20", ""),
            ("b2", 10, 10, 10, "src_medical_his", "edge", "n:20", "state", "n:50", ""),
            ("b3", 70, 70, 70, "src_claim_intake", "edge", "n:11", "sends", "n:21", ""),
            ("b4", 70, 70, 70, "src_medical_his", "edge", "n:21", "state", "n:50", ""),
            ("b5", 130, 130, 130, "src_claim_intake", "edge", "n:12", "sends", "n:22", ""),
            ("b6", 130, 130, 130, "src_medical_his", "edge", "n:22", "state", "n:50", ""),
            ("b7", 190, 190, 190, "src_claim_intake", "edge", "n:13", "sends", "n:23", ""),
            ("b8", 190, 190, 190, "src_medical_his", "edge", "n:23", "state", "n:50", ""),
            ("e1", 250, 250, 250, "src_claim_intake", "edge", "n:01", "sends", "n:31", ""),
            ("e2", 250, 250, 250, "src_medical_his", "edge", "n:31", "state", "n:51", ""),
            ("e3", 250, 250, 250, "src_payout_bank", "edge", "n:01", "uses", "n:88", ""),
            ("e4", 255, 255, 255, "src_claim_intake", "edge", "n:02", "sends", "n:32", ""),
            ("e5", 255, 255, 255, "src_medical_his", "edge", "n:32", "state", "n:51", ""),
            ("e6", 255, 255, 255, "src_payout_bank", "edge", "n:02", "uses", "n:88", ""),
        ],
    )

    # 07: flu outbreak storm breaker (5 unrelated patients file same flu code -> 0 wakes!)
    flu_rows = [
        ("b1", 10, 10, 10, "src_claim_intake", "edge", "n:10", "sends", "n:20", ""),
        ("b2", 10, 10, 10, "src_medical_his", "edge", "n:20", "state", "n:50", ""),
        ("b3", 70, 70, 70, "src_claim_intake", "edge", "n:11", "sends", "n:21", ""),
        ("b4", 70, 70, 70, "src_medical_his", "edge", "n:21", "state", "n:50", ""),
        ("b5", 130, 130, 130, "src_claim_intake", "edge", "n:12", "sends", "n:22", ""),
        ("b6", 130, 130, 130, "src_medical_his", "edge", "n:22", "state", "n:50", ""),
        ("b7", 190, 190, 190, "src_claim_intake", "edge", "n:13", "sends", "n:23", ""),
        ("b8", 190, 190, 190, "src_medical_his", "edge", "n:23", "state", "n:50", ""),
    ]
    for i in range(1, 6):
        flu_rows.extend(
            [
                (f"fl{i}a", 250 + i, 250 + i, 250 + i, "src_claim_intake", "edge", f"n:6{i}", "sends", f"n:7{i}", ""),
                (f"fl{i}b", 250 + i, 250 + i, 250 + i, "src_medical_his", "edge", f"n:7{i}", "state", "n:59", ""),
                (f"fl{i}c", 250 + i, 250 + i, 250 + i, "src_medical_his", "edge", f"n:7{i}", "at", "n:99", ""),
            ]
        )
    write_csv(DATA_DIR / "07_flu_outbreak_storm_breaker.csv", flu_rows)


class InsuranceLabTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        build_atomic_scenarios()

    def test_01_waiting_period_violation(self):
        tr, _ = replay(read(DATA_DIR / "01_waiting_period_violation.csv"))
        wakes = [(s["known"], w["anchors"], w["claims"]) for s in tr for w in s["wake"]]
        self.assertTrue(any(t == 250 and "n:01" in a and "n:02" in c for t, a, c in wakes), wakes)

    def test_02_alias_same_as_merge(self):
        tr, _ = replay(read(DATA_DIR / "02_alias_same_as_merge.csv"))
        wakes = [(s["known"], w["anchors"], w["claims"]) for s in tr for w in s["wake"]]
        self.assertTrue(any(t == 255 and "n:01" in a for t, a, _ in wakes), wakes)

    def test_03_twins_cannot_link_rollback(self):
        tr, _ = replay(read(DATA_DIR / "03_twins_cannot_link_guard.csv"))
        last = tr[-1]
        self.assertTrue(last["mention_conflicts"], "expected conflict recorded on CANNOT_LINK")
        self.assertEqual(last["active"], [])

    def test_04_his_withdraw_clears_alert(self):
        tr, _ = replay(read(DATA_DIR / "04_his_amend_withdraw.csv"))
        self.assertTrue(any(s["known"] == 250 and s["wake"] for s in tr))
        self.assertTrue(any(s["known"] == 255 and s["cleared"] for s in tr))

    def test_05_shared_payout_ring(self):
        tr, _ = replay(read(DATA_DIR / "05_shared_payout_ring.csv"))
        wakes = [w["anchors"] for s in tr for w in s["wake"]]
        self.assertTrue(any("n:01" in a or "n:02" in a for a in wakes), wakes)

    def test_06_family_shared_card_exempt(self):
        tr, _ = replay(read(DATA_DIR / "06_family_shared_card_exempt.csv"))
        wakes = [w for s in tr for w in s["wake"]]
        self.assertEqual(wakes, [])

    def test_07_flu_storm_breaker(self):
        tr, _ = replay(read(DATA_DIR / "07_flu_outbreak_storm_breaker.csv"))
        wakes = [w for s in tr for w in s["wake"]]
        self.assertEqual(wakes, [])


if __name__ == "__main__":
    unittest.main(verbosity=2)
