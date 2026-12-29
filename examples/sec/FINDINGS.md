# Erya SEC EDGAR Corporate Blowup Early-Warning Study — Honest Findings (`examples/sec`)

## Executive Summary

Unlike `examples/insurance` (single-table CMS) and `examples/fraud` (anonymized Kaggle IEEE-CIS), **`examples/sec` uses 100% pure, un-synthesized real US SEC EDGAR public filings** across **2,400 blind-sampled active US listed companies** and **1,101,047 real filing events** (`2023Q2`–`2026Q1`), spanning 4 independent statutory channels (`Form 3/4/5`, `8-K/NT/10-K/Q`, `SC 13D/13G/13F`, and filer/SIC hubs) with **zero survivorship bias**, **strict `FILING_DATE` causality**, and **100% physical stripping** of blowup filings (`8-K Item 4.02` restatement, `Item 1.03` bankruptcy, `Item 3.01` delisting) into `sealed-gold.csv`.

This study produced our **most valuable negative-boundary finding** across all four `erya` benchmarks:

1. **Supernode Immunity Verified (100% Go Kernel Parity)**: On `ctrl-normal-market` (7 benign capital-market traps including BlackRock/Vanguard 30-company index-fund supernodes, RSU tax-withholding waves, `10b5-1` sales, and `cannot_link` retractions), all frozen zero-new-rule rulesets (`poi_v2`, `insurance_v2`, `fraud_v3`) achieved **`0.0%` false wakes** (17/17 ticks 100% matched against the real `erya` Go kernel `TestEryaSecLab`), whereas traditional unpruned 2-hop graph querying (`raw_bipartite_shared_hub`) flagged **36 / 36 (100% false wake rate)** on the control and **766–776 / 800 (95%–96% false wake rate)** on real SEC markets.
2. **Why Domain-Blind Unpolarized Rarity Fails on Stock Markets (`0.66x–1.00x` Lift)**: On real SEC EDGAR markets, completely unpolarized zero-new-rule transfer scored **`0.66x` (`dev`), `0.73x` (`2024 holdout`), and `1.00x` (`2025 holdout`)** — still beating the same-budget insider-selling baseline (`0.54x–0.67x`) and slashing unpruned graph false alarms by ~70%, **yet failing to beat random market selection**.
   - **Counterintuitive Truth #1 (Mixed Rarity Polarity)**: In security, healthcare, and card fraud, `< 5%` rare events are almost always adverse. In equities, **`$13M+` extreme insider stock sales (`< 0.3%` rare) had `0 / 32 (0.00%)` blowups** — only thriving billion-dollar companies have insiders able to sell `$13M` in the open market! Meanwhile, corporate distress filings (`NT 10-Q/K` late filings, `8-K Item 2.04` debt default, `Item 4.01` auditor exit) had **`50%–80%` blowup rates (`2.8x–4.5x` lift)**.
   - **Counterintuitive Truth #2 (Activity-Volume Inversion)**: Healthy companies averaged **`86.4` filings**, whereas bankrupt companies averaged **`34.3` filings** (dying companies go quiet). Volume-burst rules (`hub_anomaly`) therefore systematically fire on booming, healthy large-caps.
3. **Experiment B — Statutory Adverse-Polarity Ingestion + Frozen Universal `rules_v4.mg` (Zero SEC Mangle Rules)**: Separating objective statutory adverse disclosures (`NT 10-K/Q`, `4.01`, `2.04`, `1.02`, `10-K/Q/A`, `Late_Form4`, `SC 13D/A`) from neutral/prosperity filings (`13F`, open-market stock sales, `8.01`) and disabling volume bursts:
   - Cut false wakes nearly in half (**`23.6%–30.5%` → `12.1%–14.9%`**) and achieved **`82%–86%` Cortex review reduction** with **`90–141` days median pre-blowup lead time**.
   - Lifted strictly pre-blowup precision from **`0.66x–1.00x` → `0.98x–1.08x`** (and total blowup concentration among woken issuers to **`27.3%–33.3%`, `1.55x–1.74x` lift**).
   - **Why it still caps at `~1.08x` strictly pre-blowup**: **86% of real SEC blowups (`389 / 437`) are NASDAQ `$1` minimum-bid-price delisting notices (`Item 3.01`)**, caused by continuous stock-price and cash-burn decay rather than multi-actor filing conspiracies. Pure filing topology without market-price / financial-ratio sensors cannot reliably predict `$1` delistings ahead of time.

