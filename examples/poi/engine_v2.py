"""Reference interpreter and epistemic-tier feature engine for Erya-POI-Lab v2.

Supports stratified negation (!pred(...)), string literal matching, 3-tier
coverage/warmth admission, coalesced duty-cycle coverage, 2-hop ephemeral
record state tracking, exclusive proxy attribution, rarity, and dual-witness
independent-source routing.
"""
from __future__ import annotations

import re
from collections import defaultdict
from itertools import groupby

from engine import adjudicate, compile_step, read  # reuse v1 CSV reader & ledger compiler
from schema_v2 import (
    DUTY_CYCLE_MIN,
    FEATURE,
    GRACE,
    H,
    OUT,
    POLL_GAP,
    RAW,
    RULES,
    SIG,
    SPACE,
    W,
    W_SALIENT,
    WARMTH_MIN_EVENTS,
    WARMTH_MIN_WINDOWS,
    ontology,
)

__all__ = ["read", "replay_v2", "evaluate_v2", "features_v2", "route_v2"]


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


def parse_v2(line: str):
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


PROGRAM_V2 = [parse_v2(r) for r in RULES]


def _is_lit(tok: str) -> bool:
    return len(tok) >= 2 and tok[0] == '"' and tok[-1] == '"'


def _lit_val(tok: str) -> str:
    return tok[1:-1]


def evaluate_v2(facts: dict[tuple[str, tuple[str, ...]], set[str]]):
    proofs = {k: set(v) for k, v in facts.items()}
    db: dict[str, set[tuple[str, ...]]] = defaultdict(set)
    for name, args in facts:
        db[name].add(args)

    # Rules in rules_v2.mg are ordered in stratified evaluation order.
    for (head, h_vs), pos_terms, neg_terms, neqs in PROGRAM_V2:
        rows = [{}]
        for name, cols in pos_terms:
            if not rows:
                break
            bound_vars = set(rows[0].keys())
            lit_checks = [(i, _lit_val(c)) for i, c in enumerate(cols) if _is_lit(c)]
            var_joins = [(i, c) for i, c in enumerate(cols) if not _is_lit(c) and c in bound_vars]
            # Also handle repeated variable within the same atom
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
            if any((_lit_val(a) if _is_lit(a) else d[a]) == (_lit_val(b) if _is_lit(b) else d[b]) for a, b in neqs):
                continue
            if any(
                tuple(_lit_val(c) if _is_lit(c) else d[c] for c in cols) in db[name]
                for name, cols in neg_terms
            ):
                continue
            val = tuple(_lit_val(v) if _is_lit(v) else d[v] for v in h_vs)
            db[head].add(val)
            refs = set()
            for name, cols in pos_terms:
                atom_args = tuple(_lit_val(c) if _is_lit(c) else d[c] for c in cols)
                refs.update(proofs.get((name, atom_args), ()))
            proofs.setdefault((head, val), set()).update(refs)

    return db, proofs


def _coalesced_coverage(cov_items, a: int, b: int, require_tail: tuple[int, int] | None = None):
    """Coalesce segmented coverage certificates over closed interval [a, b].

    Returns (anchor_sample_id, combined_root_ids) if duty cycle >= 0.90 and
    inter-segment gaps <= POLL_GAP (and optional tail intersection holds).
    """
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

    # Deterministic witness: largest original right endpoint, tie-break by smallest cid
    anchor_cid = max(clipped, key=lambda x: (x[2], "" if not x[3] else ""))[3]
    best_cb = max(x[2] for x in clipped)
    anchor_cid = min(x[3] for x in clipped if x[2] == best_cb)
    combined_roots = set().union(*(x[4] for x in clipped))
    return anchor_cid, combined_roots


