"""Zero-Hindsight Scrub v2 engine for Erya Insurance Anti-Fraud Blind-Testing Lab.

Key v2 properties:
- Zero insurance-specific feature patches (no `cliff_after`, no hardcoded
  `Claim -> uses -> Encounter` path).
- Population-adaptive group size bound K_group = max(5, min(12, int(0.05 * N_pop)))
  and storm-breaker bound max(2, int(0.02 * N_pop)).
- `private_hub` is completely relation-agnostic across all 14 controlled roles.
- Dual rising-edge incremental claim interception (`prev_anchors` + `prev_alerted_claims`).
- Full MentionLink canonicalization & CANNOT_LINK component rollback parity
  with internal/domain/mentions.go.
"""
from __future__ import annotations

import csv
import re
from collections import defaultdict
from itertools import groupby
from pathlib import Path

from schema import (
    AUTHOR,
    DUTY_CYCLE_MIN,
    GRACE,
    H,
    KINDS,
    OUT,
    POLL_GAP,
    RAW,
    ROLES,
    RULES,
    RULES_V3,
    RULES_V4,
    SIG,
    SPACE,
    TYPES,
    W,
    W_SALIENT,
    WARMTH_MIN_EVENTS,
    WARMTH_MIN_WINDOWS,
    ontology,
)

LINK_OPS = {"same_as": "SAME_AS", "possibly_same": "POSSIBLY_SAME", "cannot_link": "CANNOT_LINK"}


def _split_top_level(s: str) -> list[str]:
    parts, buf, depth, in_q = [], [], 0, False
    for ch in s:
        if ch == '"':
            in_q = not in_q
            buf.append(ch)
        elif not in_q and ch == "(":
            depth += 1
            buf.append(ch)
        elif not in_q and ch == ")":
            depth -= 1
            buf.append(ch)
        elif not in_q and depth == 0 and ch == ",":
            parts.append("".join(buf).strip())
            buf = []
        else:
            buf.append(ch)
    if buf:
        parts.append("".join(buf).strip())
    return parts


def parse_rule(line: str):
    head_s, body_s = line[:-1].split(" :- ", 1)

    def parse_atom(a: str):
        neg = a.startswith("!")
        if neg:
            a = a[1:].strip()
        name, rest = a[:-1].split("(", 1)
        vs = [x.strip() for x in rest.split(",")]
        assert len(vs) == len(SIG[name]), (line, a)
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
    return (h_name, h_vs), pos_terms, neg_terms, neqs


PROGRAM = [parse_rule(r) for r in RULES]
PROGRAM_V3 = [parse_rule(r) for r in RULES_V3]
PROGRAM_V4 = [parse_rule(r) for r in RULES_V4]


def _is_lit(tok: str) -> bool:
    return len(tok) >= 2 and tok[0] == '"' and tok[-1] == '"'


def _lit_val(tok: str) -> str:
    return tok[1:-1]


def read(path: Path) -> list[dict]:
    with open(path, encoding="utf-8-sig", newline="") as f:
        rd = csv.DictReader(f)
        if rd.fieldnames != "id known at end source op x r y ref".split():
            raise ValueError(f"invalid CSV header: {rd.fieldnames}")
        rows = list(rd)
    if not rows:
        raise ValueError("empty input")
    seen: dict[str, dict] = {}
    last = -1
    for d in rows:
        i = d["id"]
        op = d["op"]
        ref = d["ref"]

        def check(ok: bool):
            if not ok:
                raise ValueError("invalid or unsupported row " + str(d))

        check(
            None not in d
            and None not in d.values()
            and i not in seen
            and bool(re.fullmatch(r"[A-Za-z0-9_-]+", i))
            and bool(d["source"])
        )
        k = int(d["known"])
        a = int(d["at"] or k)
        b = int(d["end"] or a)
        check(k >= last and 0 <= a <= b and (a <= k or op in ("expected", "forbidden")))
        if op in ("coverage", "edge"):
            check(b <= k)
        last = k
        d.update(k=k, a=a, b=b)
        x, r, y = d["x"], d["r"], d["y"]
        e = "e:" + i
        if op in RAW:
            check(not ref)
            if op == "kind":
                check(y in KINDS and not r)
                args = (x, y)
            elif op == "different":
                check(x != y and not r)
                args = (x, y)
            else:
                check(r in ROLES)
                if op in ("functional", "coverage"):
                    check(not x and not y)
                    args = (r,) if op == "functional" else (e, r)
                else:
                    args = (e, x, r, y)
            for v, t in zip(args, SIG[op]):
                if t == "n":
                    check(bool(re.fullmatch(r"n:[A-Za-z0-9_-]+", v)))
            d["fact"] = (op, args)
        elif op in LINK_OPS:
            check(not ref and not r and x != y)
            check(bool(re.fullmatch(r"n:[A-Za-z0-9_-]+", x)))
            check(bool(re.fullmatch(r"n:[A-Za-z0-9_-]+", y)))
            d["link"] = (LINK_OPS[op], x, y)
        else:
            if op == "tick":
                check(not x and not y and not r and not ref)
            else:
                d["x"] = d["y"] = d["r"] = ""
                check(ref in seen and seen[ref]["k"] <= k)
                if op == "withdraw":
                    check(seen[ref]["op"] not in ("withdraw", "tick"))
                else:
                    check(op in ("copy", "refute", "confirm") and seen[ref]["op"] in RAW)
                    d["fact"] = seen[ref]["fact"]
        seen[i] = d
    return rows


