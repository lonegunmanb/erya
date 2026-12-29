"""Cross-domain Zero-Shot Transfer evaluator (`poi_v2_zeroshot`) for examples/sec.

Runs the frozen `examples/poi/rules_v2.mg` (62 security rules) verbatim on
SEC EDGAR multi-source disclosure streams.
"""
from __future__ import annotations

import hashlib
from collections import defaultdict
from itertools import groupby

from engine import (
    _is_lit,
    _lit_val,
    _split_top_level,
    adjudicate,
    evaluate,
    features,
    resolve_mentions,
    route,
)
from schema import FEATURE, RAW, ROOT, W, W_SALIENT

POI_RULES_PATH = ROOT.parent / "poi" / "rules_v2.mg"

POI_OUT = {
    "distinct_node": "nn",
    "current": "ensn",
    "recent_edge": "ensn",
    "actor_current": "ensn",
    "actor_recent": "ensn",
    "target_of": "nne",
    "clash": "nsnee",
    "violation": "nsnee",
    "deviation_1hop": "nsne",
    "influx": "nse",
    "spread": "nse",
    "gap": "nsne",
    "unmet": "nsnee",
    "shared": "nnsnee",
    "hint": "nnssnneeee",
    "ephemeral_state_live": "nsnnee",
    "ephemeral_state_recent": "nsnnee",
    "deviation_2hop": "nsnee",
    "rare_action": "nsnee",
    "rare_direct": "nne",
    "unauthorized_touch": "nnnse",
    "acute_incident": "nnee",
    "co_exposure": "nnee",
    "probe_emit_edge": "ensn",
    "probe_target_edge": "enn",
    "stranger_probe": "nnsee",
    "stalking_meet": "nnnee",
    "lead": "nsssnee",
    "active_locus": "n",
    "same_scene_echo": "snsn",
    "candidate": "nsseessee",
    "bridge": "nnssseessee",
}

POI_SIG = {**RAW, **FEATURE, **POI_OUT}


def poi_rules_fingerprint() -> str:
    raw = POI_RULES_PATH.read_text(encoding="utf8").replace("\r\n", "\n").encode("utf8")
    return hashlib.sha256(raw).hexdigest()


def _load_poi_program():
    lines = [
        line.strip()
        for line in POI_RULES_PATH.read_text(encoding="utf8").splitlines()
        if line.strip() and not line.strip().startswith("#")
    ]
    prog = []
    for line in lines:
        head_s, body_s = line[:-1].split(" :- ", 1)

        def parse_atom(a: str):
            neg = a.startswith("!")
            if neg:
                a = a[1:].strip()
            name, rest = a[:-1].split("(", 1)
            vs = [x.strip() for x in rest.split(",")]
            assert len(vs) == len(POI_SIG[name]), (line, a)
            return neg, name, vs

        h_neg, h_name, h_vs = parse_atom(head_s.strip())
        assert not h_neg, line
        pos_terms, neg_terms, neqs = [], [], []
        for item in _split_top_level(body_s):
            if " != " in item:
                a, b = [x.strip() for x in item.split(" != ", 1)]
                neqs.append((a, b))
                continue
            neg, name, vs = parse_atom(item)
            if neg:
                neg_terms.append((name, vs))
            else:
                pos_terms.append((name, vs))
        prog.append(((h_name, h_vs), pos_terms, neg_terms, neqs))
    return prog


POI_PROGRAM = _load_poi_program()


def evaluate_poi(facts: dict[tuple[str, tuple[str, ...]], set[str]]):
    return evaluate(facts, program=POI_PROGRAM)


def replay_poi_zeroshot(
    rows: list[dict],
    w: int = W,
    w_sal: int = W_SALIENT,
    on_tick_only: bool = False,
):
    prefix: list[dict] = []
    prev_anchors: set[tuple[str, ...]] = set()
    prev_alerted_issuers: set[str] = set()
    trace = []
    grouped = [(t, list(g)) for t, g in groupby(rows, key=lambda d: d["k"])]
    for idx, (t, batch) in enumerate(grouped):
        prefix.extend(batch)
        if on_tick_only and idx < len(grouped) - 1 and not any(r["op"] == "tick" for r in batch):
            continue
        canonical, _conflicts, _ = resolve_mentions(prefix)
        base, disputes = adjudicate(prefix, canonical)
        feat, cov_witness_roots = features(t, prefix, base, disputes, w=w, w_sal=w_sal)
        db, proofs = evaluate_poi({**base, **feat})
        picks, held, held_issuers = route(db, base, prefix, proofs, cov_witness_roots, strict_no_twin=False)
        keys = set(picks)
        wakes = []
        for k in sorted(keys):
            pick = picks[k]
            new_iss = sorted(set(pick["issuers"]) - prev_alerted_issuers)
            if k not in prev_anchors:
                wakes.append(pick)
                prev_alerted_issuers.update(pick["issuers"])
            elif new_iss:
                wakes.append(dict(pick, issuers=new_iss, insiders=[], institutions=[], filings=[], incremental=True))
                prev_alerted_issuers.update(new_iss)
        trace.append(dict(known=t, held=held, held_issuers=held_issuers, wake=wakes))
        prev_anchors = keys
    return trace
