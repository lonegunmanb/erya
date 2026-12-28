"""11-test unit & anti-overfitting invariant verification suite for Insurance Lab v2.

Includes:
- 01..07 core business atomic scenarios
- 08 large 6-member ring (proves no hard cliff at 4) + incremental follow-up claim wake
- 09 copy hearsay same-source echo held
- 10 strict prefix causality (no lookahead)
- 11 random node-renaming invariance across 5 seeds + zero kind-literal check in rules.mg
"""
from __future__ import annotations

import csv
import random
import re
import unittest
from pathlib import Path

from engine import read, replay
from schema import KINDS, ROOT

DATA_DIR = ROOT / "data"


def write_csv(path: Path, rows: list[tuple]):
    path.parent.mkdir(parents=True, exist_ok=True)
    with open(path, "w", encoding="utf8", newline="") as f:
        w = csv.writer(f)
        w.writerow("id known at end source op x r y ref".split())
        for r in rows:
            w.writerow(r)


def build_atomic_scenarios():
    # 01: waiting period violation (forbidden) + independent HIS rare encounter
    write_csv(
        DATA_DIR / "01_waiting_period_violation.csv",
        [
            ("k1", 0, 0, 0, "src_policy_core", "kind", "n:01", "", "person", ""),
            ("k2", 0, 0, 0, "src_policy_core", "kind", "n:02", "", "claim", ""),
            ("k3", 0, 0, 0, "src_policy_core", "kind", "n:03", "", "value", ""),
            ("k4", 0, 0, 0, "src_policy_core", "kind", "n:04", "", "value", ""),
            ("b1", 10, 10, 10, "src_medical_his", "edge", "n:10", "uses", "n:20", ""),
            ("b2", 10, 10, 10, "src_medical_his", "edge", "n:20", "state", "n:03", ""),
            ("b3", 70, 70, 70, "src_medical_his", "edge", "n:11", "uses", "n:21", ""),
            ("b4", 70, 70, 70, "src_medical_his", "edge", "n:21", "state", "n:03", ""),
            ("b5", 130, 130, 130, "src_medical_his", "edge", "n:12", "uses", "n:22", ""),
            ("b6", 130, 130, 130, "src_medical_his", "edge", "n:22", "state", "n:03", ""),
            ("b7", 190, 190, 190, "src_medical_his", "edge", "n:13", "uses", "n:23", ""),
            ("b8", 190, 190, 190, "src_medical_his", "edge", "n:23", "state", "n:03", ""),
            ("f1", 240, 240, 300, "src_policy_core", "forbidden", "n:01", "sends", "n:02", ""),
            ("e1", 250, 250, 250, "src_claim_intake", "edge", "n:01", "sends", "n:02", ""),
            ("e2", 250, 250, 250, "src_medical_his", "edge", "n:01", "uses", "n:05", ""),
            ("e3", 250, 250, 250, "src_medical_his", "edge", "n:05", "state", "n:04", ""),
        ],
    )

    # 02: same_as alias merge catches duplicate functional claim clash
    write_csv(
        DATA_DIR / "02_alias_same_as_merge.csv",
        [
            ("k1", 0, 0, 0, "src_policy_core", "kind", "n:01", "", "person", ""),
            ("k2", 0, 0, 0, "src_policy_core", "kind", "n:09", "", "person", ""),
            ("k3", 0, 0, 0, "src_policy_core", "kind", "n:10", "", "claim", ""),
            ("k4", 0, 0, 0, "src_policy_core", "kind", "n:11", "", "claim", ""),
            ("fn", 0, 0, 0, "src_policy_core", "functional", "", "sends", "", ""),
            ("df", 0, 0, 0, "src_policy_core", "different", "n:10", "", "n:11", ""),
            ("b1", 10, 10, 10, "src_medical_his", "edge", "n:20", "uses", "n:30", ""),
            ("b2", 10, 10, 10, "src_medical_his", "edge", "n:30", "state", "n:50", ""),
            ("b3", 70, 70, 70, "src_medical_his", "edge", "n:21", "uses", "n:31", ""),
            ("b4", 70, 70, 70, "src_medical_his", "edge", "n:31", "state", "n:50", ""),
            ("b5", 130, 130, 130, "src_medical_his", "edge", "n:22", "uses", "n:32", ""),
            ("b6", 130, 130, 130, "src_medical_his", "edge", "n:32", "state", "n:50", ""),
            ("b7", 190, 190, 190, "src_medical_his", "edge", "n:23", "uses", "n:33", ""),
            ("b8", 190, 190, 190, "src_medical_his", "edge", "n:33", "state", "n:50", ""),
            ("e1", 250, 250, 250, "src_claim_intake", "edge", "n:01", "sends", "n:10", ""),
            ("e2", 250, 250, 250, "src_claim_intake", "edge", "n:09", "sends", "n:11", ""),
            ("e3", 252, 252, 252, "src_medical_his", "edge", "n:01", "uses", "n:15", ""),
            ("e4", 252, 252, 252, "src_medical_his", "edge", "n:15", "state", "n:51", ""),
            ("lk", 255, 255, 255, "src_external_bureau", "same_as", "n:01", "", "n:09", ""),
        ],
    )

    # 03: twins cannot_link rollback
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

    # 04: hospital HIS withdraw clears alert immediately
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
            ("w1", 255, 255, 255, "src_medical_his", "withdraw", "", "", "", "e3"),
        ],
    )

    # 05: shared private payout card ring
    write_csv(
        DATA_DIR / "05_shared_payout_ring.csv",
        [
            ("k1", 0, 0, 0, "src_policy_core", "kind", "n:01", "", "person", ""),
            ("k2", 0, 0, 0, "src_policy_core", "kind", "n:02", "", "person", ""),
            ("k3", 0, 0, 0, "src_policy_core", "kind", "n:31", "", "claim", ""),
            ("k4", 0, 0, 0, "src_policy_core", "kind", "n:32", "", "claim", ""),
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

    # 06: family shared card exempt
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

    # 07: flu outbreak storm breaker (8 unrelated patients -> 0 wakes)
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
    for i in range(1, 9):
        flu_rows.extend(
            [
                (f"fl{i}a", 250 + i, 250 + i, 250 + i, "src_claim_intake", "edge", f"n:6{i}", "sends", f"n:7{i}", ""),
                (f"fl{i}b", 250 + i, 250 + i, 250 + i, "src_medical_his", "edge", f"n:7{i}", "state", "n:59", ""),
                (f"fl{i}c", 250 + i, 250 + i, 250 + i, "src_medical_his", "edge", f"n:7{i}", "at", "n:99", ""),
            ]
        )
    write_csv(DATA_DIR / "07_flu_outbreak_storm_breaker.csv", flu_rows)

    # 08: 6-member fraud ring (breaks old <=4 cliff!) + follow-up claim incremental wake
    ring6 = []
    # Create 130 normal baseline actors so K_group = max(5, min(12, int(0.05 * 130))) = 6
    for idx in range(1, 131):
        t_b = 5 + (idx % 4) * 60
        ring6.append((f"bg{idx}a", t_b, t_b, t_b, "src_claim_intake", "edge", f"n:b{idx}", "sends", f"n:bc{idx}", ""))
        ring6.append((f"bg{idx}b", t_b, t_b, t_b, "src_medical_his", "edge", f"n:bc{idx}", "state", "n:50", ""))
    ring6.sort(key=lambda r: r[1])
    for m in range(1, 7):
        ring6.append((f"rk{m}", 0, 0, 0, "src_policy_core", "kind", f"n:r{m}", "", "person", ""))
        ring6.append((f"rck{m}", 0, 0, 0, "src_policy_core", "kind", f"n:rc{m}", "", "claim", ""))
    ring6.append(("rck_extra", 0, 0, 0, "src_policy_core", "kind", "n:rc99", "", "claim", ""))
    ring6.sort(key=lambda r: r[1])
    for m in range(1, 7):
        t_m = 250 + m
        ring6.extend(
            [
                (f"r{m}s", t_m, t_m, t_m, "src_claim_intake", "edge", f"n:r{m}", "sends", f"n:rc{m}", ""),
                (f"r{m}d", t_m, t_m, t_m, "src_medical_his", "edge", f"n:rc{m}", "state", "n:51", ""),
                (f"r{m}p", t_m, t_m, t_m, "src_payout_bank", "edge", f"n:r{m}", "uses", "n:88", ""),
                (f"r{m}c", t_m, t_m, t_m, "src_channel_device", "edge", f"n:r{m}", "uses", "n:89", ""),
            ]
        )
    # Already-active ring leader n:r1 submits a second claim n:rc99 at t=270 -> must trigger incremental wake!
    ring6.extend(
        [
            ("r1_ex1", 270, 270, 270, "src_claim_intake", "edge", "n:r1", "sends", "n:rc99", ""),
            ("r1_ex2", 270, 270, 270, "src_medical_his", "edge", "n:rc99", "state", "n:51", ""),
        ]
    )
    write_csv(DATA_DIR / "08_large_ring_no_cliff.csv", ring6)

    # 09: copy hearsay echo from another department must remain held (same root source)
    write_csv(
        DATA_DIR / "09_copy_hearsay_held.csv",
        [
            ("k1", 0, 0, 0, "src_policy_core", "kind", "n:01", "", "person", ""),
            ("k2", 0, 0, 0, "src_policy_core", "kind", "n:02", "", "claim", ""),
            ("b1", 10, 10, 10, "src_claim_intake", "edge", "n:10", "sends", "n:20", ""),
            ("b2", 10, 10, 10, "src_claim_intake", "edge", "n:20", "state", "n:50", ""),
            ("b3", 70, 70, 70, "src_claim_intake", "edge", "n:11", "sends", "n:21", ""),
            ("b4", 70, 70, 70, "src_claim_intake", "edge", "n:21", "state", "n:50", ""),
            ("b5", 130, 130, 130, "src_claim_intake", "edge", "n:12", "sends", "n:22", ""),
            ("b6", 130, 130, 130, "src_claim_intake", "edge", "n:22", "state", "n:50", ""),
            ("b7", 190, 190, 190, "src_claim_intake", "edge", "n:13", "sends", "n:23", ""),
            ("b8", 190, 190, 190, "src_claim_intake", "edge", "n:23", "state", "n:50", ""),
            ("f1", 240, 240, 300, "src_claim_intake", "forbidden", "n:01", "sends", "n:02", ""),
            ("e1", 250, 250, 250, "src_claim_intake", "edge", "n:01", "sends", "n:02", ""),
            ("e2", 250, 250, 250, "src_claim_intake", "edge", "n:02", "state", "n:51", ""),
            ("cp", 252, 252, 252, "src_external_bureau", "copy", "", "", "", "e2"),
        ],
    )


class InsuranceLabV2Tests(unittest.TestCase):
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
        self.assertTrue(last["mention_conflicts"])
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
        self.assertEqual([w for s in tr for w in s["wake"]], [])

    def test_07_flu_storm_breaker(self):
        tr, _ = replay(read(DATA_DIR / "07_flu_outbreak_storm_breaker.csv"))
        self.assertEqual([w for s in tr for w in s["wake"]], [])

    def test_08_large_ring_no_cliff_and_incremental_claim(self):
        tr, _ = replay(read(DATA_DIR / "08_large_ring_no_cliff.csv"))
        alerted_people = {p for s in tr for w in s["wake"] for p in w["people"]}
        alerted_claims = {c for s in tr for w in s["wake"] for c in w["claims"]}
        self.assertEqual(alerted_people, {f"n:r{m}" for m in range(1, 7)})
        self.assertIn("n:rc99", alerted_claims, "follow-up claim by active ring leader must be caught incrementally")

    def test_09_copy_hearsay_held(self):
        tr, _ = replay(read(DATA_DIR / "09_copy_hearsay_held.csv"))
        self.assertEqual([w for s in tr for w in s["wake"]], [])

    def test_10_prefix_causality(self):
        for path in sorted(DATA_DIR.glob("*.csv")):
            rows = read(path)
            full_tr, _ = replay(rows)
            # Check mid-point prefix produces byte-identical trace up to that tick
            mid_t = full_tr[len(full_tr) // 2]["known"]
            sub_rows = [r for r in rows if r["k"] <= mid_t]
            sub_tr, _ = replay(sub_rows)
            self.assertEqual(sub_tr, [s for s in full_tr if s["known"] <= mid_t], path.name)

    def test_11_renaming_invariance_and_no_kind_literals(self):
        rules_text = (ROOT / "rules.mg").read_text(encoding="utf8")
        for k in KINDS:
            self.assertNotIn(f'"{k}"', rules_text, f"kind literal {k!r} leaked into rules.mg")

        # Verify 5 random bijective renamings on alias-merge & shared-ring preserve exact wake timestamps
        for fname in ("02_alias_same_as_merge.csv", "05_shared_payout_ring.csv"):
            orig_rows = read(DATA_DIR / fname)
            orig_tr, _ = replay(orig_rows)
            orig_times = sorted(s["known"] for s in orig_tr for _ in s["wake"])
            nodes = sorted(
                {v for r in orig_rows for v in (r["x"], r["y"]) if v.startswith("n:")}
            )
            for seed in range(5):
                rng = random.Random(100 + seed)
                perm = [f"n:z{i:03d}" for i in range(len(nodes))]
                rng.shuffle(perm)
                mp = dict(zip(nodes, perm))
                tmp = DATA_DIR / f"_tmp_rename_{seed}.csv"
                try:
                    write_csv(
                        tmp,
                        [
                            (
                                r["id"], r["known"], r["at"], r["end"], r["source"], r["op"],
                                mp.get(r["x"], r["x"]), r["r"], mp.get(r["y"], r["y"]), r["ref"],
                            )
                            for r in orig_rows
                        ],
                    )
                    ren_tr, _ = replay(read(tmp))
                    ren_times = sorted(s["known"] for s in ren_tr for _ in s["wake"])
                    self.assertEqual(ren_times, orig_times, (fname, seed))
                finally:
                    tmp.unlink(missing_ok=True)


if __name__ == "__main__":
    unittest.main(verbosity=2)
