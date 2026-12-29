"""Real Adjusted Stock-Price Reality Audit for examples/sec (Zero Self-Deception).

Audits the frozen 2024+2025 blind-holdout alert baskets against real split- and
dividend-adjusted daily prices (`adjclose` from Yahoo Finance v8 chart API) and
both SPY (S&P 500) and IWM (Russell 2000 Small-Cap) benchmarks.

Enforces all 5 Anti-Self-Deception Iron Laws:
  1. Strict T+1 Close entry (separates pre-90d drift, 2-day announcement shock,
     and post-T+1 tradable 30d/90d returns).
  2. Dual benchmarks: SPY and IWM (eliminates small-cap underperformance illusion).
  3. Un-winsorized equal-weight Mean alongside Median, plus +50%/+100% short-squeeze
     blowup rates.
  4. Split/dividend-adjusted closes (`adjclose`); delisted stocks settled at last
     real traded print (NEVER manually filled with $0).
  5. 100% accounting of unpriced/missing tickers via `submissions.zip` autopsy
     (bankruptcy/delisting vs M&A buyout vs OTC/other).
"""
from __future__ import annotations

import csv
import datetime as dt
import hashlib
import json
import re
import statistics
import time
import urllib.error
import urllib.parse
import urllib.request
import zipfile
from bisect import bisect_left, bisect_right
from collections import Counter, defaultdict
from concurrent.futures import ThreadPoolExecutor, as_completed
from dataclasses import asdict, dataclass
from pathlib import Path

from adapter_sec_edgar import (
    CACHE_DIR,
    SLICES,
    SUBMISSIONS_ZIP,
    collect_baseline_active_ciks,
    norm_cik,
    read_tsv_from_zip,
)
from baselines import run_naive_insider_net_sell
from engine import read
from run_strata_report import (
    ALL_ADVERSE_STATES,
    CORP_DISTRESS_STATES,
    _val_id,
    extract_exp_b_alerts,
    load_gold_strata,
)
from schema import ROOT

PRICE_CACHE_DIR = CACHE_DIR.parent / "sec-prices"
HOLDOUT_SPECS = {s.name: s for s in SLICES if s.name in ("sec-2024h2-holdout", "sec-2025h2-holdout")}


@dataclass
class AlertPriceAudit:
    cik: str
    company_name: str
    ticker: str
    slice_name: str
    wake_date: str
    trigger_bucket: str
    trigger_states: list[str]
    gold_stratum: str
    blowup_date: str | None
    pre_90_to_m1_stock: float | None
    shock_m1_to_p1_stock: float | None
    post_30d_stock: float | None
    post_90d_stock: float | None
    post_90d_short_raw: float | None
    post_90d_alpha_spy: float | None
    post_90d_alpha_iwm: float | None
    to_blowup_stock: float | None
    p_m1: float | None = None
    p_p1: float | None = None
    p_p90: float | None = None
    d_p1: str | None = None
    d_end_90: str | None = None
    truncated_early: bool = False
    missing_reason: str | None = None


def norm_yahoo_symbol(sym: str) -> str:
    s = (sym or "").strip().upper()
    s = re.sub(r"[^A-Z0-9.\-]", "", s)
    if not s or s in ("NONE", "NA", "N/A", "NULL", "UNKNOWN"):
        return ""
    return s.replace(".", "-")