---

## 1. Benchmark Datasets (100% Real SEC EDGAR, Zero Synthetic Edges)

| Case | Dates (Baseline / Eval / Horizon) | Active Issuers | Total Rows | Real Blowups (`1.03` / `3.01` / `4.02`) | Stripped Blowup 8-Ks |
| :--- | :--- | :---: | :---: | :---: | :---: |
| `ctrl-normal-market` | Synthetic 7-trap benign control | 36 | 1,061 | 0 (0.0%) | 0 |
| `sec-2023h2-dev` | `2023-04..09` / `2023-10..2024-03` / `..2024-09` | 800 | 308,647 | 141 (17.6%): 6 / 122 / 13 | 461 |
| `sec-2024h2-holdout` | `2024-01..06` / `2024-07..2025-03` / `..2025-09` | 800 | 365,136 | 154 (19.3%): 3 / 138 / 13 | 437 |
| `sec-2025h2-holdout` | `2025-01..06` / `2025-07..2026-03` / `..2026-09` | 800 | 427,264 | 142 (17.8%): 7 / 129 / 6 | 359 |

---

## 2. Full Comparison Results

### 2.1 Healthy Market 7-Trap Control (`ctrl-normal-market`, 36 Healthy Issuers, 0 Blowups)

| Method | Woken Issuers | False Wake Rate | Go Kernel Parity (`TestEryaSecLab`) |
| :--- | :---: | :---: | :---: |
| `raw_bipartite_shared_hub` (unpruned 2-hop graph) | **36 / 36** | **100.0%** | N/A |
| `naive_insider_net_sell` | 1 / 36 | 2.8% | N/A |
| `poi_v2_zeroshot` (62 frozen security rules) | **0 / 36** | **0.0%** | Verified |
| `insurance_v2_zeroshot` (38 frozen healthcare rules) | **0 / 36** | **0.0%** | **17/17 ticks PASS** |
| `fraud_v3_zeroshot` (47 frozen payment rules) | **0 / 36** | **0.0%** | **17/17 ticks PASS** |

### 2.2 Real SEC EDGAR Markets (Experiment A Unpolarized vs Experiment B Statutory Adverse Polarity)

| Slice (Base Blowup Rate) | Method | Woken Issuers | Pre-Blowup TP | Median Lead (Days) | Pre-Blowup Precision (Lift) | False Wake Rate | Cortex Review Reduction |
| :--- | :--- | :---: | :---: | :---: | :---: | :---: | :---: |
| **`sec-2023h2-dev`** (17.6%, 141 blowups) | `raw_bipartite_shared_hub` | 766 | 133 | 105.3 | 17.4% (0.99×) | **94.8%** | 4.3% |
| | `naive_insider_net_sell` | 248 | 27 | 91.8 | 10.9% (0.62×) | 33.5% | 69.0% |
| | **Exp A**: Blind unpolarized `v2/v3/v4/poi` | 248 | 29 | 86.9 | 11.7% (0.66×) | 30.5% | 69.0% |
| | **Exp B**: Statutory polarity + `v4_strict` | **110** | 19 | **89.8** | **17.3% (0.98×)** | **12.1%** | **86.3%** |
| **`sec-2024h2-holdout`** (19.3%, 154 blowups) | `raw_bipartite_shared_hub` | 770 | 136 | 163.8 | 17.7% (0.92×) | **95.5%** | 3.8% |
| | `naive_insider_net_sell` | 220 | 23 | 192.2 | 10.5% (0.54×) | 30.2% | 72.5% |
| | **Exp A**: Blind unpolarized `v2/v3/v4/poi` | 220 | 31 | 114.8 | 14.1% (0.73×) | 25.2% | 72.5% |
| | **Exp B**: Statutory polarity + `v4_strict` | **144** | 30 | **108.9** | **20.8% (1.08×)** | **14.9%** | **82.0%** |
| **`sec-2025h2-holdout`** (17.8%, 142 blowups) | `raw_bipartite_shared_hub` | 776 | 132 | 186.1 | 17.0% (0.96×) | **96.4%** | 3.0% |
| | `naive_insider_net_sell` | 209 | 25 | 267.8 | 12.0% (0.67×) | 27.8% | 73.9% |
| | **Exp A**: Blind unpolarized `v2/v3/v4/poi` | 209 | 37 | 107.9 | 17.7% (1.00×) | 23.6% | 73.9% |
| | **Exp B**: Statutory polarity + `v4_strict` | **120** | 23 | **140.9** | **19.2% (1.08×)** | **12.6%** | **85.0%** |

