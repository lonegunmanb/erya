"""11-invariant verification & real erya Go-kernel parity gate for examples/sec."""
from __future__ import annotations

import csv
import hashlib
import re
import tempfile
import unittest
from pathlib import Path

from engine import read, replay
from lab import native
from schema import KINDS, ROOT, RULES, RULES_V3, RULES_V4

REPO_ROOT = ROOT.parent.parent


def _mk_row(idx: int, k: int, source: str, op: str, x: str = "", r: str = "", y: str = "", ref: str = "", a=None, b=None):
    return {
        "id": f"s{idx:05d}",
        "known": str(k),
        "at": str(k if a is None else a),
        "end": str(k if b is None else b),
        "source": source,
        "op": op,
        "x": x,
        "r": r,
        "y": y,
        "ref": ref,
    }


def _load(rows: list[dict]) -> list[dict]:
    ordered = sorted(enumerate(rows), key=lambda item: (int(item[1]["known"]), item[0]))
    with tempfile.TemporaryDirectory() as tmp:
        p = Path(tmp) / "test.csv"
        with open(p, "w", encoding="utf8", newline="") as f:
            w = csv.DictWriter(f, fieldnames="id known at end source op x r y ref".split())
            w.writeheader()
            w.writerows(r for _, r in ordered)
        return read(p)


def _seed_market_baseline(rows: list[dict], idx: int, n_issuers: int = 30) -> int:
    """Seed 4x60 baseline windows with routine filings & a mega index-fund supernode."""
    mega = "n:mega_fund"
    v_routine = "n:val_routine"
    rows.append(_mk_row(idx, 0, "src_blockholder_13d_13f", "kind", mega, "", "institution")); idx += 1
    rows.append(_mk_row(idx, 0, "src_section16_insider", "kind", v_routine, "", "value")); idx += 1
    for i in range(1, n_issuers + 1):
        iss = f"n:iss_{i:02d}"
        off = f"n:off_{i:02d}"
        rows.append(_mk_row(idx, 0, "src_corporate_8k_nt", "kind", iss, "", "issuer")); idx += 1
        rows.append(_mk_row(idx, 0, "src_section16_insider", "kind", off, "", "insider")); idx += 1
        rows.append(_mk_row(idx, 0, "src_section16_insider", "edge", off, "part_of", iss)); idx += 1
        rows.append(_mk_row(idx, 0, "src_blockholder_13d_13f", "edge", iss, "uses", mega)); idx += 1

    # 4 baseline windows (t=10, 70, 130, 190) of routine filings
    for w_idx, t in enumerate((10, 70, 130, 190)):
        for i in range(1, n_issuers + 1):
            iss = f"n:iss_{i:02d}"
            off = f"n:off_{i:02d}"
            doc = f"n:doc_b_{w_idx}_{i:02d}"
            rows.append(_mk_row(idx, t, "src_section16_insider", "kind", doc, "", "filing")); idx += 1
            rows.append(_mk_row(idx, t, "src_section16_insider", "edge", off, "sends", doc)); idx += 1
            rows.append(_mk_row(idx, t, "src_section16_insider", "edge", doc, "at", iss)); idx += 1
            rows.append(_mk_row(idx, t, "src_section16_insider", "edge", doc, "state", v_routine)); idx += 1
            cdoc = f"n:cdoc_b_{w_idx}_{i:02d}"
            rows.append(_mk_row(idx, t, "src_corporate_8k_nt", "kind", cdoc, "", "filing")); idx += 1
            rows.append(_mk_row(idx, t, "src_corporate_8k_nt", "edge", iss, "sends", cdoc)); idx += 1
            rows.append(_mk_row(idx, t, "src_corporate_8k_nt", "edge", cdoc, "at", iss)); idx += 1
            rows.append(_mk_row(idx, t, "src_corporate_8k_nt", "edge", cdoc, "state", v_routine)); idx += 1
    return idx


