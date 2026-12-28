"""Erya Financial Transaction Anti-Fraud Blind-Testing Lab v2 schema.

Stage 1 uses the exact frozen 38 pure-topology rules copied byte-for-byte from
`examples/insurance/rules.mg` (ZERO new domain rules, ZERO kind literals).
"""
from pathlib import Path

ROOT = Path(__file__).resolve().parent
TYPES = {"n": "node", "e": "sample", "s": "string"}
KINDS = "account tx device merchant endpoint value person unknown".split()
ROLES = (
    "at controls uses contacts sends receives accesses affects "
    "part_of depends_on assigned_to state member_of related"
).split()

RAW = {
    "kind": "ns",
    "functional": "s",
    "different": "nn",
    "edge": "ensn",
    "forbidden": "ensn",
    "expected": "ensn",
    "coverage": "es",
}

FEATURE = {
    "live": "e",
    "recent": "e",
    "overlap": "ee",
    "expected_now": "nsn",
    "ephemeral": "n",
    "exclusive_proxy": "nn",
    "private_hub": "ns",
    "prior_link": "nn",
    "co_signature": "nnee",
    "stable": "nsn",
    "bond": "nsn",
    "unseen": "e",
    "stable_2hop": "nsn",
    "unseen_2hop": "nsn",
    "high_in": "ns",
    "high_out": "ns",
    "small_in": "ns",
    "rare_1hop_state": "n",
    "rare_2hop_state": "sn",
    "missing": "ensn",
    "elapsed": "ee",
    "unfilled": "ee",
}

OUT = {
    "distinct_node": "nn",
    "current": "ensn",
    "recent_edge": "ensn",
    "actor_current": "ensn",
    "actor_recent": "ensn",
    "policy_violation": "nsnee",
    "duplicate_clash": "nsnee",
    "claim_touch_clash": "nsnee",
    "shared_secret_anchor": "nnsnee",
    "doc_shared_endpoint": "nnsnee",
    "doc_actor": "nne",
    "is_doc": "n",
    "collusion_pair": "nnnnnee",
    "ephemeral_state": "nsnnee",
    "rare_doc_pattern": "nsnee",
    "doc_state_anomaly": "nnne",
    "escalation_pair": "nnnee",
    "deviation_2hop": "nsnee",
    "burst_out": "nse",
    "burst_in": "nse",
    "unusual_target": "nsne",
    "unseen_actor_shift": "nsne",
    "unmet_obligation": "nsnee",
    "shared": "nnsnee",
    "hint": "nnssnneeee",
    "lead": "nsssnee",
    "candidate": "nsseessee",
    "bridge": "nnssseessee",
}

SIG = {**RAW, **FEATURE, **OUT}

# Default compact timescale (4x60m baseline); 10-day IEEE-CIS slices pass --window 2880
W = 60
W_SALIENT = 180
H = 4
GRACE = 5
POLL_GAP = 5
DUTY_CYCLE_MIN = 0.90
WARMTH_MIN_WINDOWS = 2
WARMTH_MIN_EVENTS = 6

RULES = [
    line.strip()
    for line in (ROOT / "rules.mg").read_text(encoding="utf8").splitlines()
    if line.strip() and not line.strip().startswith("#")
]

RULES_V3 = [
    line.strip()
    for line in (ROOT / "rules_v3.mg").read_text(encoding="utf8").splitlines()
    if line.strip() and not line.strip().startswith("#")
]

AUTHOR = {"kind": "USER", "identity_id": "user:admin"}
SPACE = "/fraud"


def ontology(rules_list: list[str] | None = None):
    active_rules = RULES if rules_list is None else rules_list
    terms = []
    rules = []
    common = dict(origin_space=SPACE, version=1, lifecycle="ACTIVE")
    for k in TYPES.values():
        if k != "string":
            terms.append(dict(name=k, kind="ENTITY_KIND", **common))
    for n, s in SIG.items():
        terms.append(
            dict(
                name=n,
                kind="PREDICATE",
                roles=[dict(name="arg" + str(i), entity_kind=TYPES[a]) for i, a in enumerate(s)],
                **common,
            )
        )
    for i, r in enumerate(active_rules, 1):
        h = r.split("(")[0]
        rules.append(
            dict(
                id="frd_%02d" % i,
                head_predicate=h,
                head_arity=len(SIG[h]),
                mangle_clause=r,
                **common,
            )
        )
    return dict(terms=terms, rules=rules)