*Note*: In Experiment B, total blowup concentration among woken issuers (including issuers woken during active distress before/around blowup) reached **27.3% (`1.55×`, `dev`)**, **33.3% (`1.73×`, `2024`)**, and **30.8% (`1.74×`, `2025`)**. In addition, when corporate statutory distress (`src_corporate_8k_nt` alone: `NT 10-K/Q`, `4.01`, `2.04`, `1.02`, `10-K/Q/A`) was tracked in the `held` queue without dilution by clerical `Late_Form4` filings, blowup concentration reached **41.6% (`2.36×`, `dev`)** and **33.7% (`1.75×`, `2024`)**.

---

## 3. Stratified Analysis: Hard Blowups (`4.02` Restatement + `1.03` Bankruptcy) vs `$1` Delisting (`3.01`)

### 3.1 Unmasking the "First-Blowup Masking Effect" (`enrich_gold_strata.py`)

Many distressed companies receive a NASDAQ `$1` minimum-bid-price delisting notice (`Item 3.01`) months **before** formally filing Chapter 11 bankruptcy (`Item 1.03`) or financial restatement (`Item 4.02`). Re-scanning `submissions.zip` for all blowup items per sampled issuer (without altering `tx_stream.csv` by a single byte) unmasked **31 hard blowups** (`13` in `2023 dev`, `11` in `2024 holdout`, `7` in `2025 holdout`) that had previously been hidden behind an earlier `Item 3.01`, raising total hard blowups across the 2,400 issuers from `48` to **`79`** (`47` restatements `4.02` + `32` bankruptcies `1.03`, with **`47` hard blowups in the `2024+2025` blind holdouts**).

### 3.2 Stratified Results (`2024 + 2025` Blind Holdout Pooled, `N = 1,600`)

Once `$1` penny-stock delisting drift (`Item 3.01`) is separated from genuine accounting fraud restatements (`4.02`) and bankruptcies (`1.03`), **`erya` achieves statistically significant (`p < 0.01` and `p < 0.001`) early detection 2.5–4 months before blowup with zero SEC-specific Mangle rules**:

| Evaluation Queue & Method (`2024 + 2025` Holdout Pooled, `N = 1,600`) | Hard Blowups (`4.02 + 1.03`, `K = 47`) Recall | Hard Blowup Full-Queue Lift (`p`-value) | `4.02` Restatement / `1.03` Bankruptcy Lift | `$1` Delisting (`3.01` only, `K = 249`) Recall & Lift | Hard Blowup Median Lead |
| :--- | :---: | :---: | :---: | :---: | :---: |
| **`naive_insider_net_sell`** (same budget `n = 333`) | `10 / 47` (`21.3%`) | `1.02×` (`p = 0.527`) | `1.16×` / `0.80×` | `26 / 249` (`10.4%`, `0.50×`) | 208.8 d |
| **Exp B: Statutory Polarity `v4` Dual-Source `wake`** (`n = 333`, 79.2% review reduction) | **`17 / 47` (`36.2%`)** | **`1.74×` (`p = 0.00998`)** | **`1.99×` (`p = 0.009`)** / `1.33×` | `45 / 249` (`18.1%`, `0.87×`) | **115.0 d** |
| **Exp B: Corporate Statutory Distress `held` Pool** (`n = 336`, 79.0% review reduction) | **`20 / 47` (`42.6%`)** | **`2.03×` (`p = 0.000575`)** | **`1.97×` (`p = 0.010`)** / **`2.12×` (`p = 0.021`)** | `55 / 249` (`22.1%`, `1.05×`) | **77.2 d** |

