#!/usr/bin/env python3
"""Redirect a pinned Gio module download to its CI checkout."""

import argparse
import json
import os
import re
import subprocess
import sys
from pathlib import Path


MODULE_PATH = "gioui.org"
REPLACEMENT_PATH = "git.julianfamily.org/joejulian/gio-patched"
REPLACEMENT_GIT_PATH = f"{REPLACEMENT_PATH}.git"
CHECKOUT_PATH = Path(".ci-dependencies/gio-patched")
PSEUDO_VERSION = re.compile(
    r"^v[0-9]+\.[0-9]+\.[0-9]+-"
    r"(?:[0-9A-Za-z][0-9A-Za-z.-]*\.)?"
    r"[0-9]{14}-([0-9a-f]{12})$"
)


def run(*args: str, cwd: Path, check: bool = True) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        args,
        cwd=cwd,
        check=check,
        text=True,
        capture_output=True,
    )


def replacement(repo_root: Path) -> tuple[str, str]:
    result = run("go", "mod", "edit", "-json", cwd=repo_root)
    metadata = json.loads(result.stdout)
    matches = []
    for candidate in metadata.get("Replace", []):
        old = candidate.get("Old", {})
        new = candidate.get("New", {})
        if old.get("Path") == MODULE_PATH:
            matches.append((new.get("Path", ""), new.get("Version", "")))
    if len(matches) != 1:
        raise RuntimeError(f"go.mod must have exactly one replacement for {MODULE_PATH}")
    return matches[0]


def pin_dependency(repo_root: Path) -> tuple[Path, str] | None:
    source, version = replacement(repo_root)
    if source not in {REPLACEMENT_PATH, REPLACEMENT_GIT_PATH}:
        raise RuntimeError(
            f"{MODULE_PATH} must be replaced by {REPLACEMENT_PATH}, got {source}"
        )
    match = PSEUDO_VERSION.fullmatch(version)
    if match is None:
        raise RuntimeError(f"{MODULE_PATH} replacement is not a pinned pseudo-version")

    checkout = (repo_root / CHECKOUT_PATH).resolve()
    expected_parent = (repo_root / CHECKOUT_PATH.parent).resolve()
    if checkout.parent != expected_parent or not checkout.is_dir():
        raise RuntimeError(f"missing dependency checkout: {CHECKOUT_PATH}")

    module_result = run("go", "mod", "edit", "-json", cwd=checkout)
    module_metadata = json.loads(module_result.stdout)
    actual_module = module_metadata.get("Module", {}).get("Path")
    if actual_module != MODULE_PATH:
        raise RuntimeError(
            f"{CHECKOUT_PATH} has module path {actual_module}, expected {MODULE_PATH}"
        )

    short_revision = match.group(1)
    revision_result = run(
        "git",
        "rev-parse",
        "--verify",
        f"{short_revision}^{{commit}}",
        cwd=checkout,
        check=False,
    )
    if revision_result.returncode != 0:
        if source == REPLACEMENT_GIT_PATH:
            raise RuntimeError(
                f"{MODULE_PATH} commit {short_revision} is missing from its checkout"
            )
        print(
            f"Using the module proxy for legacy {MODULE_PATH} commit {short_revision}; "
            "the commit is no longer advertised by the fork.",
            file=sys.stderr,
        )
        return None

    revision = revision_result.stdout.strip()
    remote_refs = run(
        "git",
        "for-each-ref",
        "--format=%(refname)",
        "--contains",
        revision,
        "refs/remotes/origin",
        cwd=checkout,
    )
    if not remote_refs.stdout.strip():
        raise RuntimeError(
            f"{MODULE_PATH} commit {short_revision} is not reachable from a remote branch"
        )
    if source != REPLACEMENT_GIT_PATH:
        raise RuntimeError(
            f"{MODULE_PATH} replacement must end in .git for a local CI checkout"
        )

    run("git", "checkout", "--detach", revision, cwd=checkout)
    return checkout, source


def append_pattern(existing: str, pattern: str) -> str:
    patterns = [value for value in existing.strip().split(",") if value]
    if pattern not in patterns:
        patterns.append(pattern)
    return ",".join(patterns)


def prepare_source(repo_root: Path, github_env: Path) -> None:
    pinned = pin_dependency(repo_root)
    if pinned is None:
        return
    checkout, source = pinned

    try:
        config_count = int(os.environ.get("GIT_CONFIG_COUNT", "0"))
    except ValueError as error:
        raise RuntimeError("GIT_CONFIG_COUNT is not an integer") from error
    if config_count != 0:
        raise RuntimeError("GIT_CONFIG_COUNT must be unset before preparing Gio")

    no_proxy = append_pattern(
        run("go", "env", "GONOPROXY", cwd=repo_root).stdout,
        source,
    )
    no_sumdb = append_pattern(
        run("go", "env", "GONOSUMDB", cwd=repo_root).stdout,
        source,
    )
    local_url = checkout.as_uri()
    with github_env.open("a", encoding="utf-8") as output:
        output.write(f"GONOPROXY={no_proxy}\n")
        output.write(f"GONOSUMDB={no_sumdb}\n")
        output.write("GIT_CONFIG_COUNT=1\n")
        output.write(f"GIT_CONFIG_KEY_0=url.{local_url}.insteadOf\n")
        output.write(f"GIT_CONFIG_VALUE_0=https://{source}\n")


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--github-env", required=True, type=Path)
    args = parser.parse_args()

    repo_result = run("git", "rev-parse", "--show-toplevel", cwd=Path.cwd())
    repo_root = Path(repo_result.stdout.strip()).resolve()
    prepare_source(repo_root, args.github_env.resolve())


if __name__ == "__main__":
    main()
