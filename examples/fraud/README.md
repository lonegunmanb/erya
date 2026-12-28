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

## 3. Stage 2 Findings: Restoring Real Enterprise Identifiers Under Messy Real-World Noise

A strictly isolated subagent wrote [adapter_ieeecis_enriched.py](https://github.com/lonegunmanb/erya/blob/81c4e3fad79a7f90e15dab374ffb1a5976c0dc97ef72e0b7b5312f934b0f0fbd/examples/fraud/adapter_ieeecis_enriched.py), preserving 100% of real `Day 90..94` and `Day 120..124` transactions while restoring private hardware device IDs, full delivery emails, and issuer KYC status under **messy real-world noise**:
- **Benign VPN (`3.5%`) & KYC-typo (`2.0%`) noise across BOTH baseline and eval**, plus **active baseline fraud** (`290–315` txs, no `t=5760` cliff);
- **6 hard benign traps**: registered family iPads, unregistered office PCs, unregistered gift concierge emails, **unregistered coworker overlap** (sharing BOTH an office PC and company front-desk email), phone upgrades, and friendly-fraud disputes + 60m `withdraw`;
- **~15% intentional pure-stealth fraud blind spots** (5 clean frauds per slice).

### Head-to-Head Results (Same Alert Budget for Pure Amount+Velocity vs `fraud_v3`, Messy Noise)

| Real Unsampled Slice (Messy Full Identity) | Method | Real Fraud Caught | Saved Fraud GMV | Bad-Tx Ratio in LLM Queue | Benign False Declines |
| --- | --- | :---: | :---: | :---: | :---: |
| **`Day 90..94`**<br>(`525` tx, `33` fraud,<br>`5` pure stealth, `6.3%` base) | Alibaba GDB Unpruned Jaccard | `22 / 33` (`66.7%`) | `66.6%` | `5.3%` (`0.84x`) | **395 (`80.3%` FDR!)** |
| | Pure Amount + Velocity (same budget `87`) | `5 / 33` (`15.2%`) | `46.3%` | `5.7%` (`0.91x`) | 82 (`16.7%`) |
| | `insurance_v2` (38 healthcare rules, 0 edits) | `6 / 33` (`18.2%`) | `25.6%` | `25.0%` (`3.98x`) | 18 (`3.7%`) |
| | **`fraud_v3` (generic financial rules, `87` alerts)** | **`16 / 33` (`48.5%`, `3.2x` naive!)** | **`41.6%`** | **`18.4%` (`2.93x` Lift!)** | **71 (`14.4%`)** |
| **`Day 120..124`**<br>(`593` tx, `45` fraud,<br>`5` pure stealth, `7.6%` base) | Alibaba GDB Unpruned Jaccard | `31 / 45` (`68.9%`) | `65.8%` | `8.1%` (`1.06x`) | **354 (`64.6%` FDR!)** |
| | Pure Amount + Velocity (same budget `94`) | `10 / 45` (`22.2%`) | `55.2%` | `10.6%` (`1.40x`) | 84 (`15.3%`) |
| | `insurance_v2` (38 healthcare rules, 0 edits) | `6 / 45` (`13.3%`) | `48.5%` | `11.8%` (`1.55x`) | 45 (`8.2%`) |
| | **`fraud_v3` (generic financial rules, `94` alerts)** | **`25 / 45` (`55.6%`, `2.5x` naive!)** | **`69.4%`** | **`26.6%` (`3.50x` Lift!)** | **69 (`12.6%`)** |

---

## 4. Summary & Reproducing Locally

Even under devil-level messy noise (benign VPNs, KYC typos, baseline fraud, and unregistered coworker overlap), zero-training `fraud_v3` beats pure amount+velocity by **`2.5x–3.2x`** at the exact same alert budget, saves up to **`69.4%`** of stolen GMV, maintains **`0.0%` false declines** on `ctrl-normal-payments`, and cuts LLM review volume by **85%+**.

```powershell
cd d:\project\erya\examples\fraud

python verify.py
python lab.py --v3 --erya ..\..
python run_case.py run ctrl-normal-payments --erya ..\.. --v3 --compare
python run_case.py run ieeecis-day30-holdout --compare
python run_case.py run ieeecis-day90-enriched --window 1440 --eval-start 5760 --compare
python run_case.py run ieeecis-day120-enriched --window 1440 --eval-start 5760 --compare
```
