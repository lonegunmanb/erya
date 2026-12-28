"""Cross-domain Zero-Shot Transfer evaluator (`poi_v2_zeroshot`).

Runs the frozen `examples/poi/rules_v2.mg` (62 domain-agnostic security rules)
verbatim on insurance streams after MentionLink pre-resolution, without any
insurance-specific rules or feature patches.
"""
from __future__ import annotations

import hashlib
import json
from collections import defaultdict
from itertools import groupby
from pathlib import Path

from engine import (
    _is_lit,
    _lit_val,
    _split_top_level,
    adjudicate,
    features,
    read,
    resolve_mentions,
    route,
)
from grade import grade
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
    proofs = {k: set(v) for k, v in facts.items()}
    db: dict[str, set[tuple[str, ...]]] = defaultdict(set)
    for name, args in facts:
        db[name].add(args)

    for (head, h_vs), pos_terms, neg_terms, neqs in POI_PROGRAM:
        rows = [{}]
        for name, cols in pos_terms:
            if not rows:
                break
            bound_vars = set(rows[0].keys())
            lit_checks = [(i, _lit_val(c)) for i, c in enumerate(cols) if _is_lit(c)]
            var_joins = [(i, c) for i, c in enumerate(cols) if not _is_lit(c) and c in bound_vars]
            new_cols = [(i, c) for i, c in enumerate(cols) if not _is_lit(c) and c not in bound_vars]
            idx: dict[tuple[str, ...], list[tuple[str, ...]]] = defaultdict(list)
            for tup in db[name]:
                if any(tup[i] != val for i, val in lit_checks):
                    continue
                idx[tuple(tup[i] for i, _ in var_joins)].append(tup)
            next_rows = []
            for d in rows:
                key = tuple(d[c] for _, c in var_joins)
                for tup in idx.get(key, ()):
                    nd = dict(d)
                    ok = True
                    for i, c in new_cols:
                        if c in nd and nd[c] != tup[i]:
                            ok = False
                            break
                        nd[c] = tup[i]
                    if ok:
                        next_rows.append(nd)
            rows = next_rows

        for d in rows:
            if any(d[a] == d[b] for a, b in neqs):
                continue
            blocked = False
            for n_name, n_cols in neg_terms:
                ntup = tuple(_lit_val(c) if _is_lit(c) else d[c] for c in n_cols)
                if ntup in db[n_name]:
                    blocked = True
                    break
            if blocked:
                continue
            htup = tuple(_lit_val(c) if _is_lit(c) else d[c] for c in h_vs)
            db[head].add(htup)
    return db, proofs


def replay_poi_zeroshot(rows: list[dict], w: int = W, w_sal: int = W_SALIENT, on_tick_only: bool = False):
    prefix: list[dict] = []
    prev_anchors: set[tuple[str, ...]] = set()
    prev_alerted_claims: set[str] = set()
    trace = []

    grouped = [(t, list(g)) for t, g in groupby(rows, key=lambda d: d["k"])]
    for idx, (t, batch) in enumerate(grouped):
        prefix.extend(batch)
        if on_tick_only and idx < len(grouped) - 1 and not any(r["op"] == "tick" for r in batch):
            continue
        canonical, conflicts, _possibly = resolve_mentions(prefix)
        base, disputes = adjudicate(prefix, canonical)
        feat, cov_witness_roots = features(t, prefix, base, disputes, w=w, w_sal=w_sal)
        db, proofs = evaluate_poi({**base, **feat})
        picks, held = route(db, base, prefix, proofs, cov_witness_roots)
        keys = set(picks)

        wakes = []
        for k in sorted(keys):
            pick = picks[k]
            new_claims = sorted(set(pick["claims"]) - prev_alerted_claims)
            if k not in prev_anchors:
                wakes.append(pick)
                prev_alerted_claims.update(pick["claims"])
            elif new_claims:
                inc_pick = dict(pick, claims=new_claims, people=[], orgs=[], incremental=True)
                wakes.append(inc_pick)
                prev_alerted_claims.update(new_claims)

        trace.append(
            dict(
                known=t,
                hints=[],
                opened=[],
                closed=[],
                held=held,
                wake=wakes,
                active=[picks[k] for k in sorted(keys)],
                cleared=sorted(prev_anchors - keys),
                contested=sorted(disputes),
                mention_conflicts=conflicts,
            )
        )
        prev_anchors = keys
    return trace


def run_zeroshot_case(csv_path: Path, gold_path: Path, out_dir: Path, w: int) -> dict:
    rows = read(csv_path)
    w_sal = 1440 if w >= 720 else W_SALIENT
    on_tick_only = w >= 720 and any(r["op"] == "tick" for r in rows)
    trace = replay_poi_zeroshot(rows, w=w, w_sal=w_sal, on_tick_only=on_tick_only)
    out_dir.mkdir(parents=True, exist_ok=True)
    trace_file = out_dir / f"{csv_path.stem}.zeroshot.jsonl"
    trace_file.write_text(
        "\n".join(json.dumps(x, ensure_ascii=False) for x in trace) + "\n",
        encoding="utf8",
    )
    res = {
        "poi_rules_sha256": poi_rules_fingerprint(),
        "window": w,
        "wakes": sum(len(x["wake"]) for x in trace),
        "held": sum(len(x["held"]) for x in trace),
    }
    if gold_path.exists():
        import csv
        with open(gold_path, encoding="utf-8-sig", newline="") as f:
            has_labels = any(any((v or "").strip() for v in r.values()) for r in csv.DictReader(f))
        if has_labels:
            scores = grade(gold_path, out_dir, "zeroshot")
            res["grade"] = scores[0] if scores else None
    return res
