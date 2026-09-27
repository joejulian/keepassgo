#!/usr/bin/env python3
"""Verify the canonical Android passkey Digital Asset Links response."""

import argparse
import json
import re
from pathlib import Path


GET_LOGIN_CREDS = "delegate_permission/common.get_login_creds"


def fingerprint(value: str) -> str:
    normalized = re.sub(r"[^0-9a-fA-F]", "", value).lower()
    if len(normalized) != 64:
        raise ValueError(f"invalid SHA-256 certificate fingerprint: {value!r}")
    return normalized


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("path", type=Path)
    parser.add_argument("--package", required=True)
    parser.add_argument("--fingerprint", action="append", required=True)
    args = parser.parse_args()

    statements = json.loads(args.path.read_text(encoding="utf-8"))
    if not isinstance(statements, list):
        raise SystemExit("assetlinks root must be an array")

    expected = {fingerprint(value) for value in args.fingerprint}
    actual: set[str] = set()
    for statement in statements:
        if GET_LOGIN_CREDS not in statement.get("relation", []):
            continue
        target = statement.get("target", {})
        if target.get("namespace") != "android_app":
            continue
        if target.get("package_name") != args.package:
            continue
        actual.update(fingerprint(value) for value in target.get("sha256_cert_fingerprints", []))

    missing = expected - actual
    if missing:
        raise SystemExit(
            "assetlinks is missing supported signing certificates: " + ", ".join(sorted(missing))
        )


if __name__ == "__main__":
    main()
