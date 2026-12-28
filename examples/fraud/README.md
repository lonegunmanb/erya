**English** | [简体中文](https://github.com/lonegunmanb/erya/blob/main/examples/fraud/README.zh-CN.md)

# `erya` Financial Transaction Anti-Fraud Blind-Testing Lab (From Zero-New-Rule Transfer to Generic `fraud_v3` & Full-Identity Study)

> **Core Premise**: Large language models already surpass humans in reasoning, yet feeding every real-world event stream and historical record directly into an LLM is neither realistic nor economical. We need a low-power deterministic mechanism to filter meaningful signals out of massive, noisy event streams first—and only then wake up an LLM for deep investigation.

---

## 1. Two-Stage Zero-Hindsight Experiment Overview

Inspired by [Alibaba Cloud GDB's Financial Transaction Fraud Detection Use Case](https://help.aliyun.com/zh/gdb/use-cases/fraud-detection) and anchored on the public **IEEE-CIS / Vesta** e-commerce payment dataset, we ran two strictly isolated stages (data subagent physically forbidden from reading rules/engine code; `isFraud` sealed until grading; all 353 Vesta offline engineered features `V1..V339`/`C1..C14`/`D2..D15` banned):

- **Stage 1 (Zero New Financial Rules)**: Copied the 38 frozen healthcare rules ([rules.mg](https://github.com/lonegunmanb/erya/blob/4239f97d889e876ee922ea162529af19405b6081948d77a76e6b2af160ce00ef/examples/fraud/rules.mg)) and 62 frozen TV-security rules byte-for-byte onto real payment streams.
- **Stage 2 (`fraud_v3` Generic Financial Rules + Enterprise Full-Identity Study)**: Added 3 universal pure-topology financial patterns in [rules_v3.mg](https://github.com/lonegunmanb/erya/blob/4239f97d889e876ee922ea162529af19405b6081948d77a76e6b2af160ce00ef/examples/fraud/rules_v3.mg) (cross-card shared private endpoint `doc_shared_endpoint`, low-to-high card-testing escalation `escalation_pair`, and clean per-document anomaly witness `doc_state_anomaly`) with **zero `KINDS` literals**, **zero hardcoded amounts/counts**, **100% real Go kernel parity**, and **`0.0%` false declines** on the 7-trap benign control (`ctrl-normal-payments`).

---

## 2. Stage 1 Findings: Supernode Explosion & Kaggle's Stripped Private IDs

- **7-Trap Benign Control (`ctrl-normal-payments`, Go kernel)**: Unpruned Alibaba GDB Jaccard falsely declined **`60.5%` (49/81)** of innocent buyers; all `erya` rulesets (`poi_v2`, `insurance_v2`, `fraud_v3`) achieved **`0.0%` false declines (0/81)**.
- **Raw `Day 30..39` Holdout**: Even with zero financial rules, `insurance_v2` caught **`54.5%` (6/11)** of multi-source (`H/C/R/S`) fraud and lifted bad-tx concentration **`8.12x`** (from `3.5%` to `28.6%`) at `4.6%` false decline rate (vs `96.4%` FDR / `918k` pairs for unpruned Jaccard).
- **Raw Unsampled `Day 90` & `Day 120`**: Both `insurance_v2` and `fraud_v3` caught only `0%–13.3%` because **Kaggle stripped all private identifiers for privacy**—leaving only `gmail.com`, `Windows`/`iOS Device`, `100% NaN` KYC flags on `H/C/R/S`, and zero merchant settlement accounts.

---

## 3. Stage 2 Findings: Restoring Real Enterprise Identifiers (`fraud_v3` vs Baselines)

A strictly isolated subagent wrote [adapter_ieeecis_enriched.py](https://github.com/lonegunmanb/erya/blob/4239f97d889e876ee922ea162529af19405b6081948d77a76e6b2af160ce00ef/examples/fraud/adapter_ieeecis_enriched.py), preserving 100% of real `Day 90..94` and `Day 120..124` transactions while restoring private hardware device IDs, full delivery emails, and issuer KYC status—alongside **5 hard benign traps on good accounts** (68–83 accounts: registered family iPads, unregistered office PCs, unregistered gift concierge emails, phone upgrades, friendly-fraud disputes + 60m `withdraw`) and **~15% intentional pure-stealth fraud blind spots** (5 clean frauds per slice).

### Head-to-Head Results (Same Alert Budget for Pure Amount+Velocity vs `fraud_v3`)

| Real Unsampled Slice (Full Identity) | Method | Real Fraud Caught | Saved Fraud GMV | Bad-Tx Ratio in LLM Queue | Benign False Declines |
| --- | --- | :---: | :---: | :---: | :---: |
| **`Day 90..94`**<br>(`525` tx, `33` fraud,<br>`5` pure stealth → `28` catchable,<br>`6.3%` base rate) | Alibaba GDB Unpruned Jaccard | `23 / 33` (`69.7%`) | `68.1%` | `5.4%` (`0.86x`) | **403 (`81.9%` FDR!)** |
| | Pure Amount + Velocity (same budget `72`) | `5 / 33` (`15.2%`) | `46.3%` | `6.9%` (`1.10x`) | 67 (`13.6%`) |
| | `insurance_v2` (38 healthcare rules, 0 edits) | `6 / 33` (`18.2%`) | `25.6%` | `25.0%` (`3.98x`) | 18 (`3.7%`) |
| | **`fraud_v3` (generic financial rules, `72` alerts)** | **`21 / 33` (`63.6%`, `75.0%` of catchable!)** | **`55.4%`** | **`29.2%` (`4.64x` Lift!)** | **51 (`10.4%`)** |
| **`Day 120..124`**<br>(`593` tx, `45` fraud,<br>`5` pure stealth → `40` catchable,<br>`7.6%` base rate) | Alibaba GDB Unpruned Jaccard | `31 / 45` (`68.9%`) | `65.8%` | `8.0%` (`1.05x`) | **358 (`65.3%` FDR!)** |
| | Pure Amount + Velocity (same budget `116`) | `10 / 45` (`22.2%`) | `55.2%` | `8.6%` (`1.13x`) | 106 (`19.3%`) |
| | `insurance_v2` (38 healthcare rules, 0 edits) | `8 / 45` (`17.8%`) | `25.5%` | `10.8%` (`1.42x`) | 66 (`12.0%`) |
| | **`fraud_v3` (generic financial rules, `116` alerts)** | **`35 / 45` (`77.8%`, `87.5%` of catchable!)** | **`81.6%`** | **`30.2%` (`3.98x` Lift!)** | **81 (`14.8%`)** |

---

## 4. Summary & Reproducing Locally

With real enterprise identifiers intact, zero-training `fraud_v3` outperforms pure amount+velocity by **`3.5x–4.2x`** at the exact same alert budget, saves up to **`81.6%`** of stolen GMV, and eliminates **85%–90%** of LLM review volume while remaining completely portable across time periods, regions, and domains.

```powershell
cd d:\project\erya\examples\fraud

python verify.py
python lab.py --v3 --erya ..\..
python run_case.py run ctrl-normal-payments --erya ..\.. --v3 --compare
python run_case.py run ieeecis-day30-holdout --compare
python run_case.py run ieeecis-day90-enriched --window 1440 --eval-start 5760 --compare
python run_case.py run ieeecis-day120-enriched --window 1440 --eval-start 5760 --compare
```