Per-slice consistency across all 3 independent years (`2023 dev`, `2024 holdout`, `2025 holdout`):

| Slice (`N = 800`, `K_hard`) | Method | Hard Blowup Recall | Full-Queue Lift (`vs_clean` Lift) | `p`-value | Median Lead | `3.01`-Only Lift |
| :--- | :--- | :---: | :---: | :---: | :---: | :---: |
| **`sec-2023h2-dev`** (`K = 32`) | `naive_insider_net_sell` | `3 / 32` (`9.4%`) | `0.53×` (`0.48×`) | `0.942` | 175.3 d | `0.31×` |
| | Exp B `v4` dual-source `wake` | `9 / 32` (`28.1%`) | **`1.60×`** (`1.75×`) | `0.092` | **68.7 d** | `1.04×` |
| | Exp B corp-distress `held` | **`16 / 32` (`50.0%`)** | **`2.74×`** (**`3.53×`**) | **`0.00003`** | **132.0 d** | `1.56×` |
| **`sec-2024h2-holdout`** (`K = 27`) | `naive_insider_net_sell` | `6 / 27` (`22.2%`) | `1.02×` (`0.93×`) | `0.560` | 147.2 d | `0.47×` |
| | Exp B `v4` dual-source `wake` | `10 / 27` (`37.0%`) | **`1.69×`** (`1.87×`) | **`0.050`** | **111.0 d** | `0.79×` |
| | Exp B corp-distress `held` | `10 / 27` (`37.0%`) | **`1.59×`** (`1.92×`) | `0.072` | 44.6 d | `0.98×` |
| **`sec-2025h2-holdout`** (`K = 20`) | `naive_insider_net_sell` | `4 / 20` (`20.0%`) | `1.01×` (`0.94×`) | `0.580` | 270.5 d | `0.54×` |
| | Exp B `v4` dual-source `wake` | `7 / 20` (`35.0%`) | **`1.77×`** (**`2.01×`**) | `0.079` | **119.0 d** | `0.95×` |
| | Exp B corp-distress `held` | **`10 / 20` (`50.0%`)** | **`2.67×`** (**`3.39×`**) | **`0.0013`** | **109.9 d** | `1.14×` |

### 3.3 Why `held` (`2.03×`, `p = 0.000575`) Outperforms Dual-Source `wake` (`1.74×`): The Rule 10b-5 Blackout Window

When a company can no longer file its 10-Q (`NT 10-Q`), loses its auditor (`Item 4.01`), or triggers debt acceleration (`Item 2.04`), securities law (`Rule 10b-5`) and corporate compliance **immediately lock insiders into a trading blackout window**. Insiders cannot legally sell stock during the exact 90-day crisis window when corporate distress erupts — while clerical `Late_Form4` filings at healthy companies add cross-source noise. This empirically proves two architectural design principles:

1. **Nightly AI Audit of `held` Is a Goldmine**: Sub-threshold single-source corporate distress (`held`) delivers **`2.03×` (`p < 0.001`)** hard-blowup enrichment across 1,600 blind-holdout companies (`2.67×–2.74×` in 2023 and 2025).
2. **Breaking the Blackout Window Requires External Orthogonal Sensors**: Pairing corporate distress with **blackout-immune external sensors** (XBRL operating cash-flow divergence from `companyfacts.zip`, institutional 13F liquidation, credit spreads) rather than insider sales is the natural next step for equity risk systems.

---

## 4. Architectural Takeaway: Where `erya` Belongs in Financial Risk Systems

This honest blind test draws a sharp, actionable boundary for production deployment:

- **What `erya` excels at (Proven across `poi`, `insurance`, `fraud`, and `ctrl-normal-market`)**:
  - Real-time, zero-training, millisecond-latency **multi-source relational topology & supernode pruning** (eliminating 95%+ false-alarm blowups from mega-institutions like BlackRock/Vanguard).
  - High-precision detection (`3×–4×+` lift) in **adversarial multi-actor fraud/crime/conspiracy domains** where rare behavioral footprints are inherently adverse.
