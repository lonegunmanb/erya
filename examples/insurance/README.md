# Erya Insurance Anti-Fraud Blind-Testing Lab: Catching Fraud Rings Before Payout with Zero Seeds & Zero LLMs

> **中文版**: [README.zh-CN.md](https://github.com/lonegunmanb/erya/blob/main/examples/insurance/README.zh-CN.md)

## 1. What Is This Experiment Testing?

> **Core Premise**: Modern LLMs already surpass humans in reasoning, but sending every insurance claim and years of billing history directly to an LLM is neither practical nor economical. A sound production system needs a **low-power deterministic reasoning engine** like **[erya](https://github.com/lonegunmanb/erya)** scanning the event firehose in milliseconds — intercepting the tiny fraction of genuinely suspicious claims *before* the automatic payout deadline (`T_payout`, e.g., 48 hours after filing) and only then waking up an LLM or human SIU investigator.

Inspired by [Alibaba Cloud GDB's Insurance Anti-Fraud Use Case](https://help.aliyun.com/zh/gdb/use-cases/insurance-anti-fraud) (backed by IBM's public insurance graph dataset [IBM/analyzing-insurance-claims-using-ibm-db2-graph](https://github.com/IBM/analyzing-insurance-claims-using-ibm-db2-graph)), this benchmark raises the bar substantially:

| Dimension | Alibaba Cloud GDB Tutorial | This `erya` Blind-Testing Lab |
|---|---|---|
| **Known fraud seed** | Requires manually naming a known fraudulent claim (`C4377`) first, then traversing K-hop neighbors | **Zero seeds**: the engine has no idea which claim or policyholder is bad |
| **Precomputed risk scores** | Relies on pre-filled `RISK_SCORE`, `HIGH_RISK`, and offline `similar_claim` edges | **Completely stripped & sealed**: `erya` sees zero risk scores or precomputed similarity edges |
| **Time causality & payout deadline** | Static post-hoc graph query | **Strictly forward-only streaming**; catching a claim 1 hour after `T_payout` scores `0` |
| **Identity resolution & retraction** | Not covered | Exercises `erya`'s native `same_as` alias merging, `cannot_link` twins conflict rollback, and `withdraw` instant alert clearance |

---

## 2. What Does the Streaming Data Look Like?

Every case uses a 10-column timeline CSV (`id,known,at,end,source,op,x,r,y,ref`) across **6 independent physical source families** ([templates/contract.csv](https://github.com/lonegunmanb/erya/blob/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/templates/contract.csv)): `src_policy_core`, `src_claim_intake`, `src_medical_his`, `src_payout_bank`, `src_channel_device`, and `src_external_bureau`.

Here are real snippets from [data/05_shared_payout_ring.csv](https://github.com/lonegunmanb/erya/blob/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/data/05_shared_payout_ring.csv) and [data/02_alias_same_as_merge.csv](https://github.com/lonegunmanb/erya/blob/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/data/02_alias_same_as_merge.csv):

```csv
# Snippet A: Two unrelated policyholders file rare high-tier claims routed to the SAME private bank card n:88
e1,250,250,250,src_claim_intake,edge,n:01,sends,n:31,
e2,250,250,250,src_medical_his,edge,n:31,state,n:51,
e3,250,250,250,src_payout_bank,edge,n:01,uses,n:88,
e4,255,255,255,src_claim_intake,edge,n:02,sends,n:32,
e5,255,255,255,src_medical_his,edge,n:32,state,n:51,
e6,255,255,255,src_payout_bank,edge,n:02,uses,n:88,

# Snippet B: A fraudster uses two aliases (n:01 & n:09) to file overlapping claims; KYC later confirms same_as
e1,250,250,250,src_claim_intake,edge,n:01,sends,n:10,
e2,250,250,250,src_claim_intake,edge,n:09,sends,n:11,
lk,255,255,255,src_external_bureau,same_as,n:01,,n:09,
```

### How `erya` Catches Fraud Without Flagging Innocent Customers
1. **Independent cross-source corroboration (Snippet A)**: At `t=250`, `n:01` files a rare severe claim (`n:51`), but `erya` stays silent — one rare illness could be completely legitimate. At `t=255`, an unrelated stranger `n:02` files a rare claim routed to the *exact same* private bank card `n:88`. Two disjoint systems (`src_medical_his` + `src_payout_bank`) corroborate each other and immediately freeze both claims. Meanwhile, a registered family legally sharing a parent's bank card (`expected(related)`) triggers **0 false alarms** (`06_family_shared_card_exempt.csv`).
2. **Native identity merging & twins rollback (Snippet B)**: Once KYC emits `same_as(n:01, n:09)`, `erya`'s Go kernel (`AppendMentionLink`) canonicalizes both aliases and immediately catches the duplicate claim clash. Conversely, if identical twins are mistakenly linked, a single `cannot_link` safely rolls back the entire component to singletons with **0 false holds** (`03_twins_cannot_link_guard.csv`).

---

## 3. Stress Test: 100% Benign Claims with 7 Real-World Traps (`ctrl-normal-claims`)

An isolated subagent (forbidden from reading `rules.mg` or `engine.py`) generated [cases/ctrl-normal-claims/](https://github.com/lonegunmanb/erya/tree/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/cases/ctrl-normal-claims) (475 rows, 120 entities, **0 fraud**) packing 7 classic false-alarm traps:

| # | Benign Trap | Naive Baseline | `erya` Real Go Kernel Result & Safeguard |
|---|---|---|---|
| **1** | **Chronic dialysis patient** filing regular high-tier claims every window (`n:0001`) | **False-flagged at `t=80`!** | **0 false alarms.** Recognized as a stable chronic history rather than a sudden anomaly. |
| **2** | **Registered family of 3** sharing the father's payout card (`expected(related)` + `cannot_link`) | — | **0 false alarms.** Explicitly exempted by `!expected_now(X, "related", Y)`. |
| **3** | **Winter flu outbreak** (6 unrelated patients filing the same flu code at a public hospital) | — | **0 false alarms.** Population storm breaker disables rarity/similarity when `> 2` actors hit the same code in one window. |
| **4** | **Identical twins** mistakenly linked `same_as` then separated by `cannot_link` | — | **0 false alarms.** `CANNOT_LINK` rolls back the entire component safely in `internal/domain/mentions.go`. |
| **5** | **Hospital billing typo** (rare severe code reversed via `withdraw` 4 hours later) | — | **0 false alarms.** `Tombstone` removes the mistaken diagnosis from all active windows immediately. |
| **6** | **High-volume tertiary hospital** (`n:0050`) | — | **0 false alarms.** Excluded from `private_hub` due to high historical in-degree. |
| **7** | **Out-of-town acute appendicitis** (`n:0015` visits a new hospital, paid to own usual bank card) | — | **0 false alarms.** New venue is Weak (`context`) only; without a corroborating strong anomaly, genuine emergencies pass cleanly. |

**Result: `wake_calls = 0` (`0.0%` false-hold rate across all 7 traps).**

---

## 4. Full Benchmark Results (100% Verified on Real `erya` Go Kernel)

Every run below passed tick-by-tick differential verification against `d:\project\erya/internal/domain` via [native/lab_test.go.overlay](https://github.com/lonegunmanb/erya/blob/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/native/lab_test.go.overlay) (verifying `AppendMentionLink`, `CanonicalByMention`, `Conflicts`, and `SafeFactKeys`):

| Case | Source & Scale | Naive Baseline | `erya` Real Go Kernel Blind Result | False Alarms |
|---|---|---|---|---|
| **7 Atomic Unit Cases** (`data/01..07`) | Waiting period, `same_as` merge, `cannot_link` twins rollback, `withdraw` clearance, shared card, family exempt, flu storm breaker | — | **7/7 PASS** (`2–13ms/tick`) | **0** |
| **[`aliyun-gdb-public`](https://github.com/lonegunmanb/erya/tree/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/cases/aliyun-gdb-public)** | **IBM / Aliyun GDB Public Dataset** (2,884 rows / **1,437 real entities** / 437 ticks; **zero seeds, zero risk scores, zero similarity edges**) | `0` hit | **Only 1 alert across all 1,437 entities — 100% precision hit on ring leader `PH3759` and \$9,987,487 claim `C4377`, 48 hours before payout deadline!** | **0** |
| **[`ctrl-normal-claims`](https://github.com/lonegunmanb/erya/tree/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/cases/ctrl-normal-claims)** | Isolated subagent: 100% benign control (475 rows / 120 entities / 7 traps) | False-flagged dialysis patient | **`wake_calls = 0` (all 7 traps cleanly ignored!)** | **0** (`0.0%`) |
| **[`ring-medical-resale`](https://github.com/lonegunmanb/erya/tree/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/cases/ring-medical-resale)** | Isolated subagent: private clinic resale ring + `same_as` alias duplicate claims (470 rows / 126 entities) | `0/4` (all innocent) | **`100%` claim recall (4/4)**, **`100%` saved payout (\$195,000 / \$195,000)**, **`100%` ring member recall (4/4)**, median lead **`47.5h`** | **0** |

---

## 5. Reproduce It Yourself (3 Minutes)

Requires **Python 3.10+** (standard library only) and **Go**. From `examples/insurance/`:

```bash
cd examples/insurance

# 1. Run 7 atomic unit tests (same_as, cannot_link, withdraw, flu storm breaker, family exemption)
python verify.py

# 2. Differentially verify all 7 atomic cases against the real erya Go kernel
python lab.py --erya ../..

# 3. Run the real IBM/Aliyun public dataset, benign control, and medical-resale fraud ring
python run_case.py run aliyun-gdb-public --erya ../..
python run_case.py run ctrl-normal-claims --erya ../..
python run_case.py run ring-medical-resale --erya ../..
```

See [FINDINGS.md](https://github.com/lonegunmanb/erya/blob/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/FINDINGS.md) for the full scorecard and [rules.mg](https://github.com/lonegunmanb/erya/blob/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/rules.mg) for the complete stratified Mangle ruleset.
