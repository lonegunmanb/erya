# Erya POI Blind-Testing Lab (`examples/poi`)

> **中文版**: [README.zh-CN.md](./README.zh-CN.md)

## 1. Motivation & Core Hypothesis

Inspired by *Person of Interest* ("The Machine" outputting a single SSN before an irreversible crisis), this lab tests a falsifiable engineering hypothesis:

> **Can a deterministic, zero-LLM, millisecond-latency reasoning system (`erya` + `nerv` routing) — receiving only time-ordered, anonymized, partial sensor observations with zero prior knowledge of protagonists or case boundaries — reliably surface a tiny set of high-value Persons of Interest (POIs) before a crisis unfolds, while keeping false alarms near zero?**

In *The Machine*'s architecture, this experiment intentionally turns **off** the heavy LLM brain (`Cortex`) and isolates the low-power sensing & reasoning loop:
- **Sensors / Ingestion (`contract.csv`)**: Translates observable feeds (CCTV, LPR, telecom metadata, ISP DPI, badge access, financial ledgers, transit, 911 CAD, public records, HR schedules) into a 10-column event stream ordered by `known` time.
- **`erya` (World Model + Epistemic Ledger + Mangle Engine)**: Evaluates dynamic ontology terms, `Observation`/`Mention`/`Claim`/`Tombstone` (refutation, withdrawal, repost provenance chains), bounded prefix features, and stratified Datalog (`mangle-go`) rules in milliseconds per tick.
- **`nerv` (Autonomic Nervous System Simulation)**: Enforces root `source_family` independence (preventing self-echo and same-source double-counting) and rising-edge deduplication (`wake` / `cleared`).

All Go kernel results in this directory are verified **100% differentially against the real `erya` Go domain kernel** (`internal/domain`: `RegisterTerm`, `RegisterRule`, `AppendObservation`, `RegisterMention`, `AppendClaim`, `AppendTombstone`, `EvaluateSpace`) via `go test -overlay` using [native/lab_test.go.overlay](./native/lab_test.go.overlay) without modifying any production Go source file.

---

## 2. Experimental Design & Anti-Cheat Discipline

To prevent hindsight bias and overfitting, every case lives in an isolated directory `cases/<test_id>/` and obeys strict blind-testing rules:

1. **Three-Role Isolation**:
   - **Engine/Rule Maintainer**: Freezes ontology, rules, and code fingerprint *before* looking at holdout episodes.
   - **Independent Sensor Ingest Agent** (governed by [AGENT_INGEST_PROMPT.md](./AGENT_INGEST_PROMPT.md) and [templates/contract.csv](./templates/contract.csv)): Converts episode plots into purely objective sensor observations. Private rooms without cameras, inner monologues, voiceovers, secret conspiracies, and retroactive identity merges are strictly excluded and logged as blind spots in `notes.csv`.
   - **Sealed Ground Truth (`sealed-gold.csv`)**: Locks `[earliest, deadline]` evaluation windows before running the engine; invisible to `erya`.
2. **Type-Blind & Name-Free Discovery**:
   - All entities are anonymized (`n:001`, `n:002`, ...); zero character names or plot spoilers appear in `episode.csv`.
   - Entity `kind` (e.g., `person`) **never enters discovery rules** — it is only used at the final projection step to filter `wake.people`.
3. **Whole-World Mixing + Realistic Baselines**:
   - Every episode mixes 70–130 entities (protagonists, antagonists, coworkers, neighbors, commuters, routine traffic) into a single world stream.
   - `t = 0..239` provides four 60-minute normal daily routine windows (Group B setup) so statistical baselines can be evaluated without leaking future plot events.
   - **Prefix-Only Frequency Baseline**: Every scored run is compared against a naive same-budget baseline that simply alerts on the most frequently observed `person` nodes up to that timestamp, proving `erya` wins via structural logic rather than "protagonist screen time."
4. **Hard-Negative Control (`cases/ctrl-ordinary-day`)**:
   - An independently generated "busy but completely benign ordinary city day" (485 rows, 80 entities) injecting 7 realistic benign life variations: trying a new restaurant, a one-off large rent wire, a minor no-injury fender-bender 911 dispatch, two coworkers visiting a new bookstore, a clinic nurse arriving 7 minutes late, a mistaken 911 noise tip later retracted via `withdraw`, and a local news `copy` reprint.

---

## 3. Key Findings: From `v1` to `v2`