def fetch_yahoo_daily(symbol: str, start_ts: int, end_ts: int) -> tuple[list[str], list[float]] | None:
    """Fetch split/dividend-adjusted daily closes via Yahoo Finance v8 chart JSON (cached)."""
    PRICE_CACHE_DIR.mkdir(parents=True, exist_ok=True)
    safe = re.sub(r"[^A-Za-z0-9_\-]", "_", symbol)
    cache_path = PRICE_CACHE_DIR / f"{safe}.json"
    if cache_path.exists():
        cached = json.loads(cache_path.read_text(encoding="utf8"))
        if cached.get("ok"):
            return cached["dates"], cached["closes"]
        return None

    url = (
        f"https://query1.finance.yahoo.com/v8/finance/chart/{urllib.parse.quote(symbol)}"
        f"?period1={start_ts}&period2={end_ts}&interval=1d&events=div,split"
    )
    req = urllib.request.Request(
        url,
        headers={
            "User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36",
            "Accept": "application/json",
        },
    )
    for attempt in range(3):
        try:
            with urllib.request.urlopen(req, timeout=12) as resp:
                data = json.loads(resp.read().decode("utf-8", errors="replace"))
            chart = data.get("chart", {})
            if chart.get("error") or not chart.get("result"):
                cache_path.write_text(json.dumps({"ok": False}), encoding="utf8")
                return None
            res = chart["result"][0]
            ts_list = res.get("timestamp") or []
            ind = res.get("indicators", {})
            adj_arr = (ind.get("adjclose") or [{}])[0].get("adjclose")
            if not adj_arr:
                adj_arr = (ind.get("quote") or [{}])[0].get("close")
            if not ts_list or not adj_arr:
                cache_path.write_text(json.dumps({"ok": False}), encoding="utf8")
                return None
            by_date: dict[str, float] = {}
            for ts, px in zip(ts_list, adj_arr):
                if px is None or px <= 0:
                    continue
                d_str = dt.datetime.fromtimestamp(ts, tz=dt.timezone.utc).strftime("%Y-%m-%d")
                by_date[d_str] = float(px)
            if not by_date:
                cache_path.write_text(json.dumps({"ok": False}), encoding="utf8")
                return None
            dates = sorted(by_date.keys())
            closes = [by_date[d] for d in dates]
            cache_path.write_text(json.dumps({"ok": True, "dates": dates, "closes": closes}), encoding="utf8")
            return dates, closes
        except urllib.error.HTTPError as e:
            if e.code == 404:
                cache_path.write_text(json.dumps({"ok": False}), encoding="utf8")
                return None
            if e.code in (429, 500, 502, 503):
                time.sleep(0.8 * (attempt + 1))
                continue
            cache_path.write_text(json.dumps({"ok": False}), encoding="utf8")
            return None
        except Exception:
            time.sleep(0.5 * (attempt + 1))
    return None


def lookup_prices_strict_pit(
    dates: list[str],
    closes: list[float],
    d0: str,
    d_minus_90: str,
    d_plus_30: str,
    d_plus_90: str,
    blowup_date: str | None = None,
) -> dict | None:
    """Strictly leak-free T-1 and T+1 price extraction on sorted YYYY-MM-DD trading days."""
    idx_m1 = bisect_left(dates, d0) - 1
    idx_p1 = bisect_right(dates, d0)
    if idx_m1 < 0 or idx_p1 >= len(dates):
        return None
    # Verify trading days are genuinely near D0 (within 15 calendar days; rejects zombie/recycled series)
    dt0 = dt.date.fromisoformat(d0)
    dt_m1 = dt.date.fromisoformat(dates[idx_m1])
    dt_p1 = dt.date.fromisoformat(dates[idx_p1])
    if (dt0 - dt_m1).days > 15 or (dt_p1 - dt0).days > 15:
        return None

    p_m1, p_p1 = closes[idx_m1], closes[idx_p1]
    if p_m1 <= 0 or p_p1 <= 0:
        return None

    idx_m90 = bisect_left(dates, d_minus_90)
    p_m90 = closes[idx_m90] if (idx_m90 < idx_m1 and closes[idx_m90] > 0) else None

    def forward_close(target_date: str) -> tuple[float | None, str | None, bool]:
        idx = bisect_left(dates, target_date)
        if idx < len(dates):
            return closes[idx], dates[idx], False
        if len(dates) - 1 > idx_p1:
            return closes[-1], dates[-1], True
        return None, None, False

    p_p30, _d30, trunc30 = forward_close(d_plus_30)
    p_p90, d_end_90, trunc90 = forward_close(d_plus_90)

    to_blowup = None
    if blowup_date and blowup_date > dates[idx_p1]:
        # Price right before blowup (strictly before blowup_date) or last print
        idx_b = bisect_left(dates, blowup_date) - 1
        if idx_b > idx_p1:
            to_blowup = (closes[idx_b] - p_p1) / p_p1

    return dict(
        d_m1=dates[idx_m1],
        d_p1=dates[idx_p1],
        p_m1=p_m1,
        p_p1=p_p1,
        p_p90=p_p90,
        d_end_90=d_end_90,
        pre_90_to_m1=((p_m1 - p_m90) / p_m90) if p_m90 else None,
        shock_m1_to_p1=(p_p1 - p_m1) / p_m1,
        post_30d=((p_p30 - p_p1) / p_p1) if p_p30 else None,
        post_90d=((p_p90 - p_p1) / p_p1) if p_p90 else None,
        to_blowup=to_blowup,
        truncated=trunc30 or trunc90,
    )


