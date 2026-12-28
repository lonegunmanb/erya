"""Batch replay and real Erya Go kernel differential runner for examples/insurance v2."""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import subprocess
import tempfile
from pathlib import Path

from engine import read, replay
from schema import ROOT, W, W_SALIENT


def dump(obj):
    return json.dumps(obj, ensure_ascii=False, sort_keys=True, separators=(",", ":"))


def fingerprint():
    files = ["rules.mg", "schema.py", "engine.py", "lab.py", "grade.py", "native/lab_test.go.overlay"]
    return hashlib.sha256(b"".join((ROOT / f).read_bytes() for f in files)).hexdigest()


def native(repo: Path, packet: dict):
    repo = repo.resolve()
    if "module github.com/lonegunmanb/erya" not in (repo / "go.mod").read_text():
        raise ValueError("Erya checkout required")
    with tempfile.TemporaryDirectory() as td:
        tmp = Path(td)
        data = tmp / "packet.json"
        data.write_text(dump(packet), encoding="utf8")
        overlay = tmp / "overlay.json"
        dest = repo / "internal/domain/zz_insurance_lab_test.go"
        if dest.exists():
            raise FileExistsError(dest)
        overlay.write_text(
            dump({"Replace": {str(dest): str(ROOT / "native/lab_test.go.overlay")}}),
            encoding="utf8",
        )
        subprocess.run(
            [
                "go",
                "test",
                "-count=1",
                "-vet=off",
                "-run",
                "^TestEryaInsuranceLab$",
                "-v",
                "-overlay",
                str(overlay),
                "./internal/domain",
            ],
            check=True,
            cwd=repo,
            env={**os.environ, "ERYA_INSURANCE_LAB_FILE": str(data)},
        )


def main():
    p = argparse.ArgumentParser()
    p.add_argument("csv", type=Path, nargs="*")
    p.add_argument("--erya", type=Path, help="Erya Go checkout")
    p.add_argument("--out", type=Path, default=Path("out"))
    p.add_argument("--window", type=int, default=W, help="Base window size W (default 60; annual CMS uses 720)")
    p.add_argument("--salient-window", type=int, default=None, help="Slow salient window (default 3*W for compact, 2*W for annual)")
    p.add_argument("--packet", action="store_true")
    args = p.parse_args()

    w = args.window
    w_sal = args.salient_window if args.salient_window is not None else (2 * w if w >= 720 else 3 * w)
    paths = args.csv or sorted((ROOT / "data").glob("*.csv"))
    args.out.mkdir(parents=True, exist_ok=True)
    if len(set(f.stem for f in paths)) != len(paths):
        raise ValueError("duplicate output names")
    print("design_insurance_v2", fingerprint())
    for f in paths:
        rows = read(f)
        on_tick_only = w >= 720 and any(r["op"] == "tick" for r in rows)
        tr, packet = replay(rows, w=w, w_sal=w_sal, on_tick_only=on_tick_only)
        if args.erya:
            native(args.erya, packet)
        stem = f.stem + (".checked" if args.erya else ".reference")
        (args.out / (stem + ".jsonl")).write_text("".join(dump(v) + "\n" for v in tr), encoding="utf8")
        if args.packet:
            (args.out / (stem + ".json")).write_text(dump(packet), encoding="utf8")
        print(
            f.name,
            "ticks",
            len(tr),
            "wakes",
            [(s["known"], w["anchors"], w["claims"], w["people"], w["orgs"]) for s in tr for w in s["wake"]],
        )


if __name__ == "__main__":
    main()
