# Erya POI Blind-Testing Lab: Can a Zero-LLM Engine Spot a "Person of Interest" Early?

> **中文版**: [README.zh-CN.md](https://github.com/lonegunmanb/erya/blob/main/examples/poi/README.zh-CN.md)

## 1. What Is This Experiment Testing?

> **Core Premise**: Modern LLMs already surpass humans in reasoning capability, yet feeding the entire firehose of real-world events and long-term history directly into an LLM is neither practical nor economical. A sound architecture needs a **low-power deterministic mechanism** that continuously sifts through massive, noisy event streams to surface the few signals genuinely worth investigating — and only then wakes up an LLM for deep analysis and judgment.

**[erya](https://github.com/lonegunmanb/erya)** is an open-source dynamic ontology registry, epistemic evidence ledger, and low-power deterministic reasoning service built for exactly this role. It tracks entities, relations, supporting evidence, refutations, and withdrawals in a structured ledger, and evaluates [Mangle](https://codeberg.org/TauCeti/mangle-go) (Datalog) logic rules in milliseconds — with zero LLM calls, full provenance tracing, and deterministic replay.

If you have seen the TV show [*Person of Interest*](https://en.wikipedia.org/wiki/Person_of_Interest_(TV_series)), you know the premise: "The Machine" watches city cameras, phone metadata, building badge logs, bank transactions, and 911 dispatches around the clock — and outputs the number of a single **Person of Interest (POI)** before an irreversible crisis happens.

This lab tests a concrete, falsifiable engineering question:
> **Without calling any LLM, and without knowing who the protagonists or villains are, can `erya`'s millisecond-latency deterministic logic engine pick out the right Person of Interest from a busy city's noisy sensor feeds — hours before trouble hits — while leaving ordinary citizens alone?**

To keep the test completely honest, we enforce four anti-cheat rules:
1. **Fully anonymized**: Zero character names or plot spoilers ever appear in the event stream. Every person, place, and receipt is just an anonymous ID like `n:001` or `n:013`.
2. **No "God's-eye view"**: Only facts that real sensors could plausibly observe are recorded (CCTV, call metadata, building badges, bank ledgers, web/DPI logs, 911 dispatches, public records). **Private unmonitored conversations, inner monologues, voiceovers, and secret plots are stripped out** and logged as blind spots in `notes.csv`.
3. **Whole-city mixing**: Every episode mixes 70–130 entities (teachers, coworkers, neighbors, commuters, shopkeepers, patrol officers) into one shared timeline — never just the 5 people involved in the crime.
4. **Freeze first, then blind-test**: We froze the `v2` rules after diagnosing 3 development episodes + 1 benign "ordinary day" control, then tested completely **unseen holdout episodes** without changing a single rule — verified 100% against the **real `erya` Go engine** (`internal/domain`).

---

## 2. What Does the Simulated Surveillance Feed Look Like?

Each episode is stored in `cases/<test_id>/episode.csv`. Here are **8 real lines** straight from [cases/poi-s01e11/episode.csv](https://github.com/lonegunmanb/erya/blob/7553bf2902bc9d9b586072592b8e1f9e7f5a0ea591a1b1841c307a2569b3e0cd/examples/poi/cases/poi-s01e11/episode.csv) (*Person of Interest* S01E11, *Super*):

```csv
id,known,at,end,source,op,x,r,y,ref
m0125,16,16,16,src_financial_ledger,edge,n:013,sends,n:063,
m0127,16,16,16,src_financial_ledger,edge,n:063,state,n:058,
m0226,144,144,144,src_financial_ledger,edge,n:013,sends,n:069,
m0228,144,144,144,src_financial_ledger,edge,n:069,state,n:058,
m0329,272,272,272,src_financial_ledger,edge,n:013,sends,n:074,
m0331,272,272,272,src_financial_ledger,edge,n:074,state,n:059,
m0332,276,276,276,src_telecom_cdr,edge,n:013,contacts,n:037,
m0384,320,320,320,src_physical_access,edge,n:013,accesses,n:041,
```

### How to Read Each Column
- `id`: Unique event ID (e.g., `m0329`).
- `known`: The minute when the system first learns this fact (reasoning moves strictly forward in time; never peeks ahead).
- `at, end`: Start and end minute of the event.
- `source`: Which independent physical sensor captured it (9 independent families in total: `src_financial_ledger`, `src_telecom_cdr`, `src_physical_access`, `src_visual_cctv`, `src_inet_dpi`, `src_police_cad`, `src_transit_travel`, `src_public_records`, `src_org_hr`).
- `op`: Operation type — usually `edge` (an observed relation), plus `forbidden` (restraining order / banned access), `expected` (formal shift/appointment), `withdraw` (retracted false tip), or `copy` (news reprint).
- `x, r, y`: Subject (`x`), relation (`r`), and target (`y`).

### Plain-English Walkthrough of Those 8 Lines
*(Note: During execution, `erya` never sees the real names in parentheses — those live only in `entities.csv` for human review.)*

1. **Ordinary routine (minutes 16 & 144)**:
   - `m0125` + `m0127`: The bank ledger sees building super `n:013` (Ernie) make a purchase (`n:063`) with status `n:058` (small routine retail purchase).
   - `m0226` + `m0228`: Two hours later, another small routine purchase (`n:069`, also `n:058`).
2. **Minute 272 — First anomaly (Bank feed)**:
   - `m0329` + `m0331`: `n:013` suddenly makes a transaction (`n:074`) with status `n:059` (**large ATM cash withdrawal** — extremely rare compared to the city's routine `n:058` purchases).
   - **Notice: `erya` does NOT sound the alarm yet!** Taking out cash once could just be rent or an emergency; a single signal is never enough to accuse someone.
3. **Minute 276 — Second anomaly (Telecom feed)**:
   - `m0332`: Carrier call metadata logs `n:013` suddenly calling an unfamiliar number `n:037` (a pawnshop gun broker) he had never contacted before.
4. **Minute 282 — Red alert! POI spotted 3 hours early!**
   - The bank's **"rare large-cash anomaly"** + the carrier's **"unusual new contact"** come from two completely independent sensor families. `erya` connects them to `n:013` and triggers a formal `wake` alert — **181 minutes (over 3 hours) before the episode's lethal crisis at minute 463**.
5. **Minute 320 — Third confirmation (Door badge feed)**:
   - `m0384`: The building badge system logs `n:013` using a master key off-hours to enter Apartment 4B (`n:041`), a unit historically used *only* by tenant Lily — immediately firing an **"unauthorized intrusion into an exclusive asset"** alert.

---

## 3. What Do the Rules Mean, and How Do They Find a POI?

The lab evolved through two generations: **`v1` (too rigid) → `v2` (working)**.

### Why `v1` ([rules.mg](https://github.com/lonegunmanb/erya/blob/7553bf2902bc9d9b586072592b8e1f9e7f5a0ea591a1b1841c307a2569b3e0cd/examples/poi/rules.mg)) Stayed Silent
In `v1`, false alarms were zero, but it missed every protagonist in the first 3 episodes due to two intuitive flaws:
1. **An impossible "4-hour zero-blindspot guarantee"**: `v1` refused to judge whether someone acted unusually unless a single uninterrupted `coverage` certificate proved *zero blind spots across the entire city for 240 straight minutes*. Street cameras and banks can never issue that guarantee, and even hourly door-badge logs were rejected over 3-minute rotation gaps.
2. **1-hop "nearsightedness"**: Every bank purchase prints a brand-new receipt ID (`n:063` → `n:069` → `n:074`). `v1` only looked 1 hop out (`Person → Receipt ID`), saw a new ID every time, and completely missed the `Small (n:058) → Large (n:059)` jump written on the back of the receipt.

### The 4 Plain-Sense Principles Behind `v2` ([rules_v2.mg](https://github.com/lonegunmanb/erya/blob/7553bf2902bc9d9b586072592b8e1f9e7f5a0ea591a1b1841c307a2569b3e0cd/examples/poi/rules_v2.mg))
With zero episode hardcoding and zero access to names or roles (`person` is hidden from discovery), `v2` uses four universal rules:

1. **Separate "seeing something unusual" from "proving someone was missing"**:
   - Proving someone *skipped a scheduled shift* still requires door-badge/HR coverage (now allowing segmented hourly logs with `>= 90%` duty cycle).
   - Spotting *unusual positive behavior* only requires the city's sensor channel to have normal background traffic — no impossible 4-hour city-wide guarantee.
2. **Look past one-off receipts & check city-wide rarity**:
   - Rules follow two hops: **`Person → One-Off Receipt/Event → Status Tier`**.
   - If 95%+ of the city's transactions are `n:058` and suddenly only 1–2 people trigger `n:059`, the engine marks a **high-salience rarity lead (`rarity`)**.
3. **Spot "private territory intrusion" & "unfamiliar targeting"**:
   - **Exclusive asset intrusion (`intrusion`)**: If a laptop, bank account, or apartment was historically used only by Person A, and an unscheduled outsider B suddenly accesses it (e.g., Ernie sneaking into 4B, or hacker Root breaching Scott's laptop), both parties get a strong lead.
   - **Stranger targeting (`targeting`) & acute incident co-exposure (`exposure`)**: Someone looking up or attacking a person they have zero prior history with, or appearing at the exact scene of a rare 911 emergency.
4. **Never trust a single witness (the anti-false-alarm core)**:
   - Leads are split into **Strong (`salient`)** (restraining-order breach, rare anomaly, private intrusion, traffic spike, incident co-exposure, stranger targeting) and **Weak (`context`)** (visiting a new place, arriving late to a formal shift).
   - A formal red alert (`wake`) requires **at least one Strong lead** (Weak + Weak *never* fires) **AND two completely disjoint physical sensor families** (e.g., Bank + Telecom, or Badge + CCTV — a sensor or news reprint can never corroborate itself).

---

## 4. Stress Test: "A Busy Ordinary Day" (`ctrl-ordinary-day`) — Who Lives There, What Traps Were Planted, and How `erya` Avoided False Alarms

To make sure `v2` didn't simply become trigger-happy, an isolated agent (forbidden from reading our rules) generated a **100% crime-free, busy ordinary city day**: [cases/ctrl-ordinary-day/](https://github.com/lonegunmanb/erya/tree/7553bf2902bc9d9b586072592b8e1f9e7f5a0ea591a1b1841c307a2569b3e0cd/examples/poi/cases/ctrl-ordinary-day) (485 rows, 80 entities, 24 ordinary citizens).

### Who Lives in This Ordinary Day?
Drawn directly from [entities.csv](https://github.com/lonegunmanb/erya/blob/7553bf2902bc9d9b586072592b8e1f9e7f5a0ea591a1b1841c307a2569b3e0cd/examples/poi/cases/ctrl-ordinary-day/entities.csv):
- **School**: Elementary school teacher `n:001` and colleague `n:002`.
- **Office & Home**: Software engineer `n:003` and graphic designer spouse `n:004`; downtown coworkers `n:005`, `n:006` and manager `n:007`.
- **Community Clinic**: Nurse `n:008`, physician `n:009`, receptionist `n:010`.
- **Neighborhood & City Services**: Grocery/bakery/coffee/new-bookstore owners (`n:011`–`n:014`), two patrol officers (`n:015`–`n:016`), two commuting motorists (`n:017`–`n:018`), elderly resident `n:019`, municipal tree-trimmer `n:020`, civic newsletter editor `n:021`, university bursar/landlord `n:022`, shopper `n:023`, and parcel courier `n:024`.

### The 7 Benign Life Traps We Planted vs. How `erya` Handled Them

| # | Benign Trap | What Happens in the Simulation | `erya` v2 Result & Why It Didn't False-Alarm |
|---|---|---|---|
| **1** | **Teacher tries a new lunch spot** | Teacher `n:001` skips her usual café and tries a new bistro `n:041` | **0 false alarms.** Visiting a new place is only a Weak (`context`) lead; without a Strong lead, it stays silent. |
| **2** | **One-off large rent/tuition wire** | Engineer `n:003` wires a large tuition/rent payment (`n:069`) to `n:022` | **0 false alarms.** Even though the bank flags 1 Strong `rarity` lead, his other feeds (badge, phone, web, CCTV) are completely normal — **a single sensor never wakes the system**. |
| **3** | **Two coworkers visit a new bookstore** | Coworkers `n:005` and `n:006` check out a newly opened bookstore/gym `n:042` together | **0 false alarms.** They already share workplace history (never mistaken for stranger targeting), and visiting a new shop is Weak-only. |
| **4** | **Nurse arrives 7 minutes late** | Clinic nurse `n:008` has a formal shift `360..375`, gets delayed on the metro, calls in, and badges at `382` | **0 false alarms.** Missing the grace period creates only a Weak `unmet` lead; even paired with a transit detour, Weak + Weak never triggers an alert. |
| **5** | **Mistaken 911 noise tip, later retracted** | Elderly resident `n:019` reports tree-trimmer `n:020` to 911; patrol verifies and retracts via `withdraw` | **0 false alarms.** Before withdrawal, single-source gating holds it back; once `withdraw` arrives, `erya`'s ledger immediately strips it from all active windows. |
| **6** | **Local news reprint (`copy`)** | Civic editor `n:021` publishes a street-fair notice, later reprinted via `copy` | **0 false alarms.** Provenance tracing collapses `copy` back to the original root observation, preventing fake "two-source" corroboration. |
| **7** | **Minor parking-lot fender-bender** | Commuters `n:017` and `n:018` have a no-injury scrape at plaza `n:043`; 911 patrol writes a report | **1 low-rate alert** (the only alert in 8.6 hours: `0.115/hr`), because `n:018` appeared on an unfamiliar plaza CCTV *and* a 911 CAD dispatch linked to him. In a full system, a quick brain check clears a no-injury scrape in 1 second — we deliberately avoided overfitting this edge case. |

---

## 5. Full Benchmark Results (100% Verified on Real `erya` Go Kernel)

Every run below was differentially verified tick-by-tick against the real `erya` Go kernel (`internal/domain` / `mangle-go`, ~2–25ms/tick) and compared against a naive **same-budget frequency baseline** ("just alert on whoever appears most often so far").

### A. Development & Control Suite

| Case | Episode / Scenario | Scale | `v1` | Freq Baseline | Frozen `v2` (Real Go Kernel) | Bystander False Alarms |
|---|---|---|---|---|---|---|
| [`poi-s01e07`](https://github.com/lonegunmanb/erya/tree/7553bf2902bc9d9b586072592b8e1f9e7f5a0ea591a1b1841c307a2569b3e0cd/examples/poi/cases/poi-s01e07) | *Witness* (Teacher witnesses mob hit) | 555 rows / 73 entities | 0 | 0 | **Hit Charlie Burton** (`t=295`) | **0** |
| [`poi-s01e11`](https://github.com/lonegunmanb/erya/tree/7553bf2902bc9d9b586072592b8e1f9e7f5a0ea591a1b1841c307a2569b3e0cd/examples/poi/cases/poi-s01e11) | *Super* (Super / Stalker / Avenger) | 506 rows / 90 entities | 0 | 0 | **3/3 hit**: Ernie (**181m early**), Derek (`t=382`), Rick (**134m early** clue) | **0** |
| [`poi-s01e13`](https://github.com/lonegunmanb/erya/tree/7553bf2902bc9d9b586072592b8e1f9e7f5a0ea591a1b1841c307a2569b3e0cd/examples/poi/cases/poi-s01e13) | *Root Cause* (Hacker frame-up) | 340 rows / 94 entities | 0 | 0 | **Hit Scott Powell (77m early)**, Matheson (`t=502`), Root clue (`t=385`) | **0** |
| [`ctrl-ordinary-day`](https://github.com/lonegunmanb/erya/tree/7553bf2902bc9d9b586072592b8e1f9e7f5a0ea591a1b1841c307a2569b3e0cd/examples/poi/cases/ctrl-ordinary-day) | **Busy Ordinary Day (Benign Control)** | 485 rows / 80 entities | 0 | 0 | **6/7 traps cleanly ignored**, 1 minor fender-bender alert | 1 fender-bender |

### B. Unseen Holdout Suite (Frozen `v2` — Zero Rule Edits)

| Case | Episode / Scenario | Scale | `v1` | Freq Baseline | Frozen `v2` (Real Go Kernel) | Bystander False Alarms |
|---|---|---|---|---|---|---|
| [`poi-s01e14`](https://github.com/lonegunmanb/erya/tree/7553bf2902bc9d9b586072592b8e1f9e7f5a0ea591a1b1841c307a2569b3e0cd/examples/poi/cases/poi-s01e14) | *Wolf and Cub* (Teen revenge) | 463 rows / 87 entities | 0 | 0 | **2/2 hit**: Darren (**37m early**), Brick (**71m early** wake, **97m early** clue) | **0** (only Darren & Brick out of 87) |
| [`poi-s01e16`](https://github.com/lonegunmanb/erya/tree/7553bf2902bc9d9b586072592b8e1f9e7f5a0ea591a1b1841c307a2569b3e0cd/examples/poi/cases/poi-s01e16) | *Risk* (Wall Street short-squeeze) | 420 rows / 95 entities | 0 | 0 | **Hit Adam Saunders (82m early)**, Paul (**169m early**), Victor (**187m early** clue) | **0** (only Adam & Paul out of 95) |
| [`poi-s02e09`](https://github.com/lonegunmanb/erya/tree/7553bf2902bc9d9b586072592b8e1f9e7f5a0ea591a1b1841c307a2569b3e0cd/examples/poi/cases/poi-s02e09) | *C.O.D.* (Sparse background, 306 rows) | 306 rows / 85 entities | 0 | 0 | Missed cab driver (hit crime hotel `n:049`); exposed sparse cold start | **0** |
| [`poi-s02e09-dense`](https://github.com/lonegunmanb/erya/tree/7553bf2902bc9d9b586072592b8e1f9e7f5a0ea591a1b1841c307a2569b3e0cd/examples/poi/cases/poi-s02e09-dense) | *C.O.D.* (**Normal urban traffic density**, zero `coverage`) | 595 rows / 129 entities | 0 | 0 | **Hit Fermin Ordonez (88m early)** + both victims Aziz (**25m early** clue) & Pushkov | 1 active detective (`Det. Carter`); **0** across 125 citizens |

**Bottom line**: Under normal urban background traffic, frozen `v2` achieved **6/6 (100%) primary POI recall** across 6 diverse episodes (up to **181 minutes early**) with near-zero bystander false alarms — compared to **0/6** for both `v1` and the frequency baseline.

---

## 6. Reproduce It Yourself (3 Minutes)

Requires **Python 3.10+** (standard library only) and **Go**. From `examples/poi/`:

```bash
cd examples/poi

# 1. Run unit checks (anonymity, anti-cheat, 20 synthetic scenarios)
python verify.py

# 2. Run any episode or the ordinary-day control on the real erya Go kernel
python run_case.py run poi-s01e11 --version v2 --erya ../..
python run_case.py run poi-s01e14 --version v2 --erya ../..
python run_case.py run poi-s01e16 --version v2 --erya ../..
python run_case.py run poi-s02e09-dense --version v2 --erya ../..
python run_case.py run ctrl-ordinary-day --version v2 --erya ../..

# 3. Add and blind-test a brand-new episode
python run_case.py init my-episode --title "Episode Title"
# Populate cases/my-episode/ following AGENT_INGEST_PROMPT.md, then:
python run_case.py validate my-episode
python run_case.py run my-episode --version v2 --erya ../..
```

For full chronological logs and ingestion rules, see [FINDINGS.md](https://github.com/lonegunmanb/erya/blob/7553bf2902bc9d9b586072592b8e1f9e7f5a0ea591a1b1841c307a2569b3e0cd/examples/poi/FINDINGS.md), [templates/contract.csv](https://github.com/lonegunmanb/erya/blob/7553bf2902bc9d9b586072592b8e1f9e7f5a0ea591a1b1841c307a2569b3e0cd/examples/poi/templates/contract.csv), the 20 synthetic unit scenarios in [data/](https://github.com/lonegunmanb/erya/tree/7553bf2902bc9d9b586072592b8e1f9e7f5a0ea591a1b1841c307a2569b3e0cd/examples/poi/data), and [AGENT_INGEST_PROMPT.md](https://github.com/lonegunmanb/erya/blob/7553bf2902bc9d9b586072592b8e1f9e7f5a0ea591a1b1841c307a2569b3e0cd/examples/poi/AGENT_INGEST_PROMPT.md).
