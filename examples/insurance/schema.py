"""Erya Insurance Anti-Fraud Blind-Testing Lab v1 schema.

Uses the exact same 14 domain-agnostic controlled relations as examples/poi,
extends ops with MentionLink identity operations (same_as, possibly_same,
cannot_link), and declares stratified Mangle predicates with zero kind leakage.
"""
from pathlib import Path

ROOT = Path(__file__).resolve().parent
TYPES = {"n": "node", "e": "sample", "s": "string"}
KINDS = "person org policy claim encounter artifact value unknown".split()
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
    "cliff_after": "ee",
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
    "shared_secret_anchor": "nnsnee",
    "claim_actor": "nne",
    "collusion_pair": "nnnnnee",
    "ephemeral_state": "nsnnee",
    "rare_claim_pattern": "nsnee",
    "deviation_2hop": "nsnee",
    "burst_submission": "nse",
    "rogue_hub_influx": "nse",
    "cliff_timing": "nnee",
    "unusual_venue": "nsne",
    "unmet_obligation": "nsnee",
    "shared": "nnsnee",
    "hint": "nnssnneeee",
    "lead": "nsssnee",
    "candidate": "nsseessee",
    "bridge": "nnssseessee",
}

SIG = {**RAW, **FEATURE, **OUT}

# Default integer-hour clock (30d baseline = 4x180h = 720h; or compact 4x60 for atomic tests)
W = 60
W_SALIENT = 180
H = 4
GRACE = 5
POLL_GAP = 5
DUTY_CYCLE_MIN = 0.90
WARMTH_MIN_WINDOWS = 2
WARMTH_MIN_EVENTS = 6
CLIFF_WINDOW = 24

RULES = [
    line.strip()
    for line in (ROOT / "rules.mg").read_text(encoding="utf8").splitlines()
    if line.strip() and not line.strip().startswith("#")
]

AUTHOR = {"kind": "USER", "identity_id": "user:admin"}
SPACE = "/insurance"


def ontology():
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
    for i, r in enumerate(RULES, 1):
        h = r.split("(")[0]
        rules.append(
            dict(
                id="ins_%02d" % i,
                head_predicate=h,
                head_arity=len(SIG[h]),
                mangle_clause=r,
                **common,
            )
        )
    return dict(terms=terms, rules=rules)