def bench_return(b_dates: list[str], b_closes: list[float], d_start: str, d_end: str) -> float | None:
    i1 = bisect_left(b_dates, d_start)
    i2 = bisect_left(b_dates, d_end)
    if i1 >= len(b_dates) or i2 >= len(b_dates):
        return None
    p1, p2 = b_closes[i1], b_closes[i2]
    if p1 <= 0 or p2 <= 0:
        return None
    return (p2 - p1) / p1


def autopsy_missing_cik(sub_zf: zipfile.ZipFile, valid_files: set[str], cik: str) -> str:
    """Iron Law 5: classify why a ticker has no Yahoo price data via SEC submissions.zip."""
    fname = f"CIK{cik}.json"
    if fname not in valid_files:
        return "no_sec_json"
    data = json.loads(sub_zf.read(fname).decode("utf-8", errors="replace"))
    recent = data.get("filings", {}).get("recent", {})
    forms = [str(f).upper() for f in recent.get("form", [])[:60]]
    items_list = recent.get("items", [])[:60]
    has_bankrupt = False
    has_delist = False
    has_ma = False
    for f, it in zip(forms, items_list):
        it_s = ",".join(it) if isinstance(it, list) else str(it)
        if f in ("8-K", "8-K/A") and "1.03" in it_s:
            has_bankrupt = True
        if f in ("25", "25-NSE", "15-12B", "15-12G") or (f in ("8-K", "8-K/A") and "3.01" in it_s):
            has_delist = True
        if f in ("DEFM14A", "SC 13E3", "SC TO-T", "S-4") or (f in ("8-K", "8-K/A") and "2.01" in it_s):
            has_ma = True
    if has_bankrupt:
        return "bankruptcy_1.03_delisted"
    if has_ma:
        return "ma_buyout_delisted"
    if has_delist:
        return "delisted_form25_or_3.01"
    return "otc_or_ticker_changed"


