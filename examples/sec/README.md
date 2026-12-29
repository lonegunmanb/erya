**English** | [简体中文](https://github.com/lonegunmanb/erya/blob/main/examples/sec/README.zh-CN.md)

# `examples/sec`: Real US SEC EDGAR Corporate Blowup Early-Warning Study (Honest Boundary Analysis)

> **Core Hypothesis**: Modern LLMs surpass humans in deep reasoning, yet feeding every real-world event directly into an LLM is neither practical nor economical. This experiment tests whether **`erya`** — a deterministic, low-power, zero-LLM relational reasoning engine — can sift through raw public SEC filings and wake an LLM 1–6 months before a listed company blows up.

## Executive Summary (Brutally Honest Results)

Unlike `examples/insurance` and `examples/fraud`, **`examples/sec` uses 100% pure real US SEC EDGAR bulk filings with zero synthetic edges**: **2,400 blind-sampled active US listed companies** (zero survivorship bias), **1.1 million real filings** (`2023Q2`–`2026Q1`), and **437 real blowups** (`8-K Item 4.02` restatement, `Item 1.03` bankruptcy, `Item 3.01` delisting).

- **What Worked (Supernode Immunity & Go Kernel Parity)**: On `ctrl-normal-market` (7 benign market traps including BlackRock/Vanguard index-fund supernodes, RSU tax waves, and `10b5-1` plans), all frozen zero-new-rule rulesets (`poi_v2`, `insurance_v2`, `fraud_v3`) achieved **`0.0%` false wakes** with **100% real Go kernel parity** across all 17 ticks — whereas an unpruned 2-hop graph query flagged **36 / 36 (100% false wakes)** on the control and **95%–96%** of the entire real stock market.
- **What Failed & Why (Two Counterintuitive Equity-Market Truths)**: Running completely unpolarized zero-new-rule transfer on real SEC filings scored **`0.66×`–`1.00×` lift** (beating the naive insider-selling baseline `0.54×`–`0.67×`, yet failing to beat random selection). Root-cause analysis uncovered two critical domain-boundary truths:
  1. **Mixed Rarity Polarity**: In security, healthcare, and card fraud, `< 5%` rare events are almost always bad. In equities, **`$13M+` extreme insider stock sales had `0 / 32 (0.00%)` blowups** — only thriving billion-dollar companies have insiders selling `$13M` on the open market! Conversely, statutory distress filings (`NT 10-Q/K`, debt default `2.04`, auditor exit `4.01`) had **`50%–80%` blowup rates (`2.8×–4.5×` lift)**.
  2. **Activity-Volume Inversion**: Healthy companies averaged **`86.4` filings**, whereas bankrupt companies averaged **`34.3` filings**. Volume-burst rules (`hub_anomaly`) therefore fire predominantly on booming healthy companies.
- **Experiment B (Statutory Adverse Polarity + Frozen Universal `v4`, Zero SEC Mangle Rules)**: Separating statutory adverse disclosures (`NT 10-K/Q`, `4.01`, `2.04`, `1.02`, `10-K/Q/A`, `Late_Form4`, `SC 13D/A`) from neutral/prosperity events (`13F`, open-market stock sales, `8.01`) and disabling volume bursts cut false wakes nearly in half (**`25%–30%` → `12%–15%`**), delivered **`82%–86%` LLM review reduction**, achieved **`90–141` days median pre-blowup lead time**, and raised strictly pre-blowup precision to **`0.98×–1.08×`** (with corporate-distress `held` concentration reaching **`33.7%–41.6%`, `1.75×–2.36×` lift**). Because **86% of real SEC blowups are NASDAQ `$1` minimum-bid-price delistings (`Item 3.01`)**, pure filing topology without stock-price/cash-burn sensors hits a natural ceiling.

---

## Summary Table (2,400 Real US Listed Companies, 1.1M Real SEC Filings)

| Slice (Base Blowup Rate) | Method | Woken Issuers | Pre-Blowup TP | Median Lead (Days) | Pre-Blowup Precision (Lift) | False Wake Rate | LLM Review Reduction |
| :--- | :--- | :---: | :---: | :---: | :---: | :---: | :---: |
| **`ctrl-normal-market`** (0.0%, 36 healthy) | Unpruned 2-hop graph | 36 / 36 | 0 | — | 0.0% | **100.0%** | 0.0% |
| | Frozen `v2` / `v3` / `poi_v2` | **0 / 36** | 0 | — | — | **0.0%** | **100.0%** |
| **`sec-2023h2-dev`** (17.6%, 141 blowups) | Unpruned 2-hop graph | 766 / 800 | 133 | 105.3 | 17.4% (0.99×) | **94.8%** | 4.3% |
| | Naive insider selling | 248 / 800 | 27 | 91.8 | 10.9% (0.62×) | 33.5% | 69.0% |
| | **Exp A**: Unpolarized blind rules | 248 / 800 | 29 | 86.9 | 11.7% (0.66×) | 30.5% | 69.0% |
| | **Exp B**: Statutory polarity + `v4_strict` | **110 / 800** | 19 | **89.8** | **17.3% (0.98×)** | **12.1%** | **86.3%** |
| **`sec-2024h2-holdout`** (19.3%, 154 blowups) | Unpruned 2-hop graph | 770 / 800 | 136 | 163.8 | 17.7% (0.92×) | **95.5%** | 3.8% |
| | Naive insider selling | 220 / 800 | 23 | 192.2 | 10.5% (0.54×) | 30.2% | 72.5% |
| | **Exp A**: Unpolarized blind rules | 220 / 800 | 31 | 114.8 | 14.1% (0.73×) | 25.2% | 72.5% |
| | **Exp B**: Statutory polarity + `v4_strict` | **144 / 800** | 30 | **108.9** | **20.8% (1.08×)** | **14.9%** | **82.0%** |
| **`sec-2025h2-holdout`** (17.8%, 142 blowups) | Unpruned 2-hop graph | 776 / 800 | 132 | 186.1 | 17.0% (0.96×) | **96.4%** | 3.0% |
| | Naive insider selling | 209 / 800 | 25 | 267.8 | 12.0% (0.67×) | 27.8% | 73.9% |
| | **Exp A**: Unpolarized blind rules | 209 / 800 | 37 | 107.9 | 17.7% (1.00×) | 23.6% | 73.9% |
| | **Exp B**: Statutory polarity + `v4_strict` | **120 / 800** | 23 | **140.9** | **19.2% (1.08×)** | **12.6%** | **85.0%** |

### Stratified Hard Blowups (`4.02` Restatement + `1.03` Bankruptcy) vs `$1` Delisting (`3.01`)

After unmasking 31 companies that received a `$1` delisting warning (`3.01`) *before* later filing bankruptcy (`1.03`) or restatement (`4.02`) via `enrich_gold_strata.py`, the pooled `2024 + 2025` blind holdouts (`N = 1,600`, `47` hard blowups, `249` `3.01`-only) reveal `erya`'s true signal on genuine accounting fraud and insolvency (with **zero SEC-specific Mangle rules**):

| Queue & Method (`2024 + 2025` Pooled Holdout, `N = 1,600`) | Hard Blowup Recall (`4.02 + 1.03`) | Full-Queue Lift (`p`-value) | `3.01`-Only Lift | Hard Blowup Median Lead |
| :--- | :---: | :---: | :---: | :---: |
| `naive_insider_net_sell` (`n = 333`) | `10 / 47` (`21.3%`) | `1.02×` (`p = 0.527`) | `0.50×` | 208.8 d |
| **Exp B: Statutory Polarity `v4` Dual-Source `wake`** (`n = 333`) | **`17 / 47` (`36.2%`)** | **`1.74×` (`p = 0.00998`)** (`4.02` alone **`1.99×`**) | `0.87×` | **115.0 d** |
| **Exp B: Corporate Statutory Distress `held` Pool** (`n = 336`) | **`20 / 47` (`42.6%`)** | **`2.03×` (`p = 0.000575`)** (`1.03` **`2.12×`**, `4.02` **`1.97×`**) | `1.05×` | **77.2 d** |

---

## Reproducing

To keep the Go module repository lightweight, the three ~92 MB generated SEC CSV slices are gitignored and pinned via [manifest.sha256](./manifest.sha256); anyone can regenerate them directly from public SEC EDGAR bulk archives:

```bash
cd examples/sec
python verify.py
python run_case.py run ctrl-normal-market --compare --erya ../.. --v3
python adapter_sec_edgar.py
python enrich_gold_strata.py
python run_strata_report.py
```

See [FINDINGS.md](./FINDINGS.md) for the complete technical breakdown, per-slice statistics, and Section 5 **Real Adjusted Stock-Price Reality Audit** (`audit_price_reality.py`, strict `T+1 Close` entry vs `SPY` & `IWM`):
- **`Erya` Corporate Statutory Distress `held` pool (`281` priced)**: **55.9%** 90-day raw short win rate (**`+2.6%`** un-winsorized mean), **65.1%** win rate vs Russell 2000 (`IWM`) with **`+11.8%` median / `+7.8%` equal-weight mean alpha**, and only **2.1%** `+100%` short-squeeze rate.
- **`Erya` Stealth Topology wakes (`136` priced, only `10.3%` already down `>=30%`)**: **58.8%** win rate vs `IWM` (**`+5.2%` median / `+1.8%` mean alpha**).
- **Honest short-squeeze lesson**: A single `$0.0012` OTC stock (`ACUR`, `+1,550%`) dragged the `Overt Distress` equal-weight mean to `-10.5%` despite positive `+3.7%` median alpha vs `IWM`, proving why production short books require a minimum price/liquidity filter.