- **What pure filing topology CANNOT replace in equities**:
  - Predicting market-price delistings (`Item 3.01`, 86% of SEC blowups) requires **continuous price & financial-ratio sensors** (share price `< $1`, cash runway, Altman Z-score, debt-to-equity) and **polarity-aware ingestion** (distinguishing prosperity events from distress events).
  - In a real Machine architecture, **`erya` should serve as the deterministic relational-evidence ledger & supernode-immune alert router**, fed by BOTH statutory distress sensors AND quantitative price/financial-health sensors — never blind unpolarized filing counts alone.

---

## 5. Appendix: Real Adjusted Stock-Price Reality Audit (`audit_price_reality.py`, Zero Self-Deception)

Without changing a single `erya` rule, we mapped the frozen `2024 + 2025` blind-holdout alert baskets back to real historical tickers and audited them against split/dividend-adjusted daily closes (`adjclose`) plus both **`SPY` (S&P 500)** and **`IWM` (Russell 2000 Small-Cap)** under all 5 Anti-Self-Deception Iron Laws (strict **`T+1 Close`** entry, un-winsorized equal-weight mean, no `$0` delisting fill, and 100% missing-ticker autopsy via `submissions.zip`).

### 5.1 Price Coverage & Missing-Ticker Autopsy (`2024 + 2025` Pooled)

- **`Erya v4` Dual-Source `wake` (`333` alerts)**: **`283` priced (`85.0%`)**, `50` unpriced (`31` M&A buyout delisted, `11` OTC/ticker changed, `5` Form 25 / `3.01` delisted, `3` `1.03` bankruptcy delisted).
- **`Erya` Corporate Statutory Distress `held` (`336` alerts)**: **`281` priced (`83.6%`)**, `55` unpriced (`31` M&A buyout delisted, `10` OTC/ticker changed, `8` `1.03` bankruptcy delisted, `6` Form 25 / `3.01` delisted).
- **`naive_insider_net_sell` (`333` alerts)**: **`299` priced (`89.8%`)**, `34` unpriced (`26` M&A buyout, `5` OTC/ticker changed, `2` bankruptcy, `1` delisted).

### 5.2 Core 5-Basket Real Stock-Price Truth Table (`T+1 Close` Entry → 90-Day Hold)

*(Sign convention: **positive = short profit / stock fell**; **negative = short loss / stock rallied**.)*

| Basket (`2024 + 2025` Blind Holdout Pooled) | Priced / Total | Already Down `>=30%` Before `T+1` | 2-Day Shock (`T-1→T+1` Med) | 90d Raw Short Win Rate / Med / **Mean** | 90d Alpha vs `SPY` Mean (Win%) | 90d Alpha vs `IWM` Med / **Mean** (Win%) | Squeeze Blowup `+50%` / `+100%` |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: |
| **1. `naive_insider_net_sell`** | 299 / 333 | 2.7% | 0.0% | 35.5% / -4.7% / **-7.9%** | -1.8% (52.8%) | +4.0% / **+0.8%** (57.9%) | 5.4% / 2.3% |
| **2. `Erya v4` All Wakes** | 283 / 333 | 15.2% | 0.0% | 53.4% / +1.1% / **-8.2%** | -4.7% (59.0%) | +3.7% / **-4.6%** (57.2%) | 10.2% / 3.5% |
| **3. Split A: `Erya` Overt Distress** | 147 / 171 | 19.7% | 0.0% | 51.0% / +0.1% / **-14.6%\*** | -10.7%\* (56.5%) | +3.7% / **-10.5%\*** (55.8%) | 12.2% / 3.4% |
| **4. Split B: `Erya` Stealth Topology** | 136 / 162 | **10.3%** | +0.2% | **55.9%** / **+3.0%** / -1.4% | **+1.8%** (**61.8%**) | **+5.2%** / **+1.8%** (**58.8%**) | 8.1% / 3.7% |
| **5. `Erya` Corp Distress `held` Pool** | 281 / 336 | 21.4% | 0.0% | **55.9%** / **+4.5%** / **+2.6%** | **+7.4%** (**63.7%**) | **+11.8%** / **+7.8%** (**65.1%**) | 8.2% / **2.1%** |