def summarize_short_basket(records: list[AlertPriceAudit]) -> dict:
    valid = [r for r in records if r.post_90d_stock is not None]
    n = len(valid)
    if n == 0:
        return {"total_alerts": len(records), "priced_alerts": 0, "unpriced_missing": len(records)}
    raw_shorts = [r.post_90d_short_raw for r in valid if r.post_90d_short_raw is not None]
    raw_30 = [-r.post_30d_stock for r in valid if r.post_30d_stock is not None]
    alpha_spy = [r.post_90d_alpha_spy for r in valid if r.post_90d_alpha_spy is not None]
    alpha_iwm = [r.post_90d_alpha_iwm for r in valid if r.post_90d_alpha_iwm is not None]
    pre_drops = [r.pre_90_to_m1_stock for r in valid if r.pre_90_to_m1_stock is not None]
    shocks = [r.shock_m1_to_p1_stock for r in valid if r.shock_m1_to_p1_stock is not None]

    already_crashed_30pct = sum(
        1
        for r in valid
        if r.pre_90_to_m1_stock is not None
        and r.shock_m1_to_p1_stock is not None
        and ((1.0 + r.pre_90_to_m1_stock) * (1.0 + r.shock_m1_to_p1_stock) - 1.0) <= -0.30
    )
    squeeze_50 = sum(1 for r in valid if (r.post_90d_stock or 0.0) >= 0.50)
    squeeze_100 = sum(1 for r in valid if (r.post_90d_stock or 0.0) >= 1.00)
    missing_reasons = Counter(r.missing_reason for r in records if r.post_90d_stock is None)

    return dict(
        total_alerts=len(records),
        priced_alerts=n,
        unpriced_missing=len(records) - n,
        missing_autopsy=dict(missing_reasons),
        already_down_30pct_before_entry_ratio=round(already_crashed_30pct / n, 4),
        median_pre_90d_stock_ret=round(statistics.median(pre_drops), 4) if pre_drops else None,
        median_2day_announcement_shock=round(statistics.median(shocks), 4) if shocks else None,
        raw_short_30d_win_rate=round(sum(1 for x in raw_30 if x > 0) / len(raw_30), 4) if raw_30 else None,
        raw_short_30d_mean=round(statistics.mean(raw_30), 4) if raw_30 else None,
        raw_short_90d_win_rate=round(sum(1 for x in raw_shorts if x > 0) / len(raw_shorts), 4),
        raw_short_90d_median=round(statistics.median(raw_shorts), 4),
        raw_short_90d_mean_equal_weight=round(statistics.mean(raw_shorts), 4),
        alpha_vs_spy_90d_win_rate=round(sum(1 for x in alpha_spy if x > 0) / len(alpha_spy), 4),
        alpha_vs_spy_90d_median=round(statistics.median(alpha_spy), 4),
        alpha_vs_spy_90d_mean=round(statistics.mean(alpha_spy), 4),
        alpha_vs_iwm_90d_win_rate=round(sum(1 for x in alpha_iwm if x > 0) / len(alpha_iwm), 4),
        alpha_vs_iwm_90d_median=round(statistics.median(alpha_iwm), 4),
        alpha_vs_iwm_90d_mean=round(statistics.mean(alpha_iwm), 4),
        squeeze_up_50pct_rate=round(squeeze_50 / n, 4),
        squeeze_up_100pct_rate=round(squeeze_100 / n, 4),
    )