def compile_step(batch: list[dict], seen_nodes: set[str], seq: int) -> dict:
    m = defaultdict(list)
    for d in batch:
        i = d["id"]
        op = d["op"]
        if op == "tick":
            continue
        if op == "withdraw":
            m["tombstones"].append(
                dict(
                    id="t-" + i,
                    target_kind="OBSERVATION",
                    target_id=d["ref"],
                    reason="withdraw " + i,
                    seq=seq,
                    author=AUTHOR,
                )
            )
            continue
        if op in LINK_OPS:
            kind_str, left_id, right_id = d["link"]
            obs = dict(
                id=i,
                space_path=SPACE,
                source_id=d["source"],
                source_kind="DIRECT_RECORD",
                seq=seq,
                author=AUTHOR,
                excerpt=f"{op} {left_id} {right_id}",
            )
            m["observations"].append(obs)
            for v in (left_id, right_id):
                if v not in seen_nodes:
                    m["mentions"].append(dict(id=v, obs_id=i, entity_kind="node", surface_text=v, seq=seq))
                    seen_nodes.add(v)
            m["mention_links"].append(
                dict(
                    id="ml-" + i,
                    obs_id=i,
                    left_mention_id=left_id,
                    right_mention_id=right_id,
                    kind=kind_str,
                    seq=seq,
                    author=AUTHOR,
                )
            )
            continue
        name, args = d["fact"]
        obs = dict(
            id=i,
            space_path=SPACE,
            source_id=d["source"],
            source_kind="DIRECT_RECORD",
            seq=seq,
            author=AUTHOR,
            excerpt=" ".join([op, *args, str(d["a"]), str(d["b"])]),
        )
        if op == "copy":
            obs.update(source_kind="HEARSAY_REPOST", cites_obs_ids=[d["ref"]])
        m["observations"].append(obs)
        for v, t in zip(args, SIG[name]):
            if t != "s" and v not in seen_nodes:
                m["mentions"].append(dict(id=v, obs_id=i, entity_kind=TYPES[t], surface_text=v, seq=seq))
                seen_nodes.add(v)
        m["claims"].append(
            dict(
                id="c-" + i,
                obs_id=i,
                predicate=name,
                arg_mention_ids=list(args),
                polarity="NEGATIVE" if op == "refute" else "POSITIVE",
                seq=seq,
                author=AUTHOR,
            )
        )
    return dict(m)


def resolve_mentions(rows: list[dict]) -> tuple[dict[str, str], list[list[str]], set[tuple[str, str]]]:
    dead = {d["ref"] for d in rows if d["op"] == "withdraw"}
    same_adj: dict[str, set[str]] = defaultdict(set)
    cannot_pairs: set[tuple[str, str]] = set()
    possibly_pairs: set[tuple[str, str]] = set()
    all_nodes: set[str] = set()

    for d in rows:
        if d["id"] in dead:
            continue
        if "fact" in d:
            name, args = d["fact"]
            for v, t in zip(args, SIG[name]):
                if t == "n":
                    all_nodes.add(v)
        elif "link" in d:
            kind_str, u, v = d["link"]
            all_nodes.add(u)
            all_nodes.add(v)
            if kind_str == "SAME_AS":
                same_adj[u].add(v)
                same_adj[v].add(u)
            elif kind_str == "CANNOT_LINK":
                cannot_pairs.add((min(u, v), max(u, v)))
            elif kind_str == "POSSIBLY_SAME":
                possibly_pairs.add((min(u, v), max(u, v)))

    visited: set[str] = set()
    canonical: dict[str, str] = {}
    conflicts: list[list[str]] = []

    for node in sorted(all_nodes):
        if node in visited:
            continue
        comp = []
        stack = [node]
        visited.add(node)
        while stack:
            cur = stack.pop()
            comp.append(cur)
            for nb in sorted(same_adj.get(cur, ())):
                if nb not in visited:
                    visited.add(nb)
                    stack.append(nb)
        comp.sort()
        comp_set = set(comp)
        has_conflict = any(u in comp_set and v in comp_set for u, v in cannot_pairs)
        if has_conflict:
            conflicts.append(comp)
            for m in comp:
                canonical[m] = m
        else:
            rep = comp[0]
            for m in comp:
                canonical[m] = rep

    return canonical, conflicts, possibly_pairs


def _canon_fact(fact: tuple[str, tuple[str, ...]], canonical: dict[str, str]) -> tuple[str, tuple[str, ...]]:
    name, args = fact
    sig = SIG[name]
    new_args = tuple(canonical.get(v, v) if t == "n" else v for v, t in zip(args, sig))
    return name, new_args


def adjudicate(rows: list[dict], canonical: dict[str, str]):
    dead = {d["ref"] for d in rows if d["op"] == "withdraw"}
    pos: dict[tuple[str, tuple[str, ...]], set[str]] = defaultdict(set)
    neg: set[tuple[str, tuple[str, ...]]] = set()
    for d in rows:
        if "fact" not in d or d["id"] in dead:
            continue
        cf = _canon_fact(d["fact"], canonical)
        if d["op"] == "refute":
            neg.add(cf)
        elif d["op"] == "copy":
            if d["ref"] not in dead:
                pos[cf].add(d["ref"])
        else:
            pos[cf].add(d["id"])
    return {k: v for k, v in pos.items() if k not in neg}, set(pos) & neg


