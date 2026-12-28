**English** | [简体中文](https://github.com/lonegunmanb/erya/blob/main/examples/insurance/README.zh-CN.md)

# `erya` Insurance Anti-Fraud Blind-Testing Lab (From v1 Hindsight Audit to v2 Zero-Hindsight Scrub & Multi-Source Completeness Study)

> **Core Premise**: Large language models already surpass humans in reasoning, yet feeding every real-world event stream and historical record directly into an LLM is neither realistic nor economical. We need a low-power deterministic mechanism to filter meaningful signals out of massive, noisy event streams first—and only then wake up an LLM for deep investigation.

---

## 1. What Is `erya`, and What Are We Testing?

**`erya`** is an open-source, low-power, deterministic **ontology knowledge graph and logic reasoning engine** (powered by Google's Mangle Datalog evaluator and an atomic `MentionLink` identity ledger). It requires **zero LLM calls and zero historical fraud training labels**. It watches multi-source operational event streams in real time, parks single-source anomalies silently in a `held` watchlist, and only triggers a `wake`—sending a structured evidence bundle to an upper-layer LLM for clinical chart review—when **two physically disjoint source systems independently corroborate an anomaly**.

Inspired by the [Alibaba Cloud GDB Insurance Anti-Fraud Use Case](https://help.aliyun.com/zh/gdb/use-cases/insurance-anti-fraud) and anchored on the public **US CMS Medicare Inpatient Fraud** dataset ([CMS Medicare Inpatient Fraud](https://github.com/mouadzeghraoui/HEALTHCARE-FRAUD-DETECTION-ANALYSIS/tree/main/Data)), this experiment tests two practical goals:
1. With **zero training and zero LLMs**, do most fraudulent actors generate real-time signals before payout?
2. Among the claims escalated to the LLM for deep review, **do truly fraudulent claims make up the clear majority** (tolerating a minority of benign false alarms that the LLM will clear)?

---

## 2. Honest Post-Mortem: What We Got Wrong in v1 (Hindsight Bias)

Before reporting v2 results, we explicitly document the three hindsight mistakes we caught in our first prototype (`v1`):

1. **Time-Reordering & Artificial Pulse in `adapter_gdb.py`**: v1 moved 2014–2018 small claims *before* 2013 target claim `C4377` to manufacture a quiet baseline, injected `PH3759`'s undated static social edges as a synthetic burst at `t = 265`, and filtered background policyholders on `HIGH_RISK == 0`.
2. **Insurance-Specific Patches & Magic Cliffs**: v1 included a hardcoded `cliff_after` rule (24-hour post-inception claim patch), a magic `<= 4` small-group cliff (tailored to a 4-person synthetic ring), and a hardcoded `Claim -> uses -> Encounter` 2-hop path in `co_signature`.
3. **Shared Authoring Context**: Rules and synthetic datasets were originally built in the same context, risking implicit threshold coupling.

Rather than patching around these flaws, we rebuilt the lab from scratch through **two strictly isolated iterations**.

---

## 3. Iteration 1 (Zero-Hindsight Scrub v2) — Scrubbing All Patches & Blind CMS Holdouts

### How Zero Hindsight Is Enforced
1. **Two-Agent Physical Isolation**: An isolated data subagent (physically forbidden from reading `rules.mg`, `engine.py`, `verify.py`, `lab.py`, `grade.py`) built all converters and synthetic controls.
2. **Strict Monotonic Time & Banned Future Columns**: Static links enter at `t = 0`; all claims replay monotonically by real dates; CMS annual summary columns (`IPAnnual*`, `OPAnnual*`) are strictly banned; payout tiers (`Q90`, `Q98`) are frozen solely from baseline (`t < 2880`).
3. **Pure-Topology Rules & 11 Anti-Overfitting Invariants**: Deleted `cliff_after`, replaced `<= 4` with population-adaptive $K_{\text{group}}$, removed hardcoded 2-hop paths, and passed all **11 invariants** in [verify.py](https://github.com/lonegunmanb/erya/blob/8cbdfdcdab4e3f4568609e661f20aa3aedcedc334e661b7eb14c4dec3273c524/examples/insurance/verify.py) (including strict **prefix causality** and **5-seed random node renaming invariance**, with zero `person`/`org`/`claim` literals in `rules.mg`).
4. **Cross-Domain Zero-Shot Baseline (`poi_v2_zeroshot`)**: Every case is evaluated alongside the **completely unmodified** 62-rule security ruleset from our TV-show experiment ([examples/poi/rules_v2.mg](https://github.com/lonegunmanb/erya/blob/8cbdfdcdab4e3f4568609e661f20aa3aedcedc334e661b7eb14c4dec3273c524/examples/poi/rules_v2.mg)).

### Iteration 1 Results (Frozen Fingerprint `39db3a890f...`, One-Shot Holdouts `State 39` & `State 11`)

| Case ID | Dataset & Scale | Naive Freq Baseline | `poi_v2_zeroshot` (Frozen TV Rules) | `insurance_v2` (36 Pure-Topology Rules) |
| --- | --- | --- | --- | --- |
| **`ctrl-normal-claims-v2`** | 7 benign traps (0 fraud, Go kernel) | — | 6 false wakes | **0 wakes (`0.0%` False Hold Rate)** (`79` held) |
| **`ring-medical-resale-v2`** | 6-member ring + alias (Go kernel) | Org `0/1` (`0%`) | Person `2/6` (`33.3%`, 1 FP)<br>Claim `0/7` | **Person `5/6` (`83.3%`, 0 FP)**<br>**Claim `5/7` (`71.4%`, `100%` prec, `72h` lead)** |
| **`cms-state34-dev`** | Real CMS Medicare (Dev State 34, 16,130 rows) | Org `4/19` (`21.1%`, `6.3%` prec) | Org `10/19` (`52.6%`, `34.5%` prec) | **Org `12/19` (`63.2%`, `34.3%` prec)**<br>**Claim `146/640` (`22.8%`, `$1.83M / 27.4%` saved, `10d` lead)** |
| **`cms-state39-holdout`** | Real CMS Medicare (**One-Shot Holdout 39**, 21,227 rows) | Org `10/40` (`25.0%`, `9.2%` prec) | Org `23/40` (`57.5%`, `35.9%` prec) | **Org `25/40` (`62.5%`, `34.7%` prec)**<br>**Claim `263/652` (`40.3%`, `$3.24M / 47.9%` saved, `10d` lead)** |
| **`cms-state11-holdout`** | Real CMS Medicare (**One-Shot Holdout 11**, 14,182 rows) | Org `3/15` (`20.0%`, `4.3%` prec) | Org `11/15` (`73.3%`, `28.2%` prec) | **Org `11/15` (`73.3%`, `25.0%` prec)**<br>**Claim `191/429` (`44.5%`, `$2.20M / 48.9%` saved, `10d` lead)** |
| **`aliyun-gdb-unbiased`** | IBM / Aliyun GDB unbiased (30,935 rows) | Person `0/183` (`0%`) | 0 wakes | **0 wakes** (confirms zero genuine cross-source signal in raw IBM CSVs) |

### The "Incomplete-Sensor Seesaw" Discovered in Iteration 1
While `erya` caught **62.5%–73.3%** of real fraud hospitals and saved **~48%** of fraudulent payouts 10 days early, raw CMS only has inpatient claims (no bank accounts, no billing devices, no pharmacy, no identity links). Tightening the rules to hard-evidence only (`v2_strict_no_twin`: dropping weak `change` and the trivial `at + sends` twin surge) slashed false alarms (State 34 org precision jumped to **`62.5%`**), but dropped raw CMS org recall to **`20%–26%`**—whereas on multi-source `ring-medical-resale-v2`, the exact same tightened rules preserved **`71.4%` claim recall at `100%` precision**.

---

## 4. Iteration 2 — How Complete Multi-Source Feeds Transform Accuracy

To measure how the **exact same frozen rules** behave when missing operational feeds are present, a second strictly isolated subagent wrote [adapter_cms_enriched.py](https://github.com/lonegunmanb/erya/blob/8cbdfdcdab4e3f4568609e661f20aa3aedcedc334e661b7eb14c4dec3273c524/examples/insurance/adapter_cms_enriched.py), preserving 100% of raw CMS `State 39` and `State 11` rows while adding `src_payout_bank` (clearing bank accounts) and `src_channel_device` (billing terminals) to **all** hospitals:
- **5 Hard Benign Traps on GOOD Hospitals**: legitimate `expected("related")` hospital systems sharing bank+terminal, unregistered benign 3rd-party IT gateways, unregistered benign clearing processors, benign miscodes reversed via 24h `withdraw`, and registered family card sharing;
- **Heterogeneous Fraud Archetypes + 15% Intentional Pure-Stealth Blind Spot**: bad hospitals are split across shell/kickback rings, rogue outside billers, and `same_as` spin-offs, with **~15% (6 in State 39, 2 in State 11) left 100% clean on bank and device feeds** to prevent artificial 100% recall.

### Raw CMS vs Enriched Multi-Source CMS (Same Frozen `v2_strict_no_twin` Rules, Zero Rule Edits)

| State | Sensor Completeness | Fraud Orgs Caught | Fraud Orgs With Any Signal (`wake` + `held`) | Fraud Claims Intercepted | **Bad-Claim Ratio in LLM Review Queue** | Saved Fraud Payout |
| --- | --- | :---: | :---: | :---: | :---: | :---: |
| **`State 39`**<br>(40 bad orgs, 6 pure stealth) | Raw CMS (incomplete) | 9 / 40 (`22.5%`) | — | `9.4%` | `43.3%` | `8.7%` |
| | **Enriched Multi-Source CMS** | **24 / 40 (`60.0%`)** | **34 / 40 (`85.0%`)** | **`27.6%`** | **`60.2%` (majority bad!)** | **`26.2%`** |
| **`State 11`**<br>(15 bad orgs, 2 pure stealth) | Raw CMS (incomplete) | 3 / 15 (`20.0%`) | — | `6.5%` | `41.8%` | `5.8%` |
| | **Enriched Multi-Source CMS** | **12 / 15 (`80.0%`)** | **14 / 15 (`93.3%`)** | **`69.5%`** | **`75.1%` (3 of 4 bad!)** | **`63.6%`** |

*(Under standard `v2_current`, enriched recall reaches **87.5% (35/40)** / **72.2% saved payout** on State 39 and **93.3% (14/15)** / **96.4% saved payout** on State 11.)*

---

## 5. Future Architecture: Combining `erya`, Supervised ML, and LLMs

In a production **The Machine** deployment, these layers complement rather than compete with each other:
1. **Cold-Start Front Line (`erya` + LLM)**: Zero training labels required; intercepts cross-source fraud rings 10 days before payout and feeds structured evidence chains to an LLM (`Cortex`), turning reviewed outcomes into labeled history.
2. **Mature Hybrid Phase (`erya` + XGBoost/Actuarial + LLM)**: Once labeled history accumulates, supervised models targeting pure single-hospital numerical upcoding (the ~10%–15% topological blind spot) plug into `erya` as an additional independent `source_family` (`src_actuarial_ml`), uniting statistical drift and graph topology under one provenance ledger.
3. **Deep Semantic Review (`Cortex` LLM)**: Audits only the high-signal, majority-fraud claim queue instead of scanning every claim in the city.

---

## 6. Reproducing Locally

```powershell
cd d:\project\erya\examples\insurance

# 1. Run all 11 anti-overfitting invariant unit tests
python verify.py

# 2. Run all 9 atomic differential tests on the real erya Go kernel
python lab.py --erya ..\..

# 3. Run isolated blind & enriched cases with poi_v2_zeroshot & naive baseline
python run_case.py run ctrl-normal-claims-v2 --erya ..\.. --zeroshot
python run_case.py run ring-medical-resale-v2 --erya ..\.. --zeroshot
python run_case.py run cms-state39-holdout --zeroshot
python run_case.py run cms-state11-holdout --zeroshot
python run_case.py run cms-state39-enriched --zeroshot
python run_case.py run cms-state11-enriched --zeroshot
```