def main():
    start_ts = int(dt.datetime(2023, 9, 1, tzinfo=dt.timezone.utc).timestamp())
    end_ts = int(dt.datetime(2026, 12, 1, tzinfo=dt.timezone.utc).timestamp())

    # 1. Fetch SPY & IWM benchmarks first
    spy_res = fetch_yahoo_daily("SPY", start_ts, end_ts)
    iwm_res = fetch_yahoo_daily("IWM", start_ts, end_ts)
    assert spy_res and iwm_res, "Failed to fetch SPY/IWM benchmarks!"
    spy_dates, spy_closes = spy_res
    iwm_dates, iwm_closes = iwm_res

    # 2. Extract exact 2024+2025 holdout baskets & map anon_id -> CIK + candidate tickers
    baskets: dict[str, list[tuple[str, str, int, str, list[str], dict | None]]] = {
        "naive_insider_net_sell": [],
        "erya_v4_wake": [],
        "erya_corp_held": [],
    }
    cik_meta: dict[str, dict] = {}
    cik_f4_tickers: dict[str, list[str]] = defaultdict(list)

    with zipfile.ZipFile(SUBMISSIONS_ZIP) as sub_zf:
        valid_files = set(sub_zf.namelist())

        for slice_name, spec in HOLDOUT_SPECS.items():
            case_dir = ROOT / "cases" / slice_name
            rows = read(case_dir / "tx_stream.csv")
            meta = json.loads((case_dir / "case_meta.json").read_text(encoding="utf8"))
            eval_start = int(meta["baseline_end"])
            w = min(int(meta["window_hours"]), eval_start // 4)
            w_sal = 2 * w
            gold = load_gold_strata(case_dir / "sealed-gold-strata.csv")

            ciks = collect_baseline_active_ciks(spec, valid_files)
            anon_to_cik = {
                "n:" + hashlib.sha256(f"{spec.salt}:issuer:{c}".encode("utf-8")).hexdigest()[:8]: c
                for c in ciks
            }

            # Contemporaneous Form 3/4/5 tickers for sampled CIKs
            sampled_set = set(ciks)
            for zname in spec.all_f345_zips:
                zpath = CACHE_DIR / zname
                if not zpath.exists():
                    continue
                with zipfile.ZipFile(zpath) as zf:
                    for r in read_tsv_from_zip(zf, "SUBMISSION.tsv"):
                        c = norm_cik(r.get("ISSUERCIK", ""))
                        if c in sampled_set:
                            sym = norm_yahoo_symbol(r.get("ISSUERTRADINGSYMBOL", ""))
                            if sym and sym not in cik_f4_tickers[c]:
                                cik_f4_tickers[c].append(sym)

            # Map adverse value IDs back to readable statutory names
            val_names = {_val_id(spec.salt, s): s for s in ALL_ADVERSE_STATES}
            doc_at = {r["x"]: r["y"] for r in rows if r["op"] == "edge" and r["r"] == "at"}
            iss_adv_events: dict[str, list[tuple[int, str]]] = defaultdict(list)
            for r in rows:
                if r["op"] == "edge" and r["r"] == "state" and r["y"] in val_names:
                    iss = doc_at.get(r["x"])
                    if iss:
                        iss_adv_events[iss].append((r["k"], val_names[r["y"]]))

            dual_wake, corp_held = extract_exp_b_alerts(rows, spec.salt, eval_start, w_sal)
            tr_naive = run_naive_insider_net_sell(rows, eval_start=eval_start, budget=max(1, len(dual_wake)))
            naive_alerts: dict[str, int] = {}
            for step in tr_naive:
                for wk in step["wake"]:
                    for iss in wk["issuers"]:
                        naive_alerts.setdefault(iss, step["known"])

            for bname, amap in (
                ("naive_insider_net_sell", naive_alerts),
                ("erya_v4_wake", dual_wake),
                ("erya_corp_held", corp_held),
            ):
                for iss, t_alert in amap.items():
                    cik = anon_to_cik.get(iss)
                    if not cik:
                        continue
                    # Trigger states up to t_alert
                    trig = sorted({st for tk, st in iss_adv_events.get(iss, ()) if tk <= t_alert and (t_alert - tk) < w_sal})
                    has_overt = any(st in CORP_DISTRESS_STATES for st in trig)
                    bucket = "overt_distress" if has_overt else "stealth_topology"
                    baskets[bname].append((slice_name, cik, t_alert, bucket, trig, gold.get(iss)))

        # Gather SEC submissions metadata (company name + tickers) for all alerted CIKs
        all_ciks = {item[1] for blist in baskets.values() for item in blist}
        for cik in all_ciks:
            fname = f"CIK{cik}.json"
            name = f"CIK_{cik}"
            sub_tickers: list[str] = []
            if fname in valid_files:
                dj = json.loads(sub_zf.read(fname).decode("utf-8", errors="replace"))
                name = dj.get("name") or name
                sub_tickers = [norm_yahoo_symbol(t) for t in (dj.get("tickers") or []) if norm_yahoo_symbol(t)]
            cands: list[str] = []
            for s in cik_f4_tickers.get(cik, []) + sub_tickers:
                if s and s not in cands:
                    cands.append(s)
            for s in list(cands):
                sq = s + "Q"
                if sq not in cands:
                    cands.append(sq)
            cik_meta[cik] = {"name": name, "candidates": cands}

        # 3. Fetch adjusted daily prices concurrently for all candidate tickers
        all_syms = sorted({s for m in cik_meta.values() for s in m["candidates"]})
        print(f"Fetching/loading cached prices for {len(all_ciks)} unique CIKs ({len(all_syms)} candidate symbols)...", flush=True)
        price_map: dict[str, tuple[list[str], list[float]] | None] = {}
        with ThreadPoolExecutor(max_workers=8) as ex:
            futs = {ex.submit(fetch_yahoo_daily, sym, start_ts, end_ts): sym for sym in all_syms}
            for fut in as_completed(futs):
                sym = futs[fut]
                price_map[sym] = fut.result()

        # 4. Evaluate each basket strictly with T+1 entry
        audited: dict[str, list[AlertPriceAudit]] = {}
        for bname, items in baskets.items():
            recs: list[AlertPriceAudit] = []
            for slice_name, cik, t_alert, bucket, trig, g_info in items:
                spec = HOLDOUT_SPECS[slice_name]
                d0_dt = spec.epoch_date + dt.timedelta(days=t_alert // 24)
                d0 = d0_dt.isoformat()
                dm90 = (d0_dt - dt.timedelta(days=90)).isoformat()
                dp30 = (d0_dt + dt.timedelta(days=30)).isoformat()
                dp90 = (d0_dt + dt.timedelta(days=90)).isoformat()

                g_strat = g_info["stratum"] if g_info else "none"
                b_date = None
                if g_info:
                    b_ts = g_info["hard_deadline"] if g_info.get("hard_deadline") else g_info["any_deadline"]
                    b_date = (spec.epoch_date + dt.timedelta(days=b_ts // 24)).isoformat()

                matched_sym = ""
                px_info = None
                for sym in cik_meta[cik]["candidates"]:
                    ser = price_map.get(sym)
                    if not ser:
                        continue
                    res = lookup_prices_strict_pit(ser[0], ser[1], d0, dm90, dp30, dp90, blowup_date=b_date)
                    if res is not None:
                        matched_sym = sym
                        px_info = res
                        break

                if px_info is None:
                    reason = autopsy_missing_cik(sub_zf, valid_files, cik)
                    recs.append(
                        AlertPriceAudit(
                            cik=cik,
                            company_name=cik_meta[cik]["name"],
                            ticker=(cik_meta[cik]["candidates"][0] if cik_meta[cik]["candidates"] else ""),
                            slice_name=slice_name,
                            wake_date=d0,
                            trigger_bucket=bucket,
                            trigger_states=trig,
                            gold_stratum=g_strat,
                            blowup_date=b_date,
                            pre_90_to_m1_stock=None,
                            shock_m1_to_p1_stock=None,
                            post_30d_stock=None,
                            post_90d_stock=None,
                            post_90d_short_raw=None,
                            post_90d_alpha_spy=None,
                            post_90d_alpha_iwm=None,
                            to_blowup_stock=None,
                            missing_reason=reason,
                        )
                    )
                    continue

                post90 = px_info["post_90d"]
                raw_short = (-post90) if post90 is not None else None
                a_spy = a_iwm = None
                if post90 is not None and px_info["d_p1"] and px_info["d_end_90"]:
                    r_spy = bench_return(spy_dates, spy_closes, px_info["d_p1"], px_info["d_end_90"])
                    r_iwm = bench_return(iwm_dates, iwm_closes, px_info["d_p1"], px_info["d_end_90"])
                    if r_spy is not None:
                        a_spy = r_spy - post90
                    if r_iwm is not None:
                        a_iwm = r_iwm - post90

                recs.append(
                    AlertPriceAudit(
                        cik=cik,
                        company_name=cik_meta[cik]["name"],
                        ticker=matched_sym,
                        slice_name=slice_name,
                        wake_date=d0,
                        trigger_bucket=bucket,
                        trigger_states=trig,
                        gold_stratum=g_strat,
                        blowup_date=b_date,
                        pre_90_to_m1_stock=round(px_info["pre_90_to_m1"], 4) if px_info["pre_90_to_m1"] is not None else None,
                        shock_m1_to_p1_stock=round(px_info["shock_m1_to_p1"], 4),
                        post_30d_stock=round(px_info["post_30d"], 4) if px_info["post_30d"] is not None else None,
                        post_90d_stock=round(post90, 4) if post90 is not None else None,
                        post_90d_short_raw=round(raw_short, 4) if raw_short is not None else None,
                        post_90d_alpha_spy=round(a_spy, 4) if a_spy is not None else None,
                        post_90d_alpha_iwm=round(a_iwm, 4) if a_iwm is not None else None,
                        to_blowup_stock=round(px_info["to_blowup"], 4) if px_info["to_blowup"] is not None else None,
                        p_m1=round(px_info["p_m1"], 4),
                        p_p1=round(px_info["p_p1"], 4),
                        p_p90=round(px_info["p_p90"], 4) if px_info["p_p90"] is not None else None,
                        d_p1=px_info["d_p1"],
                        d_end_90=px_info["d_end_90"],
                        truncated_early=px_info["truncated"],
                    )
                )
            audited[bname] = recs

    # 5. Build all 4 truth reports
    v4_all = audited["erya_v4_wake"]
    v4_overt = [r for r in v4_all if r.trigger_bucket == "overt_distress"]
    v4_stealth = [r for r in v4_all if r.trigger_bucket == "stealth_topology"]

    # 17 caught pre-blowup hard blowups (4.02 + 1.03)
    hard_caught = [
        r for r in v4_all
        if r.gold_stratum in ("hard_402", "hard_103", "hard_both")
        and r.blowup_date is not None
        and r.wake_date < r.blowup_date
    ]
    hard_priced = [r for r in hard_caught if r.post_90d_stock is not None]

    # Pick 3 early hard catches + 2 honest counterexamples (1 already crashed / 1 short-squeeze)
    early_wins = sorted(
        [r for r in hard_priced if (r.post_90d_short_raw or 0) > 0.15],
        key=lambda r: (r.post_90d_stock or 0),
    )[:3]
    squeeze_fails = sorted(
        [r for r in v4_all if r.post_90d_stock is not None and r.post_90d_stock >= 0.50],
        key=lambda r: -(r.post_90d_stock or 0),
    )[:1]
    already_crashed = sorted(
        [r for r in hard_priced if r.pre_90_to_m1_stock is not None and r.pre_90_to_m1_stock <= -0.35],
        key=lambda r: (r.pre_90_to_m1_stock or 0),
    )[:1]

    report = {
        "baskets": {
            "1_naive_insider_net_sell": summarize_short_basket(audited["naive_insider_net_sell"]),
            "2_erya_v4_wake_all": summarize_short_basket(v4_all),
            "3_erya_v4_overt_distress": summarize_short_basket(v4_overt),
            "4_erya_v4_stealth_topology": summarize_short_basket(v4_stealth),
            "5_erya_corp_distress_held": summarize_short_basket(audited["erya_corp_held"]),
        },
        "hard_blowups_caught_autopsy": {
            "count_total": len(hard_caught),
            "count_priced": len(hard_priced),
            "summary": summarize_short_basket(hard_caught),
            "median_to_blowup_stock_ret": round(
                statistics.median([r.to_blowup_stock for r in hard_priced if r.to_blowup_stock is not None]), 4
            )
            if any(r.to_blowup_stock is not None for r in hard_priced)
            else None,
            "mean_to_blowup_stock_ret": round(
                statistics.mean([r.to_blowup_stock for r in hard_priced if r.to_blowup_stock is not None]), 4
            )
            if any(r.to_blowup_stock is not None for r in hard_priced)
            else None,
            "not_yet_crashed_30pct_count": sum(
                1
                for r in hard_priced
                if r.pre_90_to_m1_stock is not None
                and r.shock_m1_to_p1_stock is not None
                and ((1.0 + r.pre_90_to_m1_stock) * (1.0 + r.shock_m1_to_p1_stock) - 1.0) > -0.30
            ),
            "records": [asdict(r) for r in hard_caught],
        },
        "sample_timelines": {
            "early_hard_catches": [asdict(r) for r in early_wins],
            "counterexamples": [asdict(r) for r in (already_crashed + squeeze_fails)],
        },
    }

    out_path = ROOT / "out" / "price_reality_audit.json"
    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_text(json.dumps(report, ensure_ascii=False, indent=2), encoding="utf8")
    print(json.dumps({"baskets": report["baskets"], "hard_caught_summary": {k: v for k, v in report["hard_blowups_caught_autopsy"].items() if k != "records"}, "samples": report["sample_timelines"]}, ensure_ascii=False, indent=2))


if __name__ == "__main__":
    main()