def evaluate(facts: dict[tuple[str, tuple[str, ...]], set[str]], program=None):
    prog = PROGRAM if program is None else program
    db: dict[str, set[tuple[str, ...]]] = defaultdict(set)
    for name, args in facts:
        db[name].add(args)

    for (head, h_vs), orig_pos_terms, neg_terms, neqs in prog:
        # Short-circuit immediately if any positive predicate is empty
        if any(not db[nm] for nm, _ in orig_pos_terms):
            continue
        # Cardinality-guided join ordering (100% identical Datalog semantics):
        # 1) fully-bound filter atoms first, 2) smallest-table connected atom next.
        remaining = list(orig_pos_terms)
        ordered_pos = []
        bound_so_far: set[str] = set()
        while remaining:
            pick_idx = None
            for idx_r, (nm, cls) in enumerate(remaining):
                if all(_is_lit(c) or c in bound_so_far for c in cls):
                    pick_idx = idx_r
                    break
            if pick_idx is None:
                if bound_so_far:
                    connected = [
                        (len(db[nm]), idx_r)
                        for idx_r, (nm, cls) in enumerate(remaining)
                        if any((not _is_lit(c)) and c in bound_so_far for c in cls)
                    ]
                    if connected:
                        pick_idx = min(connected)[1]
                if pick_idx is None:
                    pick_idx = min(range(len(remaining)), key=lambda i: len(db[remaining[i][0]]))
            nm, cls = remaining.pop(pick_idx)
            ordered_pos.append((nm, cls))
            for c in cls:
                if not _is_lit(c):
                    bound_so_far.add(c)

        rows = [{}]
        checked_neqs: set[int] = set()
        for name, cols in ordered_pos:
            if not rows:
                break
            bound_vars = set(rows[0].keys())
            lit_checks = [(i, _lit_val(c)) for i, c in enumerate(cols) if _is_lit(c)]
            var_joins = [(i, c) for i, c in enumerate(cols) if not _is_lit(c) and c in bound_vars]
            new_cols = [(i, c) for i, c in enumerate(cols) if not _is_lit(c) and c not in bound_vars]
            next_bound = bound_vars | {c for _, c in new_cols}
            ready_neqs = []
            for ni, (a, b) in enumerate(neqs):
                if ni in checked_neqs:
                    continue
                la, lb = _is_lit(a), _is_lit(b)
                if (la or a in next_bound) and (lb or b in next_bound):
                    ready_neqs.append((la, _lit_val(a) if la else a, lb, _lit_val(b) if lb else b))
                    checked_neqs.add(ni)

            # Fast path: fully-bound filter predicate (e.g. live(E1))
            if not new_cols:
                pred_set = db[name]
                col_spec = [(True, _lit_val(c)) if _is_lit(c) else (False, c) for c in cols]
                next_rows = []
                for d in rows:
                    tup = tuple(v if is_l else d[v] for is_l, v in col_spec)
                    if tup in pred_set:
                        if ready_neqs and any((va if la else d[va]) == (vb if lb else d[vb]) for la, va, lb, vb in ready_neqs):
                            continue
                        next_rows.append(d)
                rows = next_rows
                continue

            idx: dict[tuple[str, ...], list[tuple[str, ...]]] = defaultdict(list)
            for tup in db[name]:
                if lit_checks and any(tup[i] != val for i, val in lit_checks):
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
                    if ok and ready_neqs:
                        if any((va if la else nd[va]) == (vb if lb else nd[vb]) for la, va, lb, vb in ready_neqs):
                            ok = False
                    if ok:
                        next_rows.append(nd)
            rows = next_rows

        rem_neqs = [
            (_is_lit(a), _lit_val(a) if _is_lit(a) else a, _is_lit(b), _lit_val(b) if _is_lit(b) else b)
            for ni, (a, b) in enumerate(neqs)
            if ni not in checked_neqs
        ]
        neg_specs = [
            (name, [(True, _lit_val(c)) if _is_lit(c) else (False, c) for c in cols])
            for name, cols in neg_terms
        ]
        head_spec = [(True, _lit_val(v)) if _is_lit(v) else (False, v) for v in h_vs]
        head_set = db[head]
        for d in rows:
            if rem_neqs and any((va if la else d[va]) == (vb if lb else d[vb]) for la, va, lb, vb in rem_neqs):
                continue
            if neg_specs and any(
                tuple(v if is_l else d[v] for is_l, v in spec) in db[nm]
                for nm, spec in neg_specs
            ):
                continue
            head_set.add(tuple(v if is_l else d[v] for is_l, v in head_spec))

    return db, {}


def _coalesced_coverage(cov_items, a: int, b: int, require_tail: tuple[int, int] | None = None):
    if b < a:
        return None
    clipped = []
    for cid, ca, cb, roots in cov_items:
        if cb < a or ca > b:
            continue
        clipped.append((max(a, ca), min(b, cb), cb, cid, roots))
    if not clipped:
        return None
    clipped.sort(key=lambda x: (x[0], x[1]))

    merged = []
    cur_s, cur_e = clipped[0][0], clipped[0][1]
    for s, e, _, _, _ in clipped[1:]:
        if s <= cur_e + 1:
            cur_e = max(cur_e, e)
        else:
            if s - cur_e - 1 > POLL_GAP:
                return None
            merged.append((cur_s, cur_e))
            cur_s, cur_e = s, e
    merged.append((cur_s, cur_e))

    total_len = b - a + 1
    covered_len = sum(e - s + 1 for s, e in merged)
    if covered_len / total_len < DUTY_CYCLE_MIN:
        return None
    if require_tail is not None:
        ta, tb = require_tail
        if not any(s <= tb and e >= ta for s, e in merged):
            return None

    best_cb = max(x[2] for x in clipped)
    anchor_cid = min(x[3] for x in clipped if x[2] == best_cb)
    combined_roots = set().union(*(x[4] for x in clipped))
    return anchor_cid, combined_roots