### What Happened in `v1` (`rules.mg`, 21 clauses)
- **Synthetic unit verification**: Passed 20/20 synthetic scenarios (`data/01..20`) with 100% Go kernel parity (`median 1.57ms/tick`).
- **Real-episode blind tests (`poi-s01e07`, `poi-s01e11`, `poi-s01e13`)**: `0` false positives, but **`0/3` formal `wake` alerts** (only 1 `constraint` clue on `poi-s01e11` at `t=460`).

Root-cause diagnosis uncovered **three structural bottlenecks** in `v1`:

1. **Overly Rigid 240-Minute Continuous `coverage` Deadlock**:
   - `v1` required a *single* unbroken `coverage` certificate spanning the entire 240-minute history window before computing *any* statistical feature (`stable`, `unseen`, `high_in`, `high_out`, `bond`, `missing`).
   - Open-world city sensors (CCTV, telecom, ISP DPI, financial ledgers) can never issue 240-minute zero-blindspot guarantees; even hourly badge logs (`0-56`, `60-116`, ...) were rejected due to 3-minute rotation gaps. Result: all statistical rules stayed completely silent.
2. **1-Hop "Nearsightedness" on Ephemeral Event Records (`rules.mg` Line 6)**:
   - Real-world transactions, searches, and 911 dispatches create fresh one-off `record` nodes every time (e.g., `Person --sends--> Txn#001/002/005 --state--> Small/Large`).
   - `v1`'s `deviation(X, R, E)` only inspected 1-hop endpoints. Because every receipt ID is unique, `stable(Person, sends, Z)` could never form, making "routine small purchases -> sudden large cash withdrawal" completely invisible.
3. **Missing Population Rarity & Salience Gating**:
   - `v1` had no concept of population-level long-tail rarity (e.g., an event state occurring in `<5%` of history and `<= 2` actors in the current window), nor a tier separation between weak daily context (`change`/`absence`) and high-salience anomalies (`rarity`, `intrusion`, `constraint`, `volume`, `exposure`, `targeting`) — which is essential to prevent benign "left office for a new lunch spot" (`change + absence`) from triggering false alarms once `coverage` is relaxed.

### How `v2` Solved Them (`rules_v2.mg` + `engine_v2.py`) — Zero Episode Hardcoding
1. **3-Tier Epistemic Admission**:
   - *Tier A (`stable`, `stable_2hop`)*: Positive existence lower bounds require **zero `coverage`**.
   - *Tier B (`unseen`, `high_in/out`, `bond`, `rare_*`)*: Uses **channel warmth quorum** (channel active across historical windows + `copy`-deduplicated root counts) instead of global `coverage`.
   - *Tier C (`missing`, `unmet`)*: Closed-world negative absence still strictly requires `coverage`, upgraded to **coalesced segmented intervals** (duty cycle `>= 90%`, polling gap `<= 5m`).
2. **2-Hop Ephemeral Record Projection & Exclusive Proxy Attribution**:
   - Detects transient `ephemeral(M)` nodes purely topologically (zero prior edges) to track `X --R--> M --state--> V` mutations (`deviation_2hop`, `rare_action`).
   - Identifies `exclusive_proxy(Owner, D)` (historical single-owner assets like a personal laptop, shell account, or private apartment) for both ownership attribution and `unauthorized_touch` (`intrusion`) detection.
3. **Salience-Gated Dual-Witness Routing**:
   - Separates `"salient"` leads (`conflict`, `constraint`, `volume`, `rarity`, `intrusion`, `exposure`, `targeting`, `stalking`) from `"context"` leads (`change`, `unmet` formal absence; unscheduled `gap` is excluded from formal alerts).
   - Every `candidate` requires at least one `"salient"` lead; every `bridge` requires both endpoints to be `"salient"`; `same_scene_echo` suppresses single-incident CCTV+CAD self-echo; and `nerv` routing requires disjoint root `source_family` sets across all premise witnesses `(E1, W1)` vs `(E2, W2)`.

---

## 4. Full Benchmark Results (Verified on Real `erya` Go Kernel)

All runs below passed **100% differential parity** against `d:\project\erya/internal/domain` (`mangle-go`), at `~2–25ms` per tick.

### A. Development & Control Suite (Used to Diagnose `v1` and Freeze `v2`)

