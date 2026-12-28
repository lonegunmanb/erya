# Findings — Erya Financial Transaction Anti-Fraud Lab v2 (Zero-Hindsight, Zero-New-Rule Cross-Domain Transfer)

- **Frozen `design_fraud_v2` fingerprint**: `61b1fdb525290040eb29906f568a1385a32e873901035670109e73ab130691b4`
- **Ruleset (`examples/fraud/rules.mg`)**: **Byte-for-byte copy** of `examples/insurance/rules.mg` (SHA-256 `9a6d4779509abab8bb5a6a2d303767b0213365cddaf2ff900088a0cd4668f91b`, **0 new financial rules**, **0 `KINDS` literals**)
- **Anti-Overfitting Invariants (`python verify.py`)**: **11 / 11 PASS** (supernode immunity on `87.0`/`315.0`/`W`, 6-card burner-device ring + incremental 2nd tx, ATO device+KYC block, roaming exempt, `same_as` clash, `cannot_link` rollback, `withdraw` 0-latency unlock, 18-buyer flash-sale storm breaker, `copy` hearsay held, strict prefix causality, 5-seed random node renaming invariance)
- **Real `erya` Go Kernel Differential Parity (`go test -overlay ./internal/domain`)**:
  - **9 / 9** atomic scenarios (`data/01..09`): **100% exact parity** (`0` mismatches)
  - **`ctrl-normal-payments`** (1,713 rows, 7 benign traps): **100% exact parity** (`0` false declines, `0.0%` FDR)

---

## 1. Strict Zero-Hindsight Protocol Enforced

1. **Zero New Rules**: Stage 1 ran the frozen `examples/insurance/rules.mg` (38 pure-topology rules) and `examples/poi/rules_v2.mg` (62 security rules) verbatim on IEEE-CIS payment streams without adding a single payment-specific rule.
2. **Two-Agent Physical Isolation**: An isolated data subagent (forbidden from reading `rules.mg`, `engine.py`, `verify.py`, `lab.py`, `grade.py`, or `examples/insurance/**`) downloaded IEEE-CIS directly from HuggingFace, banned all 353 Vesta engineered columns (`C1..C14`, `D2..D15`, `V1..V339`), stripped `isFraud` before stream generation, applied blind `sha256(uid)` sampling (`6%` bucket) across 3 continuous 10-day windows (`Day 1..10` dev, `Day 30..39` & `Day 60..69` one-shot holdouts), and froze `Q90`/`Q98` amount tiers strictly from each slice's 8-day baseline.
3. **Slot-Localized `overlap` Indexing**: Prevented $O(N^2)$ supernode explosion on `addr2=87.0`, `addr1=315.0`, `ProductCD=W`, and `gmail.com` while maintaining 100% mathematical equivalence with the real Go kernel.

---

## 2. Five-Way Comparison Across All 4 Isolated Cases