*\*Why Split A (`Overt Distress`) has positive median alpha (`+3.7%` vs `IWM`) yet `-10.5%` un-winsorized mean*: a **single `$0.0012` sub-penny OTC stock (`ACUR`, Acura Pharmaceuticals)** bounced to `$0.0198` (`+1,550%` = `-1,550%` short loss!), single-handedly deducting `-10.5%` from the entire 147-stock equal-weight mean.

### 5.3 Autopsy of the `17` Caught Hard Blowups (`4.02 + 1.03`)

- **Priced**: `12 / 17` (`5` unpriced: `3` delisted into Chapter 11 bankruptcy `1.03`, `2` M&A buyout).
- **Still NOT yet crashed (`< 30%` prior drop) at `T+1` entry**: **`6 / 12` (`50.0%`)** — half were caught BEFORE major market collapse!
- **Median further stock drop from `T+1` entry to just before official blowup**: **`-20.3%`** (`66.7%` 90-day raw short win rate, `+15.9%` median alpha vs `IWM`). However, 2 short-squeeze rallies (`>= +100%`, notably `MVST` `+197.5%`) pulled the un-winsorized 12-stock mean negative (`-14.9%`).

### 5.4 Five Real Company Plain-Language Timelines (3 Early Catches + 2 Honest Counterexamples)

1. **Early Catch — `BHILQ` (Benson Hill, Inc., Stealth Topology → Chapter 11 Bankruptcy `1.03`)**:
   - `2024-08-01`: `erya` wakes via `Late_Form4 + SC 13D/A` (zero overt `NT`/default filing yet!) at `$6.60` (`pre-90d = -14.3%`); `T+1` entry (`2024-08-02`) = `$6.41`.
   - `2025-03-25` (nearly 8 months later): Files Chapter 11 Bankruptcy (`Item 1.03`) — stock fell **`-94.5%`** from `T+1` before bankruptcy.
2. **Early Catch — `NMTC` (NeuroOne Medical Technologies, Overt Distress → Restatement `4.02`)**:
   - `2026-01-23`: `erya` wakes (`Form 10-K/A + Late_Form4`) while stock was **UP `+3.7%`** over prior 90 days (`$5.20` → `T+1` `$5.33`).
   - `T+30d` `-23.5%`, `T+90d` `-11.0%` (`+15.5%` alpha vs `IWM`); fell **`-26.9%`** from `T+1` ahead of the `2026-05-22` official `Item 4.02` restatement.
3. **Early Catch — `BURU` (Nuburu, Inc., Overt Distress → Restatement `4.02`)**:
   - `2024-08-12`: `erya` wakes (`Form 10-K/A + Late_Form4`); `T+1` entry (`2024-08-13`) = `$7.95`.
   - `T+90d` (`2024-11-11`): `$2.15` (**`-73.0%`**, **`+89.6%` alpha vs `IWM`**), with `Item 4.02` restatement landing `2024-10-23` (down `-61.9%` from `T+1`).
4. **Honest Counterexample (Short-Squeeze) — `MVST` (Microvast Holdings, Stealth Topology → Restatement `4.02`)**:
   - `2024-11-22`: `erya` wakes (`Late_Form4 + SC 13D/A`) at `T+1` `$0.726`. Even though the company DID later file `Item 4.02` restatement (`2025-03-20`), the stock **squeezed `+197.5%`** to `$2.16` in 90 days (`-197.5%` short loss).
5. **Honest Counterexample (Sub-Penny Blowup) — `ACUR` (Acura Pharmaceuticals, Overt Distress → No Blowup)**:
   - `2025-01-24`: `erya` wakes (`Late_Form4 + NT 10-Q`) at `T+1` **`$0.0012`**; rallied to `$0.0198` in 90 days (**`+1,550%`** = `-1,550%` short loss), proving why real short books require a strict minimum price / liquidity filter (e.g. `P >= $2`).