def features_v2(t: int, rows: list[dict], base: dict, disputes: set):
    """Compute v2 epistemic-tier BaselineFacts strictly from visible prefix <= t."""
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

    lo = t - W + 1
    lo_sal = t - W_SALIENT + 1
    hist_lo = lo - H * W
    hist_hi = lo - 1

    # 1. Active edges in fast (60m) and slow (180m) windows, plus 4 historical 60m bins
    bins = [defaultdict(set) for _ in range(H + 1)]
    live_edges = []
    recent_edges = []
    node_recent_samples = defaultdict(list)  # node -> [(sample_id, roots)]
    node_hist_roots = defaultdict(set)  # node -> roots of edges strictly before lo
    node_active_hist_bins = defaultdict(lambda: [False] * H)  # (node, rel) -> [bool]*H
    rel_hist_bins_events = defaultdict(lambda: [set() for _ in range(H)])  # rel -> [set(root_ids)]*H

    for (e, x, r, y), z in groups["edge"]:
        d = byid[e]
        for j in range(H + 1):
            if spans(e, lo - j * W, t - j * W):
                bins[j][x, r, y].update(z)
                if j >= 1:
                    node_active_hist_bins[x, r][j - 1] = True
                    rel_hist_bins_events[r][j - 1].update(z)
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
            node_recent_samples[y].append((e, z))

    # Also mark active forbidden / expected / coverage samples for live/recent & overlap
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

    # 2. Overlap facts for all recent samples sharing at least one endpoint node
    seen_ov = set()
    for items in node_recent_samples.values():
        m = len(items)
        for i in range(m):
            e1, z1 = items[i]
            for j in range(i + 1, m):
                e2, z2 = items[j]
                if e1 == e2:
                    continue
                pair = (e1, e2) if e1 < e2 else (e2, e1)
                if pair in seen_ov:
                    continue
                if intervals_overlap(e1, e2):
                    seen_ov.add(pair)
                    add("overlap", (e1, e2), z1, z2)
                    add("overlap", (e2, e1), z1, z2)

    # 3. Ephemeral nodes (zero edges strictly before their first window, i.e., before lo_sal or before current window)
    # Specifically: a node M appearing in recent_edges that had NO edges strictly before lo_sal
    # (and for edges inside [lo, t], no edges before lo) is structurally an ephemeral record/event node.
    node_first_seen_a = {}
    node_recent_roots = defaultdict(set)
    for (e, x, r, y), z in groups["edge"]:
        a = byid[e]["a"]
        for u in (x, y):
            if u not in node_first_seen_a or a < node_first_seen_a[u]:
                node_first_seen_a[u] = a
    for e, x, r, y, z in recent_edges:
        node_recent_roots[x].update(z)
        node_recent_roots[y].update(z)
    ephemeral_nodes = set()
    for u, z in node_recent_roots.items():
        if u not in node_hist_roots and node_first_seen_a.get(u, t) >= lo_sal:
            # Must appear only after baseline started (t >= W) so cold-start baseline nodes aren't all ephemeral
            if lo > 0:
                ephemeral_nodes.add(u)
                add("ephemeral", (u,), z)

    # 4. Exclusive proxy assets from historical baseline (t < lo)
    proxy_rels = {"controls", "assigned_to", "uses"}
    hist_incoming_actors = defaultdict(set)  # D -> set of X linking to D before lo
    hist_proxy_links = defaultdict(lambda: defaultdict(set))  # D -> X -> roots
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

    # 5. Historical prior_link(X, Y) in [hist_lo, hist_hi] (direct 1-hop or shared ephemeral node)
    hist_direct = defaultdict(set)  # (u, v) -> roots
    hist_node_by_mid = defaultdict(list)  # mid -> [(actor, roots)]
    for (e, x, r, y), z in groups["edge"]:
        if spans(e, hist_lo, hist_hi):
            ax = proxy_owner.get(x, x)
            ay = proxy_owner.get(y, y)
            if ax != ay:
                hist_direct[ax, ay].update(z)
                hist_direct[ay, ax].update(z)
            hist_node_by_mid[y].append((ax, z))
    for (u, v), z in hist_direct.items():
        add("prior_link", (u, v), z)
    for mid, lst in hist_node_by_mid.items():
        if len(lst) <= 4:  # avoid O(n^2) explosion on public hubs; hubs aren't personal prior links
            for i in range(len(lst)):
                u, z1 = lst[i]
                for j in range(i + 1, len(lst)):
                    v, z2 = lst[j]
                    if u != v:
                        add("prior_link", (u, v), z1, z2)
                        add("prior_link", (v, u), z1, z2)

    # 6. Helper: channel warmth (Tier B)
    def is_warm(r: str) -> bool:
        b_ev = rel_hist_bins_events.get(r)
        if not b_ev:
            return False
        active_wins = sum(1 for s in b_ev if s)
        total_roots = len(set().union(*b_ev))
        return active_wins >= WARMTH_MIN_WINDOWS and total_roots >= WARMTH_MIN_EVENTS

    hist = bins[1:]
    now = bins[0]

    # 7. small_in (deduplicated by distinct source subjects in current 60m window)
    incoming_subjects = defaultdict(lambda: defaultdict(set))  # (y, r) -> x -> roots
    for (x, r, y), z in now.items():
        incoming_subjects[y, r][x].update(z)
    for (y, r), subj_map in incoming_subjects.items():
        if 2 <= len(subj_map) <= 3:
            add("small_in", (y, r), *subj_map.values())

    # 8. Tier A (zero coverage) & Tier B (warmth quorum) 1-hop baseline stats
    all_rels = {r for b in bins for _, r, _ in b}
    for r in all_rels:
        if blocked(r, hist_lo, hist_hi):
            continue
        sets = [{(x, y) for x, s, y in b if s == r} for b in hist]
        old = set().union(*sets)
        inter = set.intersection(*sets) if sets else set()

        # Tier A: stable(X, R, Y) — zero coverage required
        for x, y in inter:
            zz = set().union(*(b[x, r, y] for b in hist))
            add("stable", (x, r, y), zz)
            # Tier B: bond requires warmth on r
            if is_warm(r) and x != y and sum(a == x or b == y for a, b in old) == 1:
                add("bond", (x, r, y), zz)
            # Tier C: missing(C, X, R, Y) requires coalesced coverage over [lo, t]
            if (x, y) not in now and not blocked(r, lo, t):
                cov_res = _coalesced_coverage(cov_by_rel.get(r, ()), lo, t)
                if cov_res is not None:
                    cid, croots = cov_res
                    cov_witness_roots[cid].update(croots)
                    add("live", (cid,), croots)
                    add("recent", (cid,), croots)
                    add("missing", (cid, x, r, y), croots)

        # Tier B: unseen(E) for recent edges when actor has >= 2 historical windows active in r (or overall baseline history)
        for e, x, s, y, z in recent_edges:
            if s != r:
                continue
            if (x, y) not in old:
                owner = proxy_owner.get(x, x)
                # Actor or owner must have historical presence (prevents cold-start noise)
                actor_hist_wins = sum(node_active_hist_bins.get((x, r), ()))
                if actor_hist_wins >= 2 or owner in node_hist_roots or x in node_hist_roots:
                    hist_proof = node_hist_roots.get(x) or node_hist_roots.get(owner) or z
                    add("unseen", (e,), z, hist_proof)

        # Tier B: high_in / high_out (channel warmth + deduplicated distinct peers)
        if is_warm(r):
            warm_proof = set().union(*rel_hist_bins_events[r])
            # high_in
            for y in {yy for _, s, yy in now if s == r}:
                mx = max(sum(1 for _, yy in bset if yy == y) for bset in sets)
                cur_peers = {xx for xx, s, yy in now if s == r and yy == y}
                if len(cur_peers) >= max(3, mx + 2, 2 * mx):
                    matched = [now[xx, r, y] for xx in cur_peers]
                    add("high_in", (y, r), warm_proof, *matched)
            # high_out (including exclusive proxy edges attributed to owner)
            now_out = defaultdict(lambda: defaultdict(set))
            for (x, s, y), z in now.items():
                if s != r:
                    continue
                ax = proxy_owner.get(x, x)
                now_out[ax][y].update(z)
                if ax != x:
                    now_out[ax][y].update(proxy_roots_map[x])
            for ax, peer_map in now_out.items():
                mx = max(
                    len({yy for xx, yy in bset if proxy_owner.get(xx, xx) == ax})
                    for bset in sets
                )
                if len(peer_map) >= max(3, mx + 2, 2 * mx):
                    add("high_out", (ax, r), warm_proof, *peer_map.values())

    # 9. Tier A/B 2-hop ephemeral record state stats & Population Long-Tail Rarity
    # Collect all (actor, rel, mid, val, roots, a, b) across history + recent
    state_edges_by_mid = defaultdict(list)  # mid -> [(e2, val, roots, a, b)]
    for (e2, m, r2, v), z2 in groups["edge"]:
        if r2 == "state":
            d2 = byid[e2]
            state_edges_by_mid[m].append((e2, v, z2, d2["a"], d2["b"]))

    hist_2hop_bins = [defaultdict(set) for _ in range(H)]  # j -> (actor, r, v) -> roots
    hist_2hop_actors = defaultdict(lambda: defaultdict(set))  # r -> v -> set(actor)
    hist_2hop_total_roots = defaultdict(set)  # r -> set(roots)
    hist_2hop_v_roots = defaultdict(lambda: defaultdict(set))  # r -> v -> set(roots)
    hist_2hop_win_roots = defaultdict(lambda: [set() for _ in range(H)])  # r -> [set(roots)]*H
    cur_2hop_actors = defaultdict(lambda: defaultdict(set))  # r -> v -> set(actor)
    cur_2hop_roots = defaultdict(lambda: defaultdict(set))  # r -> v -> set(roots)
    actor_hist_2hop_wins = defaultdict(lambda: [False] * H)  # (actor, r) -> [bool]*H
    actor_hist_2hop_vals = defaultdict(set)  # (actor, r) -> set(v)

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
                wl, wh = lo - j * W, t - j * W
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

    # Emit stable_2hop & unseen_2hop
    for r1 in set(hist_2hop_total_roots) | set(cur_2hop_actors):
        # stable_2hop: present in >= 2 historical windows (or all 4 if dense; >=2 handles normal bi-hourly POS spend)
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

    # Emit rare_2hop_state(R, V)
    for r1, v_map in cur_2hop_actors.items():
        b_ev = hist_2hop_win_roots.get(r1, [])
        active_wins = sum(1 for s in b_ev if s)
        total_hist = len(hist_2hop_total_roots.get(r1, ()))
        if active_wins < 2 or total_hist < 4:
            continue
        # Require a dominant baseline state (>= 60% of historical events) so noisy multi-value channels don't false-fire
        max_v_share = max((len(s) / total_hist for s in hist_2hop_v_roots[r1].values()), default=0.0)
        if max_v_share < 0.60:
            continue
        for v, cur_actors in v_map.items():
            hist_act_cnt = len(hist_2hop_actors[r1].get(v, ()))
            hist_share = len(hist_2hop_v_roots[r1].get(v, ())) / total_hist
            if hist_act_cnt <= 1 and hist_share < 0.05 and len(cur_actors) <= 2:
                add("rare_2hop_state", (r1, v), hist_2hop_total_roots[r1], cur_2hop_roots[r1][v])

    # Emit rare_1hop_state(V) (for acute incidents / direct state values like homicide CAD or account overdraft)
    hist_1hop_actors = defaultdict(set)  # v -> set(subj)
    hist_1hop_v_roots = defaultdict(set)
    hist_1hop_total_roots = set()
    hist_1hop_win_roots = [set() for _ in range(H)]
    cur_1hop_actors = defaultdict(set)
    cur_1hop_roots = defaultdict(set)

    for (e, x, r, v), z in groups["edge"]:
        if r != "state":
            continue
        d = byid[e]
        for j in range(1, H + 1):
            wl, wh = lo - j * W, t - j * W
            if d["a"] <= wh and d["b"] >= wl:
                hist_1hop_actors[v].add(x)
                hist_1hop_v_roots[v].update(z)
                hist_1hop_total_roots.update(z)
                hist_1hop_win_roots[j - 1].update(z)
        if d["a"] <= t and d["b"] >= lo_sal:
            cur_1hop_actors[v].add(x)
            cur_1hop_roots[v].update(z)

    active_1hop_wins = sum(1 for s in hist_1hop_win_roots if s)
    total_1hop = len(hist_1hop_total_roots)
    if active_1hop_wins >= 2 and total_1hop >= 4:
        max_1hop_share = max((len(s) / total_1hop for s in hist_1hop_v_roots.values()), default=0.0)
        if max_1hop_share >= 0.50:
            for v, cur_actors in cur_1hop_actors.items():
                hist_act_cnt = len(hist_1hop_actors.get(v, ()))
                hist_share = len(hist_1hop_v_roots.get(v, ())) / total_1hop
                if hist_act_cnt <= 1 and hist_share < 0.05 and len(cur_actors) <= 2:
                    add("rare_1hop_state", (v,), hist_1hop_total_roots, cur_1hop_roots[v])

    # 10. Tier C: unmet(expected) with coalesced coverage over [a, b + GRACE]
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


