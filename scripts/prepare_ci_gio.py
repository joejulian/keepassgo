#!/usr/bin/env python3
"""Use verified pinned Gio and gogio checkouts as CI module replacements."""

import argparse
import json
import os
import re
import subprocess
import sys
from dataclasses import dataclass
from pathlib import Path


@dataclass(frozen=True)
class Dependency:
    name: str
    module: str
    repo: str

    @property
    def fork(self) -> str:
        return f"git.julianfamily.org/joejulian/{self.repo}"

    @property
    def checkout(self) -> Path:
        return Path(".ci-dependencies") / self.repo


GIO = Dependency("gio", "gioui.org", "gio-patched")
GOGIO = Dependency("gogio", "gioui.org/cmd", "gio-cmd-patched")
DEPENDENCIES = (GIO, GOGIO)
PSEUDO_VERSION = re.compile(
    r"^v[0-9]+\.[0-9]+\.[0-9]+-"
    r"(?:[0-9A-Za-z][0-9A-Za-z.-]*\.)?"
    r"[0-9]{14}-([0-9a-f]{12})$"
)


@dataclass(frozen=True)
class Pin:
    dependency: Dependency
    short_revision: str
    git_source: bool


def git(cwd: Path, *args: str) -> str:
    return subprocess.run(
        ["git", "--no-replace-objects", *args],
        cwd=cwd, check=True, text=True, capture_output=True,
    ).stdout.strip()


def go_mod_edit(cwd: Path, *args: str) -> str:
    # Only parse/edit module metadata; never select tooling or a workspace
    # based on a dependency or the historical source.
    env = {**os.environ, "GOTOOLCHAIN": "local", "GOWORK": "off", "GOFLAGS": ""}
    return subprocess.run(
        ["go", "mod", "edit", *args],
        cwd=cwd, env=env, check=True, text=True, capture_output=True,
    ).stdout


def read_pins(repo_root: Path) -> list[Pin]:
    metadata = json.loads(go_mod_edit(repo_root, "-json"))
    pins = []
    for dependency in DEPENDENCIES:
        matches = [
            candidate for candidate in metadata.get("Replace", [])
            if candidate["Old"]["Path"] == dependency.module
        ]
        if len(matches) > 1:
            raise RuntimeError(
                f"go.mod must have at most one replacement for {dependency.module}"
            )
        if not matches:
            if dependency == GIO:
                raise RuntimeError(f"go.mod must have a replacement for {dependency.module}")
            continue

        candidate = matches[0]
        if candidate["Old"].get("Version"):
            raise RuntimeError(f"{dependency.module} replacement must be unversioned on the left")
        source = candidate["New"]["Path"]
        if source not in {dependency.fork, f"{dependency.fork}.git"}:
            raise RuntimeError(
                f"{dependency.module} must be replaced by {dependency.fork} "
                f"or {dependency.fork}.git, got {source}"
            )
        match = PSEUDO_VERSION.fullmatch(candidate["New"].get("Version", ""))
        if match is None:
            raise RuntimeError(f"{dependency.module} replacement is not a pinned pseudo-version")
        pins.append(Pin(dependency, match.group(1), source.endswith(".git")))
    return pins


def verify_module(checkout: Path, dependency: Dependency) -> None:
    if (checkout / "go.mod").is_symlink():
        raise RuntimeError(f"{dependency.checkout}/go.mod must not be a symlink")
    metadata = json.loads(go_mod_edit(checkout, "-json"))
    actual = metadata.get("Module", {}).get("Path")
    if actual != dependency.module:
        raise RuntimeError(
            f"{dependency.checkout} has module path {actual}, expected {dependency.module}"
        )


def pin_dependency(repo_root: Path, pin: Pin) -> bool:
    dependency = pin.dependency
    checkout = repo_root / dependency.checkout
    if checkout.resolve() != checkout or not checkout.is_dir():
        raise RuntimeError(f"missing dependency checkout: {dependency.checkout}")
    if (
        not (checkout / ".git").exists()
        or Path(git(checkout, "rev-parse", "--show-toplevel")) != checkout
    ):
        raise RuntimeError(f"{dependency.checkout} is not a standalone dependency checkout")

    # Preserve the existing Gio-only fallback for legacy normal CI. The
    # historical workflow and legacy gogio instead keep proxy pins as-is.
    if not pin.git_source:
        verify_module(checkout, dependency)

    # Disambiguate the object ID directly: an identically named ref does not
    # prove this commit exists. Only origin's fetched branches can vouch for it.
    objects = git(checkout, "rev-parse", f"--disambiguate={pin.short_revision}").splitlines()
    if not objects:
        if pin.git_source:
            raise RuntimeError(
                f"{dependency.module} commit {pin.short_revision} is missing from its checkout"
            )
        print(
            f"Using the module proxy for legacy {dependency.module} commit "
            f"{pin.short_revision}; the commit is no longer advertised by the fork.",
            file=sys.stderr,
        )
        return False
    if len(objects) != 1 or git(checkout, "cat-file", "-t", objects[0]) != "commit":
        raise RuntimeError(f"{dependency.module} pin {pin.short_revision} is not an exact commit")
    revision = objects[0]
    remote_refs = git(
        checkout, "for-each-ref", "--format=%(refname)", "--contains", revision,
        "refs/remotes/origin",
    ).splitlines()
    if not any(ref != "refs/remotes/origin/HEAD" for ref in remote_refs):
        raise RuntimeError(
            f"{dependency.module} commit {pin.short_revision} is not reachable from a remote branch"
        )
    if not pin.git_source:
        raise RuntimeError(f"{dependency.module} replacement must end in .git for a local CI checkout")

    git(
        checkout, "-c", "core.hooksPath=/dev/null", "checkout", "--detach",
        "--no-recurse-submodules", revision,
    )
    if git(checkout, "status", "--porcelain", "--ignored"):
        raise RuntimeError(f"{dependency.checkout} is not clean at the pinned commit")
    verify_module(checkout, dependency)
    return True


def needs_checkout(pin: Pin, historical: bool) -> bool:
    return pin.git_source or (not historical and pin.dependency == GIO)


def prepare_source(repo_root: Path, *, historical: bool = False) -> None:
    repo_root = repo_root.resolve()
    replacements = []
    for pin in read_pins(repo_root):
        if needs_checkout(pin, historical) and pin_dependency(repo_root, pin):
            dependency = pin.dependency
            replacements.append(f"-replace={dependency.module}=./{dependency.checkout.as_posix()}")

    # Do not partially edit go.mod when another pin fails verification.
    if replacements:
        go_mod_edit(repo_root, *replacements)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--historical", action="store_true", help="leave legacy proxy pins unchanged"
    )
    parser.add_argument(
        "--list-checkouts", action="store_true", help="print CI checkout flags only"
    )
    args = parser.parse_args()
    repo_root = Path.cwd().resolve()
    if args.list_checkouts:
        needed = {
            pin.dependency for pin in read_pins(repo_root)
            if needs_checkout(pin, args.historical)
        }
        for dependency in DEPENDENCIES:
            print(f"{dependency.name}={'true' if dependency in needed else 'false'}")
    else:
        prepare_source(repo_root, historical=args.historical)


if __name__ == "__main__":
    main()