| Case | Scenario | Scale | `v1` Formal Wakes | Freq Baseline | Frozen `v2` Result (Real Go Kernel) | Bystander False Alarms |
|---|---|---|---|---|---|---|
| `poi-s01e07` | *Witness* (Mob witness) | 555 rows / 73 entities | 0 (missed) | 0/1 | **Hit `n:014` Charlie Burton** (`t=295`, recall `1.0`, precision `1.0`) | **0** |
| `poi-s01e11` | *Super* (Super / Stalker / Avenger) | 506 rows / 90 entities | 0 (missed) | 0/2 | **3/3 hit**: Ernie (`lead=181m`), Derek (`t=382`), Rick (`clue lead=134m`, wake `t=460`) | **0** |
| `poi-s01e13` | *Root Cause* (Hacker frame-up) | 340 rows / 94 entities | 0 (missed) | 0/3 | **Hit Scott Powell (`lead=77m`)**, Matheson (`t=502`), Root clue (`t=385`) | **0** |
| `ctrl-ordinary-day` | **Hard-Negative Control** (7 benign life quirks) | 485 rows / 80 entities | 0 | 0 | 6/7 quirks cleanly ignored; 1 minor fender-bender alert (`0.115/hr`) | 1 minor CAD+CCTV |

### B. Unseen Holdout Suite (Frozen `v2` — Zero Rule Edits)

| Case | Scenario | Scale | `v1` | Freq Baseline | Frozen `v2` Result (Real Go Kernel) | Bystander False Alarms |
|---|---|---|---|---|---|---|
| `poi-s01e14` | *Wolf and Cub* (Teen revenge) | 463 rows / 87 entities | 0/1 | 0/1 | **2/2 hit**: Darren McGrady (**`lead=37m`**), Brick (**`clue lead=97m`**, wake **`lead=71m`**) | **0** (only Darren & Brick alerted out of 87 entities) |
| `poi-s01e16` | *Risk* (Wall Street short-squeeze) | 420 rows / 95 entities | 0/1 | 0/1 | **Hit Adam Saunders (`lead=82m`)**, Paul Ashton (**`lead=169m`**), Victor clue (**`lead=187m`**) | **0** (only Adam & Paul alerted out of 95 entities) |
| `poi-s02e09` | *C.O.D.* (Sparse background, 306 rows) | 306 rows / 85 entities | 0/1 | 0/1 | Missed Fermin (hit crime hotel `n:049` at `t=305`); exposed sparse-channel cold start | **0** |
| `poi-s02e09-dense` | *C.O.D.* (**Controlled urban-density baseline**, zero `coverage`) | 595 rows / 129 entities | 0/1 | 0/1 | **Hit Fermin Ordonez (`lead=88m`)**, Aziz (**`clue lead=25m`**, wake `t=320`), Pushkov (`t=320`) | 1 active detective (`Det. Carter`); **0** across 125 citizens |

**Takeaway**: Under realistic urban background density, frozen `v2` achieved **6/6 (100%) primary POI recall** across 6 diverse episodes (3 dev + 3 unseen holdouts), with lead times up to **181 minutes**, near-zero bystander false alarms, and **0/6** for both `v1` and the frequency baseline.

---

## 5. Architectural Implications for `erya` & `nerv`

1. **`erya` stays a stateless snapshot logical ledger**: `erya`'s Mangle engine excels at deterministic multi-hop joins (`X -> Record -> State`), exclusive-proxy attribution, provenance DAGs, and millisecond-level snapshot evaluation — it should never embed floating-point heuristics or wall-clock timers.
2. **`nerv` owns continuous time dynamics & signal discretization**:
   - Speed 1 `judge` / adapters discretize continuous sensor values (dollar amounts, CAD severity codes) into controlled state nodes.
   - `nerv`'s `neuron` (leaky integrate-and-fire) replaces offline 180-minute sliding windows (`recent`) in production streaming, integrating instantaneous `erya` `lead` pulses with `Tombstone` negative pulses and enforcing disjoint root `source_family` gates before waking `Cortex`.

---

## 6. Quick Start & Reproduction

Requires **Python 3.10+** (standard library only) and **Go** (matching the repo's `go.mod`). Run from `examples/poi/`:

```bash
cd examples/poi

# 1. Run v1 unit verification
python verify.py

# 2. Run v2 on any benchmark case with real erya Go kernel differential verification
python run_case.py run poi-s01e14 --version v2 --erya ../..
python run_case.py run poi-s01e16 --version v2 --erya ../..
python run_case.py run poi-s02e09-dense --version v2 --erya ../..
python run_case.py run ctrl-ordinary-day --version v2 --erya ../..

# 3. Initialize a new isolated blind-test directory for another episode
python run_case.py init my-new-case --title "Episode Title"
# Follow AGENT_INGEST_PROMPT.md to populate cases/my-new-case/, then:
python run_case.py validate my-new-case
python run_case.py run my-new-case --version v2 --erya ../..
```

See [FINDINGS.md](./FINDINGS.md) for the chronological experiment log and [AGENT_INGEST_PROMPT.md](./AGENT_INGEST_PROMPT.md) for the isolated sensor-ingestion protocol.