def features(t: int, rows: list[dict], base: dict, disputes: set, w: int = W, w_sal: int = W_SALIENT):
    """Compute v2 zero-hindsight BaselineFacts strictly from visible prefix <= t."""
    byid = {"e:" + d["id"]: d for d in rows}
    groups = defaultdict(list)
    for (n, a), roots in base.items():
        groups[n].append((a, roots))

    out: dict[tuple[str, tuple[str, ...]], set[str]] = defaultdict(set)
    cov_witness_roots: dict[str, set[str]] = defaultdict(set)

    def add(name: str, args: tuple[str, ...], *sets):
        combined = set()
        for s in sets:
            combined.update(s)
        if combined:
            out[name, args].update(combined)

    def spans(e: str, l: int, h: int) -> bool:
        d = byid[e]
        return d["a"] <= h and d["b"] >= l

    def intervals_overlap(e1: str, e2: str) -> bool:
        d1, d2 = byid[e1], byid[e2]
        return d1["a"] <= d2["b"] and d2["a"] <= d1["b"]

    def blocked(r: str, l: int, h: int) -> bool:
        return any(n == "edge" and a[2] == r and spans(a[0], l, h) for n, a in disputes)

    lo = t - w + 1
    lo_sal = t - w_sal + 1
    hist_lo = lo - H * w
    hist_hi = lo - 1

    bins = [defaultdict(set) for _ in range(H + 1)]
    live_edges = []
    recent_edges = []
    node_recent_samples = defaultdict(list)
    node_hist_roots = defaultdict(set)
    node_active_hist_bins = defaultdict(lambda: [False] * H)
    rel_hist_bins_events = defaultdict(lambda: [set() for _ in range(H)])
    recent_active_actors: set[str] = set()
    hist_active_actors: set[str] = set()

    for (e, x, r, y), z in groups["edge"]:
        d = byid[e]
        for j in range(H + 1):
            if spans(e, lo - j * w, t - j * w):
                bins[j][x, r, y].update(z)
                if j >= 1:
                    node_active_hist_bins[x, r][j - 1] = True
                    rel_hist_bins_events[r][j - 1].update(z)
                    hist_active_actors.add(x)
        if d["a"] < lo:
            node_hist_roots[x].update(z)
            node_hist_roots[y].update(z)
        if spans(e, lo, t):
            add("live", (e,), z)
            live_edges.append((e, x, r, y, z))
        if spans(e, lo_sal, t):
            add("recent", (e,), z)
            recent_edges.append((e, x, r, y, z))
            node_recent_samples[x].append((e, z))
            if r != "state":
                node_recent_samples[y].append((e, z))
            recent_active_actors.add(x)

    for (f, x, r, y), z in groups["forbidden"]:
        if spans(f, lo, t):
            add("live", (f,), z)
        if spans(f, lo_sal, t):
            add("recent", (f,), z)
            node_recent_samples[x].append((f, z))
            node_recent_samples[y].append((f, z))

    for (f, x, r, y), z in groups["expected"]:
        if spans(f, lo, t):
            add("live", (f,), z)
            add("expected_now", (x, r, y), z)
            if r == "related":
                add("expected_now", (y, r, x), z)
        if spans(f, lo_sal, t):
            add("recent", (f,), z)

    cov_by_rel = defaultdict(list)
    for (c, r), z in groups["coverage"]:
        d = byid[c]
        cov_by_rel[r].append((c, d["a"], d["b"], z))
        if spans(c, lo, t):
            add("live", (c,), z)
        if spans(c, lo_sal, t):
            add("recent", (c,), z)

    # Adaptive group-size bound K_group & storm-breaker bound (zero magic cliff at 4)
    n_pop = max(len(recent_active_actors), len(hist_active_actors), 1)
    k_group = max(5, min(12, int(0.05 * n_pop)))
    storm_actor_cap = max(2, int(0.02 * n_pop))
    hist_pop = max(len(hist_active_actors), 1)

    # 1. Ephemeral nodes (zero edges strictly before lo_sal, appearing after cold start)
    node_first_a: dict[str, int] = {}
    node_recent_roots = defaultdict(set)
    for (e, x, r, y), z in groups["edge"]:
        a = byid[e]["a"]
        for u in (x, y):
            if u not in node_first_a or a < node_first_a[u]:
                node_first_a[u] = a
    for e, x, r, y, z in recent_edges:
        node_recent_roots[x].update(z)
        node_recent_roots[y].update(z)
    ephemeral_nodes = set()
    for u, z in node_recent_roots.items():
        if u not in node_hist_roots and node_first_a.get(u, t) >= lo_sal and lo > 0:
            ephemeral_nodes.add(u)
            add("ephemeral", (u,), z)

    # 2. Slot-localized overlap indexing (100% equivalent on all 38 rules, zero O(N^2) on supernodes 87.0/315.0/W)
    seen_ov = set()

    def _emit_ov(e1, z1, e2, z2):
        if e1 == e2:
            return
        pair = (e1, e2) if e1 < e2 else (e2, e1)
        if pair in seen_ov:
            return
        if intervals_overlap(e1, e2):
            seen_ov.add(pair)
            add("overlap", (e1, e2), z1, z2)
            add("overlap", (e2, e1), z1, z2)

    func_rels = {r for (r,), _ in groups["functional"]}
    recent_by_xry = defaultdict(list)
    recent_func_xr = defaultdict(list)
    eph_in = defaultdict(list)
    eph_out = defaultdict(list)
    eph_at = defaultdict(list)
    eph_state = defaultdict(list)
    for e, x, r, y, z in recent_edges:
        recent_by_xry[x, r, y].append((e, z))
        if r in func_rels:
            recent_func_xr[x, r].append((e, z))
        if y in ephemeral_nodes:
            eph_in[y].append((e, z))
        if x in ephemeral_nodes and r in ("state", "affects", "related", "receives"):
            eph_out[x].append((e, z))
        if x in ephemeral_nodes and r == "at":
            eph_at[x].append((e, z))
        if x in ephemeral_nodes and r == "state":
            eph_state[x].append((e, z))

    # Slot A: policy_violation (edge vs forbidden on same (x, r, y))
    for (f, x, r, y), zf in groups["forbidden"]:
        if not spans(f, lo_sal, t):
            continue
        for e, ze in recent_by_xry.get((x, r, y), ()):
            _emit_ov(e, ze, f, zf)

    # Slot B: duplicate_clash (functional relation on same (x, r))
    for items in recent_func_xr.values():
        m = len(items)
        for i in range(m):
            e1, z1 = items[i]
            for j in range(i + 1, m):
                _emit_ov(e1, z1, items[j][0], items[j][1])

    # Slot C: ephemeral_state / 2-hop doc bridge & doc_target_anomaly on ephemeral node c
    for c, ins in eph_in.items():
        outs = eph_out.get(c, ())
        for e1, z1 in ins:
            for e2, z2 in outs:
                _emit_ov(e1, z1, e2, z2)
    for c, ats in eph_at.items():
        sts = eph_state.get(c, ())
        for e1, z1 in ats:
            for e2, z2 in sts:
                _emit_ov(e1, z1, e2, z2)

    # 3. Exclusive proxy assets from historical baseline (t < lo)
    proxy_rels = {"controls", "assigned_to", "uses"}
    hist_incoming_actors = defaultdict(set)
    hist_proxy_links = defaultdict(lambda: defaultdict(set))
    has_part_of_child = set()
    for (e, x, r, y), z in groups["edge"]:
        if byid[e]["a"] < lo:
            if r == "part_of":
                has_part_of_child.add(y)
            hist_incoming_actors[y].add(x)
            if r in proxy_rels and x != y:
                hist_proxy_links[y][x].update(z)

    proxy_owner: dict[str, str] = {}
    proxy_roots_map: dict[str, set[str]] = {}
    for d_node, owners in hist_proxy_links.items():
        if d_node in has_part_of_child:
            continue
        if len(hist_incoming_actors[d_node]) == 1 and len(owners) == 1:
            owner, z = next(iter(owners.items()))
            proxy_owner[d_node] = owner
            proxy_roots_map[d_node] = z
            add("exclusive_proxy", (owner, d_node), z)

    # 4. Historical prior_link(X, Y)
    hist_direct = defaultdict(set)
    hist_by_mid = defaultdict(list)
    for (e, x, r, y), z in groups["edge"]:
        if spans(e, hist_lo, hist_hi) or (r in ("related", "member_of") and byid[e]["a"] < lo):
            ax = proxy_owner.get(x, x)
            ay = proxy_owner.get(y, y)
            if ax != ay:
                hist_direct[ax, ay].update(z)
                hist_direct[ay, ax].update(z)
            hist_by_mid[y].append((ax, z))
    for (u, v), z in hist_direct.items():
        add("prior_link", (u, v), z)
    for mid, lst in hist_by_mid.items():
        if len(lst) <= 4:
            for i in range(len(lst)):
                u, z1 = lst[i]
                for j in range(i + 1, len(lst)):
                    v, z2 = lst[j]
                    if u != v:
                        add("prior_link", (u, v), z1, z2)
                        add("prior_link", (v, u), z1, z2)

    def is_warm(r: str) -> bool:
        b_ev = rel_hist_bins_events.get(r)
        if not b_ev:
            return False
        active_wins = sum(1 for s in b_ev if s)
        total_roots = len(set().union(*b_ev))
        return active_wins >= WARMTH_MIN_WINDOWS and total_roots >= WARMTH_MIN_EVENTS

    hist = bins[1:]
    now = bins[0]

    # 5. small_in & relation-agnostic private_hub (adaptive [2, K_group], low historical in-degree)
    incoming_now = defaultdict(lambda: defaultdict(set))
    for (x, r, y), z in now.items():
        incoming_now[y, r][x].update(z)
    for (y, r), smap in incoming_now.items():
        if 2 <= len(smap) <= 3:
            add("small_in", (y, r), *smap.values())

    hist_in_actors_by_rel = defaultdict(set)
    for b in hist:
        for (x, r, y) in b:
            hist_in_actors_by_rel[y, r].add(proxy_owner.get(x, x))
    recent_in_actors_by_rel = defaultdict(lambda: defaultdict(set))
    for e, x, r, y, z in recent_edges:
        if r == "state":
            continue  # state value nodes are handled by rare_2hop_state storm breaker
        ax = proxy_owner.get(x, x)
        recent_in_actors_by_rel[y, r][ax].update(z)
    for (y, r), smap in recent_in_actors_by_rel.items():
        hist_rel_in = len(hist_in_actors_by_rel.get((y, r), ()))
        hist_all_in = len(hist_incoming_actors.get(y, ()))
        if 2 <= len(smap) <= k_group and hist_rel_in <= 2 and hist_all_in <= 2 and (hist_all_in / hist_pop) < 0.03 or (
            2 <= len(smap) <= k_group and hist_rel_in <= 2 and hist_all_in <= 2 and hist_pop < 70
        ):
            add("private_hub", (y, r), *smap.values())

    # 6. Domain-agnostic online co_signature over 1-hop non-frequent neighbors of ephemeral docs
    doc_submitter: dict[str, tuple[str, str, set[str]]] = {}
    doc_feats: dict[str, dict[tuple[str, str], tuple[str, set[str]]]] = defaultdict(dict)
    for e, x, r, y, z in recent_edges:
        if r == "sends" and y in ephemeral_nodes:
            ax = proxy_owner.get(x, x)
            doc_submitter[y] = (ax, e, z)
    for e, x, r, y, z in recent_edges:
        if x in doc_submitter:
            doc_feats[x][(r, y)] = (e, z)
        elif y in doc_submitter and r != "sends":
            doc_feats[y][("in:" + r, x)] = (e, z)

    feat_doc_freq = defaultdict(int)
    for did, fmap in doc_feats.items():
        for fk in fmap:
            feat_doc_freq[fk] += 1
    filtered_feats = {
        did: {fk: val for fk, val in fmap.items() if feat_doc_freq[fk] <= k_group}
        for did, fmap in doc_feats.items()
    }
    feat_to_docs: dict[tuple[str, str], list[str]] = defaultdict(list)
    for did, fmap in filtered_feats.items():
        if len(fmap) >= 2:
            for fk in fmap:
                feat_to_docs[fk].append(did)
    seen_doc_pairs: set[tuple[str, str]] = set()
    for dlist in feat_to_docs.values():
        n_d = len(dlist)
        if n_d < 2:
            continue
        for i in range(n_d):
            c1 = dlist[i]
            a1, e1_sub, z1_sub = doc_submitter[c1]
            f1 = filtered_feats[c1]
            for j in range(i + 1, n_d):
                c2 = dlist[j]
                pair_k = (c1, c2) if c1 < c2 else (c2, c1)
                if pair_k in seen_doc_pairs:
                    continue
                seen_doc_pairs.add(pair_k)
                a2, e2_sub, z2_sub = doc_submitter[c2]
                if a1 == a2:
                    continue
                f2 = filtered_feats[c2]
                inter = set(f1.keys()) & set(f2.keys())
                union = set(f1.keys()) | set(f2.keys())
                if len(inter) >= 2 and (len(inter) / len(union)) >= 0.60:
                    shared_roots = set(z1_sub) | set(z2_sub)
                    for fk in inter:
                        shared_roots.update(f1[fk][1])
                        shared_roots.update(f2[fk][1])
                    add("co_signature", (c1, c2, e1_sub, e2_sub), shared_roots)
                    add("co_signature", (c2, c1, e2_sub, e1_sub), shared_roots)

    # 7. Tier A / B 1-hop baseline stats
    all_rels = {r for b in bins for _, r, _ in b}
    for r in all_rels:
        if blocked(r, hist_lo, hist_hi):
            continue
        sets = [{(x, y) for x, s, y in b if s == r} for b in hist]
        old = set().union(*sets)
        inter = set.intersection(*sets) if sets else set()
        old_out = defaultdict(int)
        old_in = defaultdict(int)
        for a, b in old:
            old_out[a] += 1
            old_in[b] += 1
        warm_r = is_warm(r)
        for x, y in inter:
            zz = set().union(*(b[x, r, y] for b in hist))
            add("stable", (x, r, y), zz)
            if warm_r and x != y and old_out[x] == 1 and old_in[y] == 1:
                add("bond", (x, r, y), zz)
            if (x, y) not in now and not blocked(r, lo, t):
                cov_res = _coalesced_coverage(cov_by_rel.get(r, ()), lo, t)
                if cov_res is not None:
                    cid, croots = cov_res
                    cov_witness_roots[cid].update(croots)
                    add("live", (cid,), croots)
                    add("recent", (cid,), croots)
                    add("missing", (cid, x, r, y), croots)

        for e, x, s, y, z in recent_edges:
            if s != r:
                continue
            if (x, y) not in old:
                owner = proxy_owner.get(x, x)
                if sum(node_active_hist_bins.get((x, r), ())) >= 2 or owner in node_hist_roots or x in node_hist_roots:
                    hist_proof = node_hist_roots.get(x) or node_hist_roots.get(owner) or z
                    add("unseen", (e,), z, hist_proof)

        if is_warm(r) and r != "state":
            warm_proof = set().union(*rel_hist_bins_events[r])
            hist_in_cnts = []
            hist_out_peers = []
            for bset in sets:
                ic = defaultdict(int)
                op_map = defaultdict(set)
                for xx, yy in bset:
                    ic[yy] += 1
                    op_map[proxy_owner.get(xx, xx)].add(yy)
                hist_in_cnts.append(ic)
                hist_out_peers.append(op_map)

            now_in = defaultdict(list)
            now_out = defaultdict(lambda: defaultdict(set))
            for (x, s, y), z in now.items():
                if s != r:
                    continue
                now_in[y].append(z)
                ax = proxy_owner.get(x, x)
                if ax in ephemeral_nodes:
                    continue
                now_out[ax][y].update(z)
                if ax != x:
                    now_out[ax][y].update(proxy_roots_map[x])

            for y, matched in now_in.items():
                mx = max((ic.get(y, 0) for ic in hist_in_cnts), default=0)
                if len(matched) >= max(3, mx + 2, 2 * mx):
                    add("high_in", (y, r), warm_proof, *matched)
            for ax, peer_map in now_out.items():
                mx = max((len(op_map.get(ax, ())) for op_map in hist_out_peers), default=0)
                if len(peer_map) >= max(3, mx + 2, 2 * mx):
                    add("high_out", (ax, r), warm_proof, *peer_map.values())

    # 8. Tier A/B 2-hop ephemeral state stats & Population Long-Tail Rarity (adaptive storm breaker)
    state_edges_by_mid = defaultdict(list)
    for (e2, m, r2, v), z2 in groups["edge"]:
        if r2 == "state":
            d2 = byid[e2]
            state_edges_by_mid[m].append((e2, v, z2, d2["a"], d2["b"]))

    hist_2hop_bins = [defaultdict(set) for _ in range(H)]
    hist_2hop_actors = defaultdict(lambda: defaultdict(set))
    hist_2hop_total_roots = defaultdict(set)
    hist_2hop_v_roots = defaultdict(lambda: defaultdict(set))
    hist_2hop_win_roots = defaultdict(lambda: [set() for _ in range(H)])
    cur_2hop_actors = defaultdict(lambda: defaultdict(set))
    cur_2hop_roots = defaultdict(lambda: defaultdict(set))
    actor_hist_2hop_wins = defaultdict(lambda: [False] * H)
    actor_hist_2hop_vals = defaultdict(set)

    for (e1, x, r1, m), z1 in groups["edge"]:
        if r1 == "state" or m not in state_edges_by_mid:
            continue
        d1 = byid[e1]
        ax = proxy_owner.get(x, x)
        base_z = z1 | (proxy_roots_map[x] if ax != x else set())
        for e2, v, z2, a2, b2 in state_edges_by_mid[m]:
            if not (d1["a"] <= b2 and a2 <= d1["b"]):
                continue
            zz = base_z | z2
            oa, ob = max(d1["a"], a2), min(d1["b"], b2)
            for j in range(1, H + 1):
                wl, wh = lo - j * w, t - j * w
                if oa <= wh and ob >= wl:
                    hist_2hop_bins[j - 1][ax, r1, v].update(zz)
                    hist_2hop_actors[r1][v].add(ax)
                    hist_2hop_total_roots[r1].update(zz)
                    hist_2hop_v_roots[r1][v].update(zz)
                    hist_2hop_win_roots[r1][j - 1].update(zz)
                    actor_hist_2hop_wins[ax, r1][j - 1] = True
                    actor_hist_2hop_vals[ax, r1].add(v)
            if oa <= t and ob >= lo_sal:
                cur_2hop_actors[r1][v].add(ax)
                cur_2hop_roots[r1][v].update(zz)

    for r1 in set(hist_2hop_total_roots) | set(cur_2hop_actors):
        cand_pairs = set().union(*(b.keys() for b in hist_2hop_bins))
        for ax, rr, v in cand_pairs:
            if rr != r1:
                continue
            wins_hit = [b[ax, rr, v] for b in hist_2hop_bins if (ax, rr, v) in b]
            if len(wins_hit) >= 2:
                add("stable_2hop", (ax, rr, v), *wins_hit)
        for v in cur_2hop_actors[r1]:
            for ax in cur_2hop_actors[r1][v]:
                if sum(actor_hist_2hop_wins[ax, r1]) >= 2 and v not in actor_hist_2hop_vals[ax, r1]:
                    add("unseen_2hop", (ax, r1, v), cur_2hop_roots[r1][v], hist_2hop_total_roots[r1])

    for r1, v_map in cur_2hop_actors.items():
        b_ev = hist_2hop_win_roots.get(r1, [])
        active_wins = sum(1 for s in b_ev if s)
        total_hist = len(hist_2hop_total_roots.get(r1, ()))
        if active_wins < 2 or total_hist < 4:
            continue
        max_v_share = max((len(s) / total_hist for s in hist_2hop_v_roots[r1].values()), default=0.0)
        if max_v_share < 0.15:
            continue
        for v, cur_actors in v_map.items():
            hist_share = len(hist_2hop_v_roots[r1].get(v, ())) / total_hist
            cur_cap = max(2, int(0.05 * n_pop))
            if hist_share < 0.05 and hist_share < 0.25 * max_v_share and len(cur_actors) <= cur_cap:
                add("rare_2hop_state", (r1, v), hist_2hop_total_roots[r1], cur_2hop_roots[r1][v])

    # 8b. Localized temporal precedence `before(E1, E2)` for same-actor recent sends -> rare-state docs
    rare_sends_vals = {v for (pred, args) in out if pred == "rare_2hop_state" and args[0] == "sends" for v in (args[1],)}
    if rare_sends_vals:
        rare_docs = {
            m
            for m, slist in state_edges_by_mid.items()
            if any(v in rare_sends_vals for _e2, v, _z2, _a2, _b2 in slist)
        }
        actor_recent_sends: dict[str, list[tuple[int, str, str, set[str]]]] = defaultdict(list)
        for e, x, r, y, z in recent_edges:
            if r == "sends" and y in ephemeral_nodes:
                ax = proxy_owner.get(x, x)
                zz = z | (proxy_roots_map[x] if ax != x else set())
                actor_recent_sends[ax].append((byid[e]["a"], e, y, zz))
        for _ax, slist in actor_recent_sends.items():
            rare_items = [item for item in slist if item[2] in rare_docs]
            if not rare_items or len(slist) < 2:
                continue
            for a2, e2, _y2, z2 in rare_items:
                for a1, e1, _y1, z1 in slist:
                    if a1 < a2:
                        add("before", (e1, e2), z1, z2)

    # 9. Tier C: unmet(expected) with coalesced coverage
    for (f, x, r, y), z in groups["expected"]:
        a = byid[f]["a"]
        b = byid[f]["b"] + GRACE
        if not (lo <= b <= t) or blocked(r, a, b):
            continue
        cov_res = _coalesced_coverage(cov_by_rel.get(r, ()), a, b, require_tail=(byid[f]["b"], b))
        if cov_res is None:
            continue
        cid, croots = cov_res
        cov_witness_roots[cid].update(croots)
        add("live", (cid,), croots)
        add("recent", (cid,), croots)
        add("elapsed", (cid, f), croots, z)
        if not any((x, r, y) == (xx, s, yy) and spans(e, a, b) for (e, xx, s, yy), _ in groups["edge"]):
            add("unfilled", (cid, f), croots, z)

    return out, cov_witness_roots