class SecLabTests(unittest.TestCase):
    def test_01_index_fund_supernode_immunity(self):
        rows = []
        idx = _seed_market_baseline(rows, 1, n_issuers=30)
        # At t=260, all 30 healthy issuers rebalance with the mega index fund
        for i in range(1, 31):
            iss = f"n:iss_{i:02d}"
            fdoc = f"n:f13_{i:02d}"
            rows.append(_mk_row(idx, 260, "src_blockholder_13d_13f", "kind", fdoc, "", "filing")); idx += 1
            rows.append(_mk_row(idx, 260, "src_blockholder_13d_13f", "edge", "n:mega_fund", "sends", fdoc)); idx += 1
            rows.append(_mk_row(idx, 260, "src_blockholder_13d_13f", "edge", fdoc, "at", iss)); idx += 1
        tr, _ = replay(_load(rows), w=60, w_sal=180, use_v3=True)
        wakes = [wk for s in tr if s["known"] >= 240 for wk in s["wake"]]
        self.assertEqual(wakes, [])

    def test_02_10b5_1_and_tax_withholding_exempt(self):
        rows = []
        idx = _seed_market_baseline(rows, 1, n_issuers=20)
        # 8 officers at iss_01 file routine tax-withholding / 10b5-1 sales (expected)
        for j in range(1, 9):
            off = f"n:rsu_off_{j}"
            doc = f"n:rsu_doc_{j}"
            rows.append(_mk_row(idx, 240, "src_section16_insider", "kind", off, "", "insider")); idx += 1
            rows.append(_mk_row(idx, 240, "src_section16_insider", "expected", off, "sends", "n:iss_01", a=240, b=360)); idx += 1
            rows.append(_mk_row(idx, 260, "src_section16_insider", "kind", doc, "", "filing")); idx += 1
            rows.append(_mk_row(idx, 260, "src_section16_insider", "edge", off, "sends", doc)); idx += 1
            rows.append(_mk_row(idx, 260, "src_section16_insider", "edge", doc, "at", "n:iss_01")); idx += 1
            rows.append(_mk_row(idx, 260, "src_section16_insider", "edge", doc, "state", "n:val_routine")); idx += 1
        tr, _ = replay(_load(rows), w=60, w_sal=180, use_v3=True)
        wakes = [wk for s in tr if s["known"] >= 240 for wk in s["wake"]]
        self.assertEqual(wakes, [])

    def test_03_pre_restatement_insider_plus_auditor_exit(self):
        rows = []
        idx = _seed_market_baseline(rows, 1, n_issuers=25)
        v_sale = "n:val_extreme_sale"
        v_audit = "n:val_auditor_exit"
        rows.append(_mk_row(idx, 250, "src_section16_insider", "kind", v_sale, "", "value")); idx += 1
        rows.append(_mk_row(idx, 250, "src_corporate_8k_nt", "kind", v_audit, "", "value")); idx += 1
        # Cross-source precursor on iss_01: insider extreme sale + corporate auditor exit
        doc1 = "n:doc_sale_1"
        rows.append(_mk_row(idx, 250, "src_section16_insider", "kind", doc1, "", "filing")); idx += 1
        rows.append(_mk_row(idx, 250, "src_section16_insider", "edge", "n:iss_01", "sends", doc1)); idx += 1
        rows.append(_mk_row(idx, 250, "src_section16_insider", "edge", doc1, "at", "n:iss_01")); idx += 1
        rows.append(_mk_row(idx, 250, "src_section16_insider", "edge", doc1, "state", v_sale)); idx += 1
        doc2 = "n:doc_8k_401"
        rows.append(_mk_row(idx, 260, "src_corporate_8k_nt", "kind", doc2, "", "filing")); idx += 1
        rows.append(_mk_row(idx, 260, "src_corporate_8k_nt", "edge", "n:iss_01", "sends", doc2)); idx += 1
        rows.append(_mk_row(idx, 260, "src_corporate_8k_nt", "edge", doc2, "at", "n:iss_01")); idx += 1
        rows.append(_mk_row(idx, 260, "src_corporate_8k_nt", "edge", doc2, "state", v_audit)); idx += 1
        tr, pkt = replay(_load(rows), w=60, w_sal=180, use_v3=True)
        woken = {i for s in tr if s["known"] >= 240 for wk in s["wake"] for i in wk["issuers"]}
        self.assertIn("n:iss_01", woken)
        # Verify 100% parity with real erya Go kernel!
        native(REPO_ROOT, pkt)

    def test_04_interlocking_director_shell_contagion(self):
        rows = []
        idx = _seed_market_baseline(rows, 1, n_issuers=25)
        priv_hub = "n:priv_advisor"
        v_rare = "n:val_nt_delay"
        rows.append(_mk_row(idx, 250, "src_filer_audit_xbrl", "kind", priv_hub, "", "hub")); idx += 1
        rows.append(_mk_row(idx, 250, "src_corporate_8k_nt", "kind", v_rare, "", "value")); idx += 1
        # Two unrelated issuers share a private hub + each files a rare NT delay from an orthogonal source
        for iss, doc_name in (("n:iss_02", "n:nt_02"), ("n:iss_03", "n:nt_03")):
            rows.append(_mk_row(idx, 255, "src_filer_audit_xbrl", "edge", iss, "uses", priv_hub)); idx += 1
            rows.append(_mk_row(idx, 260, "src_corporate_8k_nt", "kind", doc_name, "", "filing")); idx += 1
            rows.append(_mk_row(idx, 260, "src_corporate_8k_nt", "edge", iss, "sends", doc_name)); idx += 1
            rows.append(_mk_row(idx, 260, "src_corporate_8k_nt", "edge", doc_name, "at", iss)); idx += 1
            rows.append(_mk_row(idx, 260, "src_corporate_8k_nt", "edge", doc_name, "state", v_rare)); idx += 1
        tr, _ = replay(_load(rows), w=60, w_sal=180, use_v3=True)
        woken = {i for s in tr if s["known"] >= 240 for wk in s["wake"] for i in wk["issuers"]}
        self.assertTrue({"n:iss_02", "n:iss_03"}.issubset(woken))

    def test_05_joint_form4_reified_doc_co_filers(self):
        rows = []
        idx = _seed_market_baseline(rows, 1, n_issuers=25)
        jdoc = "n:joint_f4"
        v_sale = "n:val_joint_extreme"
        v_def = "n:val_debt_default"
        rows.append(_mk_row(idx, 250, "src_section16_insider", "kind", jdoc, "", "filing")); idx += 1
        rows.append(_mk_row(idx, 250, "src_section16_insider", "kind", v_sale, "", "value")); idx += 1
        rows.append(_mk_row(idx, 250, "src_corporate_8k_nt", "kind", v_def, "", "value")); idx += 1
        # Co-filers both connect to the reified FilingDoc + issuer files debt default 8-K
        rows.append(_mk_row(idx, 255, "src_section16_insider", "edge", "n:off_04", "sends", jdoc)); idx += 1
        rows.append(_mk_row(idx, 255, "src_section16_insider", "edge", "n:off_05", "sends", jdoc)); idx += 1
        rows.append(_mk_row(idx, 255, "src_section16_insider", "edge", jdoc, "at", "n:iss_04")); idx += 1
        rows.append(_mk_row(idx, 255, "src_section16_insider", "edge", jdoc, "state", v_sale)); idx += 1
        cdoc = "n:doc_204"
        rows.append(_mk_row(idx, 260, "src_corporate_8k_nt", "kind", cdoc, "", "filing")); idx += 1
        rows.append(_mk_row(idx, 260, "src_corporate_8k_nt", "edge", "n:iss_04", "sends", cdoc)); idx += 1
        rows.append(_mk_row(idx, 260, "src_corporate_8k_nt", "edge", cdoc, "at", "n:iss_04")); idx += 1
        rows.append(_mk_row(idx, 260, "src_corporate_8k_nt", "edge", cdoc, "state", v_def)); idx += 1
        # Also bridge issuer to insider's filing via issuer doc
        rows.append(_mk_row(idx, 260, "src_section16_insider", "edge", "n:iss_04", "sends", jdoc)); idx += 1
        tr, _ = replay(_load(rows), w=60, w_sal=180, use_v3=True)
        woken = {i for s in tr if s["known"] >= 240 for wk in s["wake"] for i in wk["issuers"]}
        self.assertIn("n:iss_04", woken)

    def test_06_escalation_pair_and_go_parity(self):
        rows = []
        idx = _seed_market_baseline(rows, 1, n_issuers=20)
        v_late = "n:val_late_f4"
        v_nt = "n:val_nt_10q"
        rows.append(_mk_row(idx, 250, "src_section16_insider", "kind", v_late, "", "value")); idx += 1
        rows.append(_mk_row(idx, 250, "src_corporate_8k_nt", "kind", v_nt, "", "value")); idx += 1
        # Forward: routine doc at t=250 BEFORE rare late doc at t=255 -> escalation_pair fires in v4
        for t, dname, vnode, src in (
            (250, "n:d_rout", "n:val_routine", "src_section16_insider"),
            (255, "n:d_late", v_late, "src_section16_insider"),
            (260, "n:d_nt", v_nt, "src_corporate_8k_nt"),
        ):
            rows.append(_mk_row(idx, t, src, "kind", dname, "", "filing")); idx += 1
            rows.append(_mk_row(idx, t, src, "edge", "n:iss_06", "sends", dname)); idx += 1
            rows.append(_mk_row(idx, t, src, "edge", dname, "at", "n:iss_06")); idx += 1
            rows.append(_mk_row(idx, t, src, "edge", dname, "state", vnode)); idx += 1
        tr, pkt_v4 = replay(_load(rows), w=60, w_sal=180, use_v4=True)
        has_esc = any("escalation_pair" in s["reasons"] for s in tr if s["known"] >= 255)
        self.assertTrue(has_esc)
        native(REPO_ROOT, pkt_v4)

        # Reverse: rare doc at t=250 BEFORE routine doc at t=255 -> escalation_pair MUST NOT fire in v4!
        rows_rev = []
        idx2 = _seed_market_baseline(rows_rev, 1, n_issuers=20)
        rows_rev.append(_mk_row(idx2, 250, "src_section16_insider", "kind", v_late, "", "value")); idx2 += 1
        for t, dname, vnode in ((250, "n:dr_late", v_late), (255, "n:dr_rout", "n:val_routine")):
            rows_rev.append(_mk_row(idx2, t, "src_section16_insider", "kind", dname, "", "filing")); idx2 += 1
            rows_rev.append(_mk_row(idx2, t, "src_section16_insider", "edge", "n:iss_06", "sends", dname)); idx2 += 1
            rows_rev.append(_mk_row(idx2, t, "src_section16_insider", "edge", dname, "at", "n:iss_06")); idx2 += 1
            rows_rev.append(_mk_row(idx2, t, "src_section16_insider", "edge", dname, "state", vnode)); idx2 += 1
        tr_rev, _ = replay(_load(rows_rev), w=60, w_sal=180, use_v4=True)
        has_esc_rev = any("escalation_pair" in s["reasons"] for s in tr_rev if s["known"] >= 255)
        self.assertFalse(has_esc_rev)

    def test_07_amendment_withdraw_clears_hold(self):
        rows = []
        idx = _seed_market_baseline(rows, 1, n_issuers=20)
        v_sale = "n:val_sale_w"
        v_nt = "n:val_nt_w"
        rows.append(_mk_row(idx, 250, "src_section16_insider", "kind", v_sale, "", "value")); idx += 1
        rows.append(_mk_row(idx, 250, "src_corporate_8k_nt", "kind", v_nt, "", "value")); idx += 1
        rows.append(_mk_row(idx, 250, "src_section16_insider", "kind", "n:dw1", "", "filing")); idx += 1
        rows.append(_mk_row(idx, 250, "src_section16_insider", "edge", "n:iss_07", "sends", "n:dw1")); idx += 1
        rows.append(_mk_row(idx, 250, "src_section16_insider", "edge", "n:dw1", "at", "n:iss_07")); idx += 1
        rows.append(_mk_row(idx, 250, "src_section16_insider", "edge", "n:dw1", "state", v_sale)); idx += 1
        rows.append(_mk_row(idx, 255, "src_corporate_8k_nt", "kind", "n:dw2", "", "filing")); idx += 1
        rows.append(_mk_row(idx, 255, "src_corporate_8k_nt", "edge", "n:iss_07", "sends", "n:dw2")); idx += 1
        rows.append(_mk_row(idx, 255, "src_corporate_8k_nt", "edge", "n:dw2", "at", "n:iss_07")); idx += 1
        nt_state_id = f"s{idx:05d}"
        rows.append(_mk_row(idx, 255, "src_corporate_8k_nt", "edge", "n:dw2", "state", v_nt)); idx += 1
        # Withdraw NT state upon timely amendment at t=270
        rows.append(_mk_row(idx, 270, "src_corporate_8k_nt", "withdraw", ref=nt_state_id)); idx += 1
        tr, _ = replay(_load(rows), w=60, w_sal=180, use_v3=True)
        active_255 = [a for s in tr if s["known"] == 255 for a in s["active"]]
        active_270 = [a for s in tr if s["known"] == 270 for a in s["active"]]
        self.assertTrue(len(active_255) >= 1)
        self.assertEqual(len(active_270), 0)

    def test_08_cannot_link_splits_false_concert_party(self):
        rows = []
        idx = _seed_market_baseline(rows, 1, n_issuers=15)
        rows.append(_mk_row(idx, 250, "src_blockholder_13d_13f", "same_as", "n:off_01", "", "n:off_02")); idx += 1
        rows.append(_mk_row(idx, 260, "src_blockholder_13d_13f", "cannot_link", "n:off_01", "", "n:off_02")); idx += 1
        tr, _ = replay(_load(rows), w=60, w_sal=180, use_v3=True)
        conflicts_260 = [c for s in tr if s["known"] == 260 for c in s["mention_conflicts"]]
        self.assertTrue(len(conflicts_260) >= 1)

    def test_09_single_source_rumor_held_not_woken(self):
        rows = []
        idx = _seed_market_baseline(rows, 1, n_issuers=20)
        v_r1 = "n:val_8k_a"
        v_r2 = "n:val_8k_b"
        rows.append(_mk_row(idx, 250, "src_corporate_8k_nt", "kind", v_r1, "", "value")); idx += 1
        rows.append(_mk_row(idx, 250, "src_corporate_8k_nt", "kind", v_r2, "", "value")); idx += 1
        # Two anomalies strictly from the SAME source_family (plus a copy) -> held, zero wake!
        for t, dname, vnode in ((250, "n:ds1", v_r1), (255, "n:ds2", v_r2)):
            rows.append(_mk_row(idx, t, "src_corporate_8k_nt", "kind", dname, "", "filing")); idx += 1
            rows.append(_mk_row(idx, t, "src_corporate_8k_nt", "edge", "n:iss_09", "sends", dname)); idx += 1
            rows.append(_mk_row(idx, t, "src_corporate_8k_nt", "edge", dname, "at", "n:iss_09")); idx += 1
            e_id = f"s{idx:05d}"
            rows.append(_mk_row(idx, t, "src_corporate_8k_nt", "edge", dname, "state", vnode)); idx += 1
            if t == 255:
                rows.append(_mk_row(idx, 256, "src_filer_audit_xbrl", "copy", ref=e_id)); idx += 1
        tr, _ = replay(_load(rows), w=60, w_sal=180, use_v3=True)
        wakes = [wk for s in tr if s["known"] >= 240 for wk in s["wake"]]
        held_iss = {i for s in tr if s["known"] >= 240 for i in s["held_issuers"]}
        self.assertEqual(wakes, [])
        self.assertIn("n:iss_09", held_iss)

    def test_10_prefix_causality_no_future_leak(self):
        rows = []
        idx = _seed_market_baseline(rows, 1, n_issuers=15)
        rows.append(_mk_row(idx, 250, "src_section16_insider", "kind", "n:v_e", "", "value")); idx += 1
        rows.append(_mk_row(idx, 250, "src_section16_insider", "kind", "n:d_e", "", "filing")); idx += 1
        rows.append(_mk_row(idx, 250, "src_section16_insider", "edge", "n:iss_01", "sends", "n:d_e")); idx += 1
        rows.append(_mk_row(idx, 250, "src_section16_insider", "edge", "n:d_e", "at", "n:iss_01")); idx += 1
        rows.append(_mk_row(idx, 250, "src_section16_insider", "edge", "n:d_e", "state", "n:v_e")); idx += 1
        rows.append(_mk_row(idx, 280, "src_corporate_8k_nt", "kind", "n:v_c", "", "value")); idx += 1
        rows.append(_mk_row(idx, 280, "src_corporate_8k_nt", "kind", "n:d_c", "", "filing")); idx += 1
        rows.append(_mk_row(idx, 280, "src_corporate_8k_nt", "edge", "n:iss_01", "sends", "n:d_c")); idx += 1
        rows.append(_mk_row(idx, 280, "src_corporate_8k_nt", "edge", "n:d_c", "at", "n:iss_01")); idx += 1
        rows.append(_mk_row(idx, 280, "src_corporate_8k_nt", "edge", "n:d_c", "state", "n:v_c")); idx += 1
        parsed = _load(rows)
        tr_full, _ = replay(parsed, w=60, w_sal=180, use_v3=True)
        tr_pref, _ = replay([r for r in parsed if r["k"] <= 250], w=60, w_sal=180, use_v3=True)
        self.assertEqual([s["wake"] for s in tr_full if s["known"] <= 250], [s["wake"] for s in tr_pref])

    def test_11_sha256_rehash_and_zero_domain_literals(self):
        # 1. Zero KINDS or SEC domain literals in frozen v2 & v3 rules
        forbidden_lits = set(KINDS) | {
            "4.01", "4.02", "5.02", "1.03", "3.01", "10b5", "form4", "edgar", "cik", "sec",
            "account", "tx", "claim", "provider", "patient", "merchant", "device",
        }
        for rset in (RULES, RULES_V3, RULES_V4):
            for clause in rset:
                for lit in re.findall(r'"([^"]+)"', clause):
                    self.assertNotIn(lit.lower(), forbidden_lits, f"Forbidden literal {lit!r} in {clause}")

        # 2. 5 rounds of random SHA-256 node re-hashing produce isomorphic wakes
        rows = []
        idx = _seed_market_baseline(rows, 1, n_issuers=15)
        rows.append(_mk_row(idx, 250, "src_section16_insider", "kind", "n:vs", "", "value")); idx += 1
        rows.append(_mk_row(idx, 250, "src_corporate_8k_nt", "kind", "n:vc", "", "value")); idx += 1
        for t, dn, vn, src in (
            (250, "n:ds", "n:vs", "src_section16_insider"),
            (260, "n:dc", "n:vc", "src_corporate_8k_nt"),
        ):
            rows.append(_mk_row(idx, t, src, "kind", dn, "", "filing")); idx += 1
            rows.append(_mk_row(idx, t, src, "edge", "n:iss_01", "sends", dn)); idx += 1
            rows.append(_mk_row(idx, t, src, "edge", dn, "at", "n:iss_01")); idx += 1
            rows.append(_mk_row(idx, t, src, "edge", dn, "state", vn)); idx += 1
        base_tr, _ = replay(_load(rows), w=60, w_sal=180, use_v3=True)
        base_wakes = {(s["known"], len(s["wake"])) for s in base_tr if s["wake"]}
        self.assertTrue(len(base_wakes) >= 1)
        for salt in ("salt1", "salt2", "salt3", "salt4", "salt5"):
            def remap(v: str) -> str:
                if not v.startswith("n:"):
                    return v
                return "n:" + hashlib.sha256(f"{salt}:{v}".encode()).hexdigest()[:10]
            rehashed = [
                dict(r, x=remap(r["x"]), y=remap(r["y"]))
                for r in rows
            ]
            tr, _ = replay(_load(rehashed), w=60, w_sal=180, use_v3=True)
            got_wakes = {(s["known"], len(s["wake"])) for s in tr if s["wake"]}
            self.assertEqual(got_wakes, base_wakes)


if __name__ == "__main__":
    unittest.main(verbosity=2)
