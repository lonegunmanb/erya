**English** | [简体中文](https://github.com/lonegunmanb/erya/blob/main/examples/fraud/README.zh-CN.md)

# `erya` Financial Transaction Anti-Fraud Blind-Testing Lab (Zero-Hindsight, Zero-New-Rule Cross-Domain Transfer)

> **Core Premise**: Large language models already surpass humans in reasoning, yet feeding every real-world event stream and historical record directly into an LLM is neither realistic nor economical. We need a low-power deterministic mechanism to filter meaningful signals out of massive, noisy event streams first—and only then wake up an LLM for deep investigation.

---

## 1. What Does This Experiment Test?

Inspired by [Alibaba Cloud GDB's Financial Transaction Fraud Detection Use Case](https://help.aliyun.com/zh/gdb/use-cases/fraud-detection) and using the exact same public real-world e-commerce payment dataset (**IEEE-CIS / Vesta**, natural fraud rate ~`3.5%`), we ran an intentionally strict cross-domain test:

- **Zero New Financial Rules**: We copied the 38 frozen pure-topology rules from our healthcare experiment ([rules.mg](https://github.com/lonegunmanb/erya/blob/ef3b3a1125a65dd15e0daccaec484361eee5de9367ec212a0345904eaa504c01/examples/fraud/rules.mg)) byte-for-byte—alongside the 62 frozen security rules from our TV-show experiment—and ran them on real credit-card streams with **zero edits**.
- **Zero Training, Zero LLMs, 353 Engineered Columns Banned**: Never read `isFraud` before writing the stream; strictly ban all 353 Vesta offline engineered features (`V1..V339`, `C1..C14`, `D2..D15`), mapping only raw sensor fields observable at authorization time.
- **Two-Agent Physical Isolation**: An isolated data subagent (forbidden from reading rules or engine code) sliced 3 continuous 10-day windows (`Day 1..10` dev, `Day 30..39` & `Day 60..69` one-shot holdouts) and built a 7-trap benign payment control (`ctrl-normal-payments`).

---

## 2. Five-Way Comparison Results

### Control Case: 7 High-Pressure Benign Payment Traps (`ctrl-normal-payments`, 0 fraud, real Go kernel)
Includes shared supernodes (`87.0`, `315.0`, `W`, `gmail.com`), 20-buyer flash sale, registered family sharing an iPad, corporate procurement card, international travel on own phone, friendly-fraud dispute retracted via `withdraw`, and same-name collision rolled back via `cannot_link`:

| Method | Benign Transactions Falsely Declined | False Decline Rate |
| --- | :---: | :---: |
| **Alibaba GDB Unpruned Jaccard** | **49 of 81** | **60.5%** |
| Naive Amount + Velocity | 1 of 81 | 1.2% |
| **`erya` (All 3 Frozen Rulesets)** | **0 of 81** | **0.0% (Zero False Declines!)** |

### Real IEEE-CIS One-Shot Holdouts (`Day 30..39` & `Day 60..69`, Zero Rule Edits)

| Holdout Slice | Method | Real Fraud Caught | Total Alerted | Bad-Tx Ratio in LLM Queue | Benign False Declines |
| --- | --- | :---: | :---: | :---: | :---: |
| **`Day 30..39`**<br>(`341` tx, `12` fraud,<br>`3.5%` base rate) | Alibaba GDB Unpruned Jaccard | `12 / 12` | 329 | `3.6%` (`1.04x`) | **317 (`96.4%` FDR; `918k` pairs!)** |
| | Naive Amount + Velocity | `1 / 12` (`8.3%`) | 21 | `4.8%` (`1.35x`) | 20 (`6.1%`) |
| | `poi_v2_zeroshot` (TV rules) | `0 / 12` (`0%`) | 0 | — | 0 (`0.0%`) |
| | **`erya` (`insurance_v2`, 0 edits)** | **`6 / 12` (`50.0%`)**<br>Multi-source `H/C/R/S`: **`6 / 11` (`54.5%`)** | **21** | **`28.6%` (`8.12x` concentration!)** | **15 (`4.6%`)**<br>Single-source `W`: **`0.0%`** |
| **`Day 60..69`**<br>(`334` tx, `16` fraud,<br>`4.8%` base rate) | Alibaba GDB Unpruned Jaccard | `12 / 16` | 311 | `3.9%` (`0.81x`) | **299 (`94.0%` FDR; `1.04M` pairs!)** |
| | Naive Amount + Velocity | `0 / 16` (`0%`) | 1 | `0.0%` | 1 (`0.3%`) |
| | **`erya` (All frozen rulesets)** | **`0 / 16` (`0%`)** | **0** | — | **0 (`0.0%`)** (see honest boundary below) |

---

## 3. Three Plain-English Takeaways

1. **Supernode Pruning Is Non-Negotiable**: Linking every buyer through common countries (`87.0`), zip codes (`315.0`), and product lines (`W`) blew up to **~1 million pairs per slice** and falsely declined **88%–96%** of innocent customers. `erya` eliminated this explosion and kept the 7-trap benign control at **`0.0%` false declines**.
2. **True Cross-Domain Zero-Shot Transfer Worked**: Without writing a single payment rule, `erya` caught **`54.5%` (`6/11`)** of multi-source (`H/C/R/S`) fraud on the never-seen `Day 30` holdout, concentrating the `3.5%` base rate by **`8.12x` (to `28.6%`)** at only `4.6%` false decline rate (while the same-budget velocity baseline caught `0/11` on `H/C/R/S`).
3. **Two Honest Physical Boundaries**:
   - **Single-Source `ProductCD=W` Blind Spot**: Without device telemetry (`train_identity.csv`), `erya`'s disjoint-source gate stays silent (`0.0%` false declines, `0` catches), reproducing the exact same sensor-completeness boundary found in `examples/insurance`.
   - **Why `Day 60` Had `0` Catches**: Blindly hashing only `6%` of accounts quadratically shrank the chance of sampling two colluding cards from the same ring ($0.06^2 = 0.36\%$), leaving isolated single-card frauds in `held`. In production, graph-topology engines should run on **unsampled full streams** so ring edges stay intact.

---

## 4. Reproducing Locally

```powershell
cd d:\project\erya\examples\fraud

# 1. Run all 11 anti-overfitting invariant tests
python verify.py

# 2. Run all 9 atomic differential tests on the real erya Go kernel
python lab.py --erya ..\..

# 3. Run 7-trap benign control (Go kernel) and 3 IEEE-CIS slices (5-way comparison)
python run_case.py run ctrl-normal-payments --erya ..\.. --compare
python run_case.py run ieeecis-day01-dev --compare
python run_case.py run ieeecis-day30-holdout --compare
python run_case.py run ieeecis-day60-holdout --compare
```
