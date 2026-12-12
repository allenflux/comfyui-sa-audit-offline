"""sa_vendor 里的原版源码一字未改（对照 SHA256SUMS）、没有多出来的文件；bin/sa-audit 就是用它编出来的。"""
import hashlib
import os
import shutil
import subprocess

import pytest

PKG_DIR = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
VENDOR = os.path.join(PKG_DIR, "sa_vendor")
BINARY = os.path.join(PKG_DIR, "bin", "sa-audit")
# 我们自己加的文件，不在上游清单里
OWN_FILES = {"SOURCE.md", "SHA256SUMS"}


def _sha256(path: str) -> str:
    with open(path, "rb") as f:
        return hashlib.sha256(f.read()).hexdigest()


def _listed(path: str) -> dict:
    with open(path, encoding="utf-8") as f:
        pairs = (line.split(None, 1) for line in f if line.strip())
        return {name.strip(): digest for digest, name in pairs}


def test_vendor_files_unchanged():
    for rel, digest in _listed(os.path.join(VENDOR, "SHA256SUMS")).items():
        assert _sha256(os.path.join(VENDOR, rel)) == digest, rel


def test_no_extra_files():
    present = set()
    for root, _, files in os.walk(VENDOR):
        for name in files:
            rel = os.path.relpath(os.path.join(root, name), VENDOR)
            if rel not in OWN_FILES:
                present.add(rel)
    assert present == set(_listed(os.path.join(VENDOR, "SHA256SUMS")))


def test_binary_matches_manifest():
    assert _sha256(BINARY) == _listed(os.path.join(PKG_DIR, "bin", "SHA256SUMS"))["sa-audit"]
    assert os.access(BINARY, os.X_OK)


@pytest.mark.skipif(shutil.which("go") is None, reason="没有 go，跳过重编核对")
def test_binary_rebuilds_from_vendor(tmp_path):
    out = str(tmp_path / "sa-audit")
    subprocess.run([os.path.join(PKG_DIR, "build_binary.sh"), out], check=True)
    assert _sha256(out) == _sha256(BINARY)