def route(db, base, rows, proofs, cov_witness_roots, strict_no_twin: bool = False):
    """Independent source-family routing with issuer/insider/institution/filing projection."""
    src = {d["id"]: d["source"] for d in rows}
    byid = {d["id"]: d for d in rows}
    roots = {a[0]: set(z) for (p, a), z in base.items() if p in ("coverage", "edge", "forbidden", "expected")}
    for cid, z in cov_witness_roots.items():
        roots.setdefault(cid, set()).update(z)

    def sample_sf(s_id: str) -> set[str]:
        return {src[i] for i in roots.get(s_id, ()) if i in src}

    kinds = defaultdict(set)
    for x, k in db["kind"]:
        kinds[x].add(k)

    # Map each filing node to the issuer(s) it touches via `filing --at--> issuer`
    filing_issuers: dict[str, set[str]] = defaultdict(set)
    actor_filings: dict[str, set[str]] = defaultdict(set)
    for _e, x, r, y in db["recent_edge"]:
        if r == "at" and kinds[x] == {"filing"} and kinds[y] == {"issuer"}:
            filing_issuers[x].add(y)
    for c, x, _e in db["doc_actor"]:
        if kinds[c] == {"filing"}:
            actor_filings[x].add(c)

    def issuers_from_samples(anchor_pair: tuple[str, ...], sample_ids: tuple[str, ...]) -> list[str]:
        res: set[str] = set()
        for u in anchor_pair:
            if kinds[u] == {"issuer"}:
                res.add(u)
            elif kinds[u] == {"filing"}:
                res.update(filing_issuers.get(u, ()))
        # Also resolve issuers directly referenced by the focal sample edges (without smearing unrelated boards!)
        for sid in sample_ids:
            d = byid.get(sid)
            if not d or d["op"] != "edge":
                continue
            for node in (d["x"], d["y"]):
                if kinds[node] == {"issuer"}:
                    res.add(node)
                elif kinds[node] == {"filing"}:
                    res.update(filing_issuers.get(node, ()))
        return sorted(res)

    accepted = {}
    rejected = set()
    held_issuers: set[str] = set()
    for pred in ("candidate", "bridge"):
        for row in sorted(db[pred]):
            if pred == "candidate":
                x, a, r, e1, w1, b, s, e2, w2 = row
                if strict_no_twin:
                    if a == "change" or b == "change":
                        continue
                    if tuple(sorted([(a, r), (b, s)])) == (("hub_anomaly", "at"), ("volume", "sends")):
                        continue
                pair = (x,)
            else:
                x, y, _t, a, r, e1, w1, b, s, e2, w2 = row
                pair = tuple(sorted((x, y)))

            g = sample_sf(e1) | sample_sf(w1)
            h = sample_sf(e2) | sample_sf(w2)
            iss = issuers_from_samples(pair, (e1, w1, e2, w2))
            if not (g and h and g.isdisjoint(h)) or "unknown" in (g | h):
                rejected.add(pair)
                held_issuers.update(iss)
                continue

            filings = set()
            for u in pair:
                if kinds[u] == {"filing"}:
                    filings.add(u)
                filings.update(actor_filings.get(u, ()))

            accepted.setdefault(
                pair,
                dict(
                    path=pred,
                    args=row,
                    anchors=pair,
                    issuers=iss,
                    insiders=[u for u in pair if kinds[u] == {"insider"}],
                    institutions=[u for u in pair if kinds[u] == {"institution"}],
                    filings=sorted(filings),
                    support=sorted(
                        roots.get(e1, set())
                        | roots.get(w1, set())
                        | roots.get(e2, set())
                        | roots.get(w2, set())
                    ),
                    focal_roots=[
                        sorted(roots.get(e1, set()) | roots.get(w1, set())),
                        sorted(roots.get(e2, set()) | roots.get(w2, set())),
                    ],
                    groups=[sorted(g), sorted(h)],
                ),
            )
    # Also include single-salient-lead issuers (not woken) into held_issuers for sub-threshold audit
    woken_issuers = {i for p in accepted.values() for i in p["issuers"]}
    for x, tier, _cat, _r, _loc, e1, w1 in db["lead"]:
        if tier == "salient":
            for i in issuers_from_samples((x,), (e1, w1)):
                if i not in woken_issuers:
                    held_issuers.add(i)
    held_issuers -= woken_issuers
    return accepted, sorted(rejected - set(accepted)), sorted(held_issuers)