def route_v2(db, base, rows, proofs, cov_witness_roots):
    """Dual-witness independent source-family routing for v2 candidate/bridge."""
    src = {d["id"]: d["source"] for d in rows}
    roots = {a[0]: set(z) for (p, a), z in base.items() if p in ("coverage", "edge", "forbidden", "expected")}
    for cid, z in cov_witness_roots.items():
        roots.setdefault(cid, set()).update(z)

    def sample_sf(s_id: str) -> set[str]:
        return {src[i] for i in roots.get(s_id, ()) if i in src}

    kinds = defaultdict(set)
    for x, k in db["kind"]:
        kinds[x].add(k)

    accepted = {}
    rejected = set()
    for pred in ("candidate", "bridge"):
        for row in sorted(db[pred]):
            if pred == "candidate":
                x, a, r, e1, w1, b, s, e2, w2 = row
                pair = (x,)
            else:
                x, y, _t, a, r, e1, w1, b, s, e2, w2 = row
                pair = tuple(sorted((x, y)))

            g = sample_sf(e1) | sample_sf(w1)
            h = sample_sf(e2) | sample_sf(w2)
            if not (g and h and g.isdisjoint(h)) or "unknown" in (g | h):
                rejected.add(pair)
                continue

            accepted.setdefault(
                pair,
                dict(
                    path=pred,
                    args=row,
                    anchors=pair,
                    people=[u for u in pair if kinds[u] == {"person"}],
                    support=sorted(proofs[pred, row]),
                    focal_roots=[
                        sorted(roots.get(e1, set()) | roots.get(w1, set())),
                        sorted(roots.get(e2, set()) | roots.get(w2, set())),
                    ],
                    groups=[sorted(g), sorted(h)],
                ),
            )
    return accepted, sorted(rejected - set(accepted))


