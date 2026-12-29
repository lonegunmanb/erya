"""Runner & Go-kernel differential harness for Erya SEC Early-Warning Lab."""
from __future__ import annotations

import hashlib
import json
import os
import subprocess
import tempfile
from pathlib import Path

from schema import ROOT


def dump(v) -> str:
    return json.dumps(v, ensure_ascii=False, separators=(",", ":"))


def fingerprint() -> str:
    h = hashlib.sha256()
    for name in ("schema.py", "rules_insurance_v2.mg", "rules_fraud_v3.mg", "engine.py", "lab.py", "grade.py"):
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
        target = str((erya.resolve() / "internal/domain/zz_sec_lab_test.go"))
        src = str((ROOT / "native/lab_test.go.overlay").resolve())
        overlay.write_text(json.dumps({"Replace": {target: src}}), encoding="utf8")
        subprocess.run(
            [
                "go",
                "test",
                "-count=1",
                "-vet=off",
                "-run",
                "^TestEryaSecLab$",
                "-v",
                "-overlay",
                str(overlay),
                "./internal/domain",
            ],
            cwd=erya,
            check=True,
            env={**os.environ, "ERYA_SEC_LAB_FILE": str(data)},
        )
