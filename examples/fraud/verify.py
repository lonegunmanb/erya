"""11-test anti-overfitting & atomic verification suite for Erya Financial Fraud Lab v2.

Generates 9 atomic payment scenarios (`data/01..09.csv`) and verifies:
  01. Supernode Jaccard immunity (25 normal buyers sharing 87.0 / 315.0 / W -> 0 wakes)
  02. 6-card burner-device ring + incremental 2nd-tx interception (no <= 4 cliff)
  03. Account takeover (ATO) device switch + rare tier/KYC mismatch -> T_auth block
  04. Roaming own-device / 3DS exempt -> 0 false declines
  05. Alias `same_as` concurrent clash -> blocked
  06. Twins `cannot_link` rollback -> 0 false declines + conflict recorded
  07. Friendly-fraud dispute `withdraw` -> instant 0-latency unlock
  08. Flash-sale 18-buyer storm breaker -> 0 false declines
  09. Copy hearsay held -> 0 false declines
  10. Strict prefix causality across all atomic streams
  11. 5-seed random node renaming invariance + zero KINDS literals in rules.mg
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
HEADER = ["id", "known", "at", "end", "source", "op", "x", "r", "y", "ref"]


def _write_csv(name: str, rows: list[tuple]) -> Path:
    DATA_DIR.mkdir(parents=True, exist_ok=True)
    p = DATA_DIR / name
    with open(p, "w", encoding="utf8", newline="") as f:
        w = csv.writer(f)
        w.writerow(HEADER)
        for row in rows:
            w.writerow(row)
    return p


def _base_background(n_accts: int = 8, include_supernodes: bool = False) -> list[tuple]:
    """4x60m baseline of normal card payments (warmth for sends/state/uses/at)."""
    rows = [
        ("k_vnorm", 0, 0, 0, "src_payment_switch", "kind", "n:vnorm", "", "value", ""),
        ("k_vhigh", 0, 0, 0, "src_payment_switch", "kind", "n:vhigh", "", "value", ""),
        ("k_c87", 0, 0, 0, "src_payment_switch", "kind", "n:c87", "", "endpoint", ""),
        ("k_z315", 0, 0, 0, "src_payment_switch", "kind", "n:z315", "", "endpoint", ""),
        ("k_pw", 0, 0, 0, "src_payment_switch", "kind", "n:pw", "", "value", ""),
        ("k_gm", 0, 0, 0, "src_payment_switch", "kind", "n:gm", "", "endpoint", ""),
    ]
    for i in range(1, n_accts + 1):
        a = f"n:b{i:02d}"
        d = f"n:bd{i:02d}"
        rows.append((f"k_b{i:02d}", 0, 0, 0, "src_payment_switch", "kind", a, "", "account", ""))
        rows.append((f"k_bd{i:02d}", 0, 0, 0, "src_device_telemetry", "kind", d, "", "device", ""))
    for w_idx, t in enumerate((10, 70, 130, 190)):
        for i in range(1, n_accts + 1):
            a = f"n:b{i:02d}"
            d = f"n:bd{i:02d}"
            tx = f"n:bt{w_idx}_{i:02d}"
            rows.append((f"k_bt{w_idx}_{i:02d}", t, t, t, "src_payment_switch", "kind", tx, "", "tx", ""))
            rows.append((f"e_s_{w_idx}_{i}", t, t, t, "src_payment_switch", "edge", a, "sends", tx, ""))
            rows.append((f"e_st_{w_idx}_{i}", t, t, t, "src_payment_switch", "edge", tx, "state", "n:vnorm", ""))
            rows.append((f"e_dv_{w_idx}_{i}", t, t, t, "src_device_telemetry", "edge", a, "uses", d, ""))
            if include_supernodes:
                rows.append((f"e_c87_{w_idx}_{i}", t, t, t, "src_payment_switch", "edge", a, "at", "n:c87", ""))
                rows.append((f"e_z315_{w_idx}_{i}", t, t, t, "src_payment_switch", "edge", a, "at", "n:z315", ""))
                rows.append((f"e_pw_{w_idx}_{i}", t, t, t, "src_payment_switch", "edge", tx, "part_of", "n:pw", ""))
                rows.append((f"e_gm_{w_idx}_{i}", t, t, t, "src_payment_switch", "edge", a, "uses", "n:gm", ""))
    return rows


def generate_atomic_datasets() -> None:
    # 01: Supernode Jaccard immunity (25 normal buyers sharing 87.0, 315.0, W, gmail)
    r01 = _base_background(n_accts=25, include_supernodes=True)
    for i in range(1, 26):
        a = f"n:b{i:02d}"
        d = f"n:bd{i:02d}"
        tx = f"n:tx01_{i:02d}"
        t = 250 + (i % 5)
        r01.extend([
            (f"k_tx01_{i:02d}", t, t, t, "src_payment_switch", "kind", tx, "", "tx", ""),
            (f"s_{i}", t, t, t, "src_payment_switch", "edge", a, "sends", tx, ""),
            (f"st_{i}", t, t, t, "src_payment_switch", "edge", tx, "state", "n:vnorm", ""),
            (f"c87_{i}", t, t, t, "src_payment_switch", "edge", a, "at", "n:c87", ""),
            (f"z315_{i}", t, t, t, "src_payment_switch", "edge", a, "at", "n:z315", ""),
            (f"pw_{i}", t, t, t, "src_payment_switch", "edge", tx, "part_of", "n:pw", ""),
            (f"gm_{i}", t, t, t, "src_payment_switch", "edge", a, "uses", "n:gm", ""),
            (f"dv_{i}", t, t, t, "src_device_telemetry", "edge", a, "uses", d, ""),
        ])
    r01.sort(key=lambda x: x[1])
    _write_csv("01_supernode_jaccard_immunity.csv", r01)

    # 02: 6-card burner-device ring + incremental 2nd tx (breaks <= 4 cliff)
    r02 = _base_background(n_accts=140, include_supernodes=False)
    r02.append(("k_burner", 0, 0, 0, "src_device_telemetry", "kind", "n:burner", "", "device", ""))
    for m in range(1, 7):
        a = f"n:r{m}"
        tx = f"n:rtx{m}"
        t = 250 + m
        r02.extend([
            (f"k_r{m}", 0, 0, 0, "src_payment_switch", "kind", a, "", "account", ""),
            (f"k_rtx{m}", t, t, t, "src_payment_switch", "kind", tx, "", "tx", ""),
            (f"rs_{m}", t, t, t, "src_payment_switch", "edge", a, "sends", tx, ""),
            (f"rst_{m}", t, t, t, "src_payment_switch", "edge", tx, "state", "n:vhigh", ""),
            (f"rdv_{m}", t, t, t, "src_device_telemetry", "edge", a, "uses", "n:burner", ""),
            (f"rdep_{m}", t, t, t, "src_device_telemetry", "edge", tx, "depends_on", "n:burner", ""),
        ])
    # Follow-up 2nd tx from already-active n:r1 at t=270
    r02.extend([
        ("k_rtx99", 270, 270, 270, "src_payment_switch", "kind", "n:rtx99", "", "tx", ""),
        ("rs_99", 270, 270, 270, "src_payment_switch", "edge", "n:r1", "sends", "n:rtx99", ""),
        ("rst_99", 270, 270, 270, "src_payment_switch", "edge", "n:rtx99", "state", "n:vhigh", ""),
        ("rdv_99", 270, 270, 270, "src_device_telemetry", "edge", "n:r1", "uses", "n:burner", ""),
    ])
    r02.sort(key=lambda x: x[1])
    _write_csv("02_burner_device_6card_ring.csv", r02)

    # 03: ATO device switch + rare high tier + KYC mismatch -> T_auth block
    r03 = _base_background(n_accts=10)
    r03.extend([
        ("k_kyc_bad", 0, 0, 0, "src_account_kyc", "kind", "n:kyc_bad", "", "value", ""),
        ("k_ato_dev", 250, 250, 250, "src_device_telemetry", "kind", "n:ato_dev", "", "device", ""),
        ("k_ato_tx", 250, 250, 250, "src_payment_switch", "kind", "n:ato_tx", "", "tx", ""),
        ("ato_s", 250, 250, 250, "src_payment_switch", "edge", "n:b01", "sends", "n:ato_tx", ""),
        ("ato_st", 250, 250, 250, "src_payment_switch", "edge", "n:ato_tx", "state", "n:vhigh", ""),
        ("ato_kyc", 250, 250, 250, "src_account_kyc", "edge", "n:ato_tx", "state", "n:kyc_bad", ""),
        ("ato_dv", 250, 250, 250, "src_device_telemetry", "edge", "n:b01", "uses", "n:ato_dev", ""),
    ])
    r03.sort(key=lambda x: x[1])
    _write_csv("03_ato_device_kyc_block.csv", r03)

    # 04: Roaming customer using own historical phone (expected 3DS region) -> 0 false declines
    r04 = _base_background(n_accts=10)
    r04.extend([
        ("k_foreign", 0, 0, 0, "src_payment_switch", "kind", "n:foreign", "", "endpoint", ""),
        ("exp_roam", 240, 240, 300, "src_clearing_settlement", "expected", "n:b01", "at", "n:foreign", ""),
        ("k_rtx", 250, 250, 250, "src_payment_switch", "kind", "n:rtx", "", "tx", ""),
        ("roam_s", 250, 250, 250, "src_payment_switch", "edge", "n:b01", "sends", "n:rtx", ""),
        ("roam_st", 250, 250, 250, "src_payment_switch", "edge", "n:rtx", "state", "n:vhigh", ""),
        ("roam_at", 250, 250, 250, "src_payment_switch", "edge", "n:b01", "at", "n:foreign", ""),
        ("roam_dv", 250, 250, 250, "src_device_telemetry", "edge", "n:b01", "uses", "n:bd01", ""),
    ])
    r04.sort(key=lambda x: x[1])
    _write_csv("04_roaming_own_device_exempt.csv", r04)

    # 05: Alias `same_as` concurrent physical clash -> blocked
    r05 = _base_background(n_accts=8)
    r05.extend([
        ("fn_at", 0, 0, 0, "src_payment_switch", "functional", "", "at", "", ""),
        ("k_ny", 0, 0, 0, "src_payment_switch", "kind", "n:ny", "", "endpoint", ""),
        ("k_la", 0, 0, 0, "src_payment_switch", "kind", "n:la", "", "endpoint", ""),
        ("dif_nl", 0, 0, 0, "src_payment_switch", "different", "n:ny", "", "n:la", ""),
        ("k_a2", 0, 0, 0, "src_payment_switch", "kind", "n:a2", "", "account", ""),
        ("k_d2", 0, 0, 0, "src_device_telemetry", "kind", "n:d2_unk", "", "device", ""),
        ("k_tx1", 250, 250, 250, "src_payment_switch", "kind", "n:tx1", "", "tx", ""),
        ("k_tx2", 252, 252, 252, "src_payment_switch", "kind", "n:tx2", "", "tx", ""),
        ("s1", 250, 250, 250, "src_payment_switch", "edge", "n:b01", "sends", "n:tx1", ""),
        ("at1", 250, 245, 250, "src_payment_switch", "edge", "n:b01", "at", "n:ny", ""),
        ("s2", 252, 252, 252, "src_payment_switch", "edge", "n:a2", "sends", "n:tx2", ""),
        ("at2", 252, 248, 252, "src_payment_switch", "edge", "n:a2", "at", "n:la", ""),
        ("dv2", 252, 252, 252, "src_device_telemetry", "edge", "n:a2", "uses", "n:d2_unk", ""),
        ("merge_a", 255, 255, 255, "src_account_kyc", "same_as", "n:b01", "", "n:a2", ""),
    ])
    r05.sort(key=lambda x: x[1])
    _write_csv("05_alias_same_as_clash.csv", r05)

    # 06: Twins `cannot_link` rollback -> 0 false declines + conflict recorded
    r06 = [
        ("fn_at", 0, 0, 0, "src_payment_switch", "functional", "", "at", "", ""),
        ("k_ny", 0, 0, 0, "src_payment_switch", "kind", "n:ny", "", "endpoint", ""),
        ("k_la", 0, 0, 0, "src_payment_switch", "kind", "n:la", "", "endpoint", ""),
        ("dif_nl", 0, 0, 0, "src_payment_switch", "different", "n:ny", "", "n:la", ""),
        ("k_t1", 0, 0, 0, "src_payment_switch", "kind", "n:t1", "", "account", ""),
        ("k_t2", 0, 0, 0, "src_payment_switch", "kind", "n:t2", "", "account", ""),
        ("at1", 250, 245, 250, "src_payment_switch", "edge", "n:t1", "at", "n:ny", ""),
        ("at2", 250, 245, 250, "src_payment_switch", "edge", "n:t2", "at", "n:la", ""),
        ("bad_m", 255, 255, 255, "src_device_telemetry", "same_as", "n:t1", "", "n:t2", ""),
        ("fix_cl", 258, 258, 258, "src_account_kyc", "cannot_link", "n:t1", "", "n:t2", ""),
    ]
    _write_csv("06_twins_cannot_link_rollback.csv", r06)

    # 07: Friendly-fraud dispute `withdraw` -> instant 0-latency unlock
    r07 = _base_background(n_accts=8)
    r07.extend([
        ("k_ftx", 250, 250, 250, "src_payment_switch", "kind", "n:ftx", "", "tx", ""),
        ("k_fdev", 250, 250, 250, "src_device_telemetry", "kind", "n:fdev_new", "", "device", ""),
        ("forb_f", 240, 240, 280, "src_clearing_settlement", "forbidden", "n:b01", "sends", "n:ftx", ""),
        ("fs1", 250, 250, 250, "src_payment_switch", "edge", "n:b01", "sends", "n:ftx", ""),
        ("fdev1", 250, 250, 250, "src_device_telemetry", "edge", "n:b01", "uses", "n:fdev_new", ""),
        ("w_forb", 255, 255, 255, "src_clearing_settlement", "withdraw", "", "", "", "forb_f"),
    ])
    r07.sort(key=lambda x: x[1])
    _write_csv("07_dispute_withdraw_unlock.csv", r07)

    # 08: Flash-sale 18-buyer storm breaker -> 0 false declines
    r08 = _base_background(n_accts=8)
    r08.append(("k_flash", 0, 0, 0, "src_payment_switch", "kind", "n:flash_val", "", "value", ""))
    for i in range(1, 19):
        a = f"n:f{i:02d}"
        tx = f"n:ftx{i:02d}"
        t = 250 + (i % 6)
        r08.extend([
            (f"k_f{i:02d}", 0, 0, 0, "src_payment_switch", "kind", a, "", "account", ""),
            (f"k_ftx{i:02d}", t, t, t, "src_payment_switch", "kind", tx, "", "tx", ""),
            (f"fs_{i}", t, t, t, "src_payment_switch", "edge", a, "sends", tx, ""),
            (f"fst_{i}", t, t, t, "src_payment_switch", "edge", tx, "state", "n:flash_val", ""),
        ])
    r08.sort(key=lambda x: x[1])
    _write_csv("08_flash_sale_storm_breaker.csv", r08)

    # 09: Copy hearsay held -> 0 false declines
    r09 = _base_background(n_accts=8)
    r09.extend([
        ("k_htx", 250, 250, 250, "src_payment_switch", "kind", "n:htx", "", "tx", ""),
        ("hs1", 250, 250, 250, "src_payment_switch", "edge", "n:b01", "sends", "n:htx", ""),
        ("hst1", 250, 250, 250, "src_payment_switch", "edge", "n:htx", "state", "n:vhigh", ""),
        ("cp1", 252, 250, 250, "src_clearing_settlement", "copy", "", "", "", "hst1"),
    ])
    r09.sort(key=lambda x: x[1])
    _write_csv("09_copy_hearsay_held.csv", r09)


class FraudLabV2Tests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        generate_atomic_datasets()

    def _run(self, fname: str):
        tr, _ = replay(read(DATA_DIR / fname))
        return tr

    def test_01_supernode_jaccard_immunity(self):
        tr = self._run("01_supernode_jaccard_immunity.csv")
        wakes = [w for s in tr for w in s["wake"]]
        self.assertEqual(wakes, [], f"Supernodes 87.0/315.0/W caused false wakes: {wakes}")

    def test_02_burner_device_multi_card_ring(self):
        tr = self._run("02_burner_device_6card_ring.csv")
        alerted_accts = {a for s in tr for w in s["wake"] for a in w["accounts"]}
        alerted_txs = {tx for s in tr for w in s["wake"] for tx in w["txs"]}
        self.assertEqual(alerted_accts, {f"n:r{m}" for m in range(1, 7)})
        self.assertIn("n:rtx99", alerted_txs, "Incremental 2nd tx from active bad account must be blocked")

    def test_03_ato_device_and_recipient_hijack(self):
        tr = self._run("03_ato_device_kyc_block.csv")
        wakes_250 = [w for s in tr if s["known"] == 250 for w in s["wake"]]
        self.assertTrue(any("n:ato_tx" in w["txs"] for w in wakes_250), wakes_250)

    def test_04_roaming_own_device_exempt(self):
        tr = self._run("04_roaming_own_device_exempt.csv")
        wakes = [w for s in tr for w in s["wake"]]
        self.assertEqual(wakes, [], f"Roaming own device caused false decline: {wakes}")

    def test_05_alias_same_as_clash(self):
        tr = self._run("05_alias_same_as_clash.csv")
        alerted_txs = {tx for s in tr for w in s["wake"] for tx in w["txs"]}
        self.assertIn("n:tx2", alerted_txs)

    def test_06_twins_cannot_link_rollback(self):
        tr = self._run("06_twins_cannot_link_rollback.csv")
        wakes = [w for s in tr for w in s["wake"]]
        self.assertEqual(wakes, [])
        self.assertTrue(any(s["mention_conflicts"] for s in tr))

    def test_07_dispute_withdraw_instant_unlock(self):
        tr = self._run("07_dispute_withdraw_unlock.csv")
        at_250 = [s for s in tr if s["known"] == 250][0]
        at_255 = [s for s in tr if s["known"] == 255][0]
        self.assertTrue(at_250["wake"], "Expected violation wake at t=250")
        self.assertEqual(at_255["active"], [], "Expected instant 0-latency clear after withdraw at t=255")

    def test_08_flash_sale_storm_breaker(self):
        tr = self._run("08_flash_sale_storm_breaker.csv")
        wakes = [w for s in tr for w in s["wake"]]
        self.assertEqual(wakes, [], f"Flash sale triggered false wakes: {wakes}")

    def test_09_copy_hearsay_held(self):
        tr = self._run("09_copy_hearsay_held.csv")
        wakes = [w for s in tr for w in s["wake"]]
        self.assertEqual(wakes, [])

    def test_10_prefix_causality(self):
        for csv_path in sorted(DATA_DIR.glob("*.csv")):
            rows = read(csv_path)
            full_tr, _ = replay(rows)
            ks = [s["known"] for s in full_tr]
            for cut in (ks[len(ks) // 2], ks[-1]):
                pref_rows = [r for r in rows if r["k"] <= cut]
                pref_tr, _ = replay(pref_rows)
                self.assertEqual(
                    [(s["known"], [(w["anchors"], w["txs"]) for w in s["wake"]]) for s in pref_tr],
                    [(s["known"], [(w["anchors"], w["txs"]) for w in s["wake"]]) for s in full_tr if s["known"] <= cut],
                    f"Prefix causality violated in {csv_path.name} at t={cut}",
                )

    def test_11_renaming_invariance_and_no_kind_literals(self):
        rules_text = (ROOT / "rules.mg").read_text(encoding="utf8")
        for kind_word in KINDS:
            self.assertNotIn(f'"{kind_word}"', rules_text, f"Found forbidden kind literal {kind_word!r} in rules.mg")

        # 5-seed random bijective node renaming on 02 and 05
        for fname in ("02_burner_device_6card_ring.csv", "05_alias_same_as_clash.csv"):
            orig_rows = read(DATA_DIR / fname)
            orig_tr, _ = replay(orig_rows)
            orig_sig = sorted(
                (s["known"], len(w["txs"]), len(w["accounts"]))
                for s in orig_tr
                for w in s["wake"]
            )
            nodes = sorted(
                {v for r in orig_rows for v in (r["x"], r["y"]) if re.fullmatch(r"n:[A-Za-z0-9_-]+", v)}
            )
            for seed in range(5):
                rng = random.Random(1000 + seed)
                perm = [f"n:p{seed}_{i:04d}" for i in range(len(nodes))]
                rng.shuffle(perm)
                mp = dict(zip(nodes, perm))
                inv = {v: k for k, v in mp.items()}
                new_rows = []
                for r in orig_rows:
                    nr = dict(r)
                    if nr["x"] in mp:
                        nr["x"] = mp[nr["x"]]
                    if nr["y"] in mp:
                        nr["y"] = mp[nr["y"]]
                    if "fact" in nr:
                        op, args = nr["fact"]
                        nr["fact"] = (op, tuple(mp.get(a, a) for a in args))
                    if "link" in nr:
                        lk, a, b = nr["link"]
                        nr["link"] = (lk, mp.get(a, a), mp.get(b, b))
                    new_rows.append(nr)
                new_tr, _ = replay(new_rows)
                new_sig = sorted(
                    (s["known"], len(w["txs"]), len(w["accounts"]))
                    for s in new_tr
                    for w in s["wake"]
                )
                self.assertEqual(new_sig, orig_sig, f"Renaming invariance failed on {fname} seed={seed}")
                orig_txs = {tx for s in orig_tr for w in s["wake"] for tx in w["txs"]}
                new_txs = {inv[tx] for s in new_tr for w in s["wake"] for tx in w["txs"]}
                self.assertEqual(new_txs, orig_txs, f"Renamed tx set mismatch on {fname} seed={seed}")


if __name__ == "__main__":
    unittest.main(verbosity=2)