def replay_v2(rows: list[dict]):
    seen = set()
    prefix = []
    previous = set()
    prevleads = set()
    steps = []
    trace = []

    skip_reason_preds = {
        "shared",
        "current",
        "recent_edge",
        "actor_current",
        "actor_recent",
        "target_of",
        "distinct_node",
        "ephemeral_state_live",
        "ephemeral_state_recent",
        "probe_emit_edge",
        "probe_target_edge",
        "active_locus",
        "same_scene_echo",
        "lead",
        "candidate",
        "bridge",
    }

    for seq, (t, g) in enumerate(groupby(rows, key=lambda d: d["k"]), 1):
        batch = list(g)
        prefix.extend(batch)
        base, disputes = adjudicate(prefix)
        feat, cov_witness_roots = features_v2(t, prefix, base, disputes)
        db, proofs = evaluate_v2({**base, **feat})
        picks, held = route_v2(db, base, prefix, proofs, cov_witness_roots)
        keys = set(picks)
        leads = {(x, cat, r) for x, _tier, cat, r, _loc, _e1, _e2 in db["lead"]}
        hints = sorted({tuple(sorted(a[:2])) for a in db["hint"]})
        trace.append(
            dict(
                known=t,
                hints=hints,
                opened=sorted(leads - prevleads),
                closed=sorted(prevleads - leads),
                leads=sorted(db["lead"]),
                lead_support=[
                    dict(args=v, roots=sorted(proofs["lead", v])) for v in sorted(db["lead"])
                ],
                held=held,
                wake=[picks[k] for k in sorted(keys - previous)],
                active=[picks[k] for k in sorted(keys)],
                cleared=sorted(previous - keys),
                contested=sorted(disputes),
                reasons={
                    p: sorted(db[p])
                    for p in OUT
                    if db[p] and p not in skip_reason_preds
                },
            )
        )
        steps.append(
            dict(
                seq=seq,
                known=t,
                mutation=compile_step(batch, seen, seq),
                baseline=[
                    dict(
                        predicate=n,
                        args=a,
                        root_obs_ids=sorted(z),
                        origin_space=SPACE,
                    )
                    for (n, a), z in sorted(feat.items())
                ],
                expected=[
                    dict(predicate=n, args=a)
                    for n in sorted(OUT)
                    for a in sorted(db[n])
                ],
                safe_raw=[
                    dict(predicate=n, args=a, root_obs_ids=sorted(z))
                    for (n, a), z in sorted(base.items())
                ],
            )
        )
        previous = keys
        prevleads = leads

    return trace, dict(
        ontology=ontology(),
        derived=sorted(OUT),
        raw=sorted(RAW),
        steps=steps,
    )