| Case (Rows / Eval Tx / Fraud) | Competitor | Fraud Caught (`Pre-Settle`) | Alerted Tx | Bad-Tx Ratio (`Lift`) | Benign False Declines (`FDR`) | Notes |
| --- | --- | :---: | ---: | :---: | :---: | --- |
| **`ctrl-normal-payments`**<br>(`1,713` rows / `81` eval / `0` fraud, Go kernel) | 1. `aliyun_gdb_raw_jaccard` | `0 / 0` | 49 | `0.0%` | **49 (`60.5%`)** | `3,278` raw supernode pairs |
| | 2. `naive_amount_velocity` | `0 / 0` | 1 | `0.0%` | 1 (`1.2%`) | — |
| | 3. `poi_v2_zeroshot` | `0 / 0` | **0** | — | **0 (`0.0%`)** | — |
| | 4. `insurance_v2_zeroshot` | `0 / 0` | **0** | — | **0 (`0.0%`)** | All 7 traps cleanly passed |
| | 5. `insurance_v2_strict_no_twin` | `0 / 0` | **0** | — | **0 (`0.0%`)** | All 7 traps cleanly passed |
| **`ieeecis-day01-dev`**<br>(`17,214` rows / `357` eval / `6` fraud, `1.68%` base) | 1. `aliyun_gdb_raw_jaccard` | `6 / 6` (`100%`) | 316 | `1.9%` (`1.13x`) | **310 (`88.3%`)** | **`1,121,157` raw pairs**; `98.7%` FDR on `W` |
| | 2. `naive_amount_velocity` | `1 / 6` (`16.7%`) | 34 | `2.9%` (`1.75x`) | 33 (`9.4%`) | `0/4` on multi-source `H/C/R/S` |
| | 3. `poi_v2_zeroshot` | `0 / 6` (`0%`) | 0 | — | 0 (`0.0%`) | Too conservative without `private_hub` |
| | 4–5. `insurance_v2` (open & strict) | `1 / 6` (`16.7%`) | 34 | `2.9%` (`1.75x`) | 33 (`9.4%`) | `38.1%` GMV saved; `25.0%` bad ratio on `W` |
| **`ieeecis-day30-holdout`**<br>(**One-Shot**, `15,406` rows / `341` eval / `12` fraud, `3.52%` base) | 1. `aliyun_gdb_raw_jaccard` | `12 / 12` (`100%`) | 329 | `3.6%` (`1.04x`) | **317 (`96.4%`)** | **`918,415` raw pairs**; `100.0%` FDR on `W` |
| | 2. `naive_amount_velocity` | `1 / 12` (`8.3%`) | 21 | `4.8%` (`1.35x`) | 20 (`6.1%`) | `0/11` on multi-source `H/C/R/S` |
| | 3. `poi_v2_zeroshot` | `0 / 12` (`0%`) | 0 | — | 0 (`0.0%`) | — |
| | 4–5. `insurance_v2` (open & strict) | **`6 / 12` (`50.0%`)**<br>(`H/C/R/S`: **`6 / 11 = 54.5%`**) | **21** | **`28.6%` (`8.12x` Lift!)** | **15 (`4.6%`)**<br>(`W`: **`0.0%`**) | Zero rules written for finance! |
| **`ieeecis-day60-holdout`**<br>(**One-Shot**, `14,742` rows / `334` eval / `16` fraud, `4.79%` base) | 1. `aliyun_gdb_raw_jaccard` | `12 / 16` (`75%`) | 311 | `3.9%` (`0.81x`) | **299 (`94.0%`)** | **`1,035,422` raw pairs** (worse than random!) |
| | 2. `naive_amount_velocity` | `0 / 16` (`0%`) | 1 | `0.0%` | 1 (`0.3%`) | — |
| | 3–5. `poi_v2` & `insurance_v2` | `0 / 16` (`0%`) | 0 | — | **0 (`0.0%`)** | Sparse 6% sampling broke multi-card ring connectivity (honest blind spot) |

---

## 3. Honest Scientific Takeaways

1. **Supernode Pruning Eliminates Catastrophic False Declines**: Reproducing Alibaba Cloud GDB §6.0's unpruned Jaccard similarity across `addr2=87.0`, `addr1=315.0`, and `ProductCD=W` generated **~1,000,000 common-neighbor pairs per slice** and falsely declined **`60.5%` (control) to `96.4%` (real IEEE-CIS)** of innocent buyers. `erya`'s baseline-entropy pruning kept `ctrl-normal-payments` at **`0.0%` false declines** and `ProductCD=W` on both holdouts at **`0.0%` false declines**.
2. **Real Cross-Domain Zero-Shot Signal Exists (`Day 30 Holdout`)**: Without writing a single payment rule, `insurance_v2` caught **`54.5%` (`6/11`)** of multi-source (`H/C/R/S`) fraud transactions on the never-seen `Day 30` holdout, lifting bad-tx concentration from **`3.52%` to `28.6%` (`8.12x` lift)** at only `4.6%` overall false-decline rate—while the same-budget amount/velocity baseline caught only `1/12` (`0/11` on `H/C/R/S`).
3. **Two Honest Physical Boundaries Confirmed**:
   - **Single-Source `ProductCD=W` Blind Spot**: Missing `train_identity.csv` device telemetry confirms the exact same single-source boundary seen in `examples/insurance` (`0` false declines, `0` catches on `W` holdouts).
   - **Sampling-Induced Graph Sparsity (`Day 60 Holdout`)**: Because blind `6%` account hashing reduces the probability of capturing two co-colluding cards in the same ring quadratically ($0.06^2 = 0.36\%$), isolated single-card frauds without extreme amounts produce zero cross-source wakes (`0` false alarms, `0` catches)—a realistic reminder that graph-topology detectors need full-population (un-sampled) streams in production to see ring edges.
