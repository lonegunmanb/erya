"""Runner & Go-kernel differential harness for Erya Financial Fraud Lab v2."""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import subprocess
import tempfile
from pathlib import Path

from engine import read, replay
from schema import ROOT, W


def dump(v) -> str:
    return json.dumps(v, ensure_ascii=False, separators=(",", ":"))


def fingerprint() -> str:
    h = hashlib.sha256()
    for name in ("schema.py", "rules.mg", "engine.py", "lab.py", "grade.py"):
        p = ROOT / name
        if p.exists():
            h.update(name.encode())
            h.update(b"\0")
            h.update(p.read_bytes().replace(b"\r\n", b"\n"))
            h.update(b"\0")
    return h.hexdigest()


def native(erya: Path, packet: dict):
    with tempfile.TemporaryDirectory() as tmp:
        d = Path(tmp)
        data = d / "packet.json"
        data.write_text(dump(packet), encoding="utf8")
        overlay = d / "overlay.json"
        target = str((erya.resolve() / "internal/domain/zz_fraud_lab_test.go"))
        src = str((ROOT / "native/lab_test.go.overlay").resolve())
        overlay.write_text(json.dumps({"Replace": {target: src}}), encoding="utf8")
        subprocess.run(
            [
                "go",
                "test",
                "-count=1",
                "-vet=off",
                "-run",
                "^TestEryaFraudLab$",
                "-v",
                "-overlay",
                str(overlay),
                "./internal/domain",
            ],
            cwd=erya,
            check=True,
            env={**os.environ, "ERYA_FRAUD_LAB_FILE": str(data)},
        )


def main():
    p = argparse.ArgumentParser(description="Run Erya Financial Fraud Lab v2 (Zero-New-Rule).")
    p.add_argument("csv", nargs="*", type=Path)
    p.add_argument("--out", type=Path, default=ROOT / "out")
    p.add_argument("--erya", type=Path, help="verify every step against real erya Go kernel")
    p.add_argument("--window", type=int, default=W)
    p.add_argument("--salient-window", type=int, default=None)
    p.add_argument("--strict", action="store_true", help="enable strict_no_twin hard-evidence mode")
    p.add_argument("--v3", action="store_true", help="use generic financial rules_v3.mg")
    p.add_argument("--packet", action="store_true")
    args = p.parse_args()

    w = args.window
    w_sal = args.salient_window if args.salient_window is not None else (2 * w if w >= 720 else 3 * w)
    paths = args.csv or sorted((ROOT / "data").glob("*.csv"))
    args.out.mkdir(parents=True, exist_ok=True)
    print("design_fraud_v2", fingerprint())
    for f in paths:
        rows = read(f)
        on_tick_only = w >= 720 and any(r["op"] == "tick" for r in rows)
        tr, packet = replay(
            rows, w=w, w_sal=w_sal, on_tick_only=on_tick_only, strict_no_twin=args.strict, use_v3=args.v3
        )
        if args.erya:
            native(args.erya, packet)
        suffix = ".strict" if args.strict else (".checked" if args.erya else ".reference")
        (args.out / (f.stem + suffix + ".jsonl")).write_text(
            "".join(dump(v) + "\n" for v in tr), encoding="utf8"
        )
        if args.packet:
            (args.out / (f.stem + suffix + ".json")).write_text(dump(packet), encoding="utf8")
        print(
            f.name,
            "ticks",
            len(tr),
            "wakes",
            [(s["known"], wk["anchors"], wk["txs"], wk["accounts"]) for s in tr for wk in s["wake"]],
        )


if __name__ == "__main__":
    main()