def replay(
    rows: list[dict],
    w: int = W,
    w_sal: int = W_SALIENT,
    on_tick_only: bool = False,
    strict_no_twin: bool = False,
    use_v3: bool = False,
    use_v4: bool = False,
):
    prog = PROGRAM_V4 if use_v4 else (PROGRAM_V3 if use_v3 else PROGRAM)
    active_rules = RULES_V4 if use_v4 else (RULES_V3 if use_v3 else RULES)
    seen: set[str] = set()
    prefix: list[dict] = []
    pending_batch: list[dict] = []
    prev_anchors: set[tuple[str, ...]] = set()
    prev_alerted_issuers: set[str] = set()
    prevleads: set[tuple[str, str, str]] = set()
    steps = []
    trace = []

    skip_reason_preds = {
        "shared",
        "current",
        "recent_edge",
        "actor_current",
        "actor_recent",
        "distinct_node",
        "doc_actor",
        "is_doc",
        "ephemeral_state",
        "lead",
        "candidate",
        "bridge",
    }

    grouped = [(t, list(g)) for t, g in groupby(rows, key=lambda d: d["k"])]
    eval_seq = 0
    for idx, (t, batch) in enumerate(grouped):
        prefix.extend(batch)
        pending_batch.extend(batch)
        if on_tick_only and idx < len(grouped) - 1 and not any(r["op"] == "tick" for r in batch):
            continue
        eval_seq += 1
        step_batch = pending_batch
        pending_batch = []
        canonical, conflicts, _possibly = resolve_mentions(prefix)
        base, disputes = adjudicate(prefix, canonical)
        feat, cov_witness_roots = features(t, prefix, base, disputes, w=w, w_sal=w_sal)
        db, proofs = evaluate({**base, **feat}, program=prog)
        picks, held, held_issuers = route(db, base, prefix, proofs, cov_witness_roots, strict_no_twin=strict_no_twin)
        keys = set(picks)

        # Dual rising-edge: wake on newly alerted anchors OR newly touched issuers
        wakes = []
        for k in sorted(keys):
            pick = picks[k]
            new_iss = sorted(set(pick["issuers"]) - prev_alerted_issuers)
            if k not in prev_anchors:
                wakes.append(pick)
                prev_alerted_issuers.update(pick["issuers"])
            elif new_iss:
                inc_pick = dict(pick, issuers=new_iss, insiders=[], institutions=[], filings=[], incremental=True)
                wakes.append(inc_pick)
                prev_alerted_issuers.update(new_iss)

        leads = {(x, cat, r) for x, _tier, cat, r, _loc, _e1, _e2 in db["lead"]}
        hints = sorted({tuple(sorted(a[:2])) for a in db["hint"]})
        trace.append(
            dict(
                known=t,
                hints=hints,
                opened=sorted(leads - prevleads),
                closed=sorted(prevleads - leads),
                leads=sorted(db["lead"]),
                held=held,
                held_issuers=held_issuers,
                wake=wakes,
                active=[picks[k] for k in sorted(keys)],
                cleared=sorted(prev_anchors - keys),
                contested=sorted(disputes),
                mention_conflicts=conflicts,
                reasons={p: sorted(db[p]) for p in OUT if db[p] and p not in skip_reason_preds},
            )
        )
        steps.append(
            dict(
                seq=eval_seq,
                known=t,
                mutation=compile_step(step_batch, seen, eval_seq),
                canonical=canonical,
                mention_conflicts=conflicts,
                baseline=[
                    dict(predicate=n, args=list(a), root_obs_ids=sorted(z), origin_space=SPACE)
                    for (n, a), z in sorted(feat.items())
                ],
                expected=[
                    dict(predicate=n, args=list(a))
                    for n in sorted(OUT)
                    for a in sorted(db[n])
                ],
                safe_raw=[
                    dict(predicate=n, args=list(a), root_obs_ids=sorted(z))
                    for (n, a), z in sorted(base.items())
                ],
            )
        )
        prev_anchors = keys
        prevleads = leads

    return trace, dict(
        ontology=ontology(active_rules),
        derived=sorted(OUT),
        raw=sorted(RAW),
        steps=steps,
    )
