import contextlib
import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

from scripts import prepare_ci_gio


GIO = "gioui.org"
GOGIO = "gioui.org/cmd"
FORK = "git.julianfamily.org/joejulian/"
CHECKOUTS = {GIO: "gio-patched", GOGIO: "gio-cmd-patched"}
MISSING = "abcdef123456"


class PrepareCIGioTest(unittest.TestCase):
    def setUp(self) -> None:
        temporary_directory = tempfile.TemporaryDirectory()
        self.addCleanup(temporary_directory.cleanup)
        self.root = Path(temporary_directory.name).resolve()

    def git(self, checkout: Path, *args: str) -> str:
        env = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}
        return subprocess.run(
            [
                "git", "-c", "core.hooksPath=/dev/null", "-c", "user.name=Ocean's Crew",
                "-c", "user.email=crew@example.invalid", *args,
            ],
            cwd=checkout, env=env, check=True, capture_output=True, text=True,
        ).stdout.strip()

    def commit_module(self, checkout: Path, module: str) -> str:
        (checkout / "go.mod").write_text(f"module {module}\n", encoding="utf-8")
        self.git(checkout, "add", "go.mod")
        self.git(checkout, "commit", "--no-gpg-sign", "-m", "Stage the vault")
        return self.git(checkout, "rev-parse", "HEAD")

    def checkout(self, module: str, *, declared: str | None = None) -> tuple[Path, str]:
        checkout = self.root / ".ci-dependencies" / CHECKOUTS[module]
        checkout.mkdir(parents=True)
        self.git(checkout, "init", "--initial-branch=main")
        revision = self.commit_module(checkout, declared or module)
        self.git(checkout, "update-ref", "refs/remotes/origin/main", revision)
        return checkout, revision

    def pin(self, module: str, revision: str, legacy: bool = False) -> str:
        fork = FORK + CHECKOUTS[module] + ("" if legacy else ".git")
        return f"replace {module} => {fork} v0.9.1-0.20260101120000-{revision[:12]}\n"

    def source(self, *pins: str) -> str:
        contents = (
            "module example.invalid/bellagio\n\n"
            "require (\n\tgioui.org v0.0.0\n\tgioui.org/cmd v0.0.0\n)\n\n"
            + "".join(pins)
        )
        (self.root / "go.mod").write_text(contents, encoding="utf-8")
        return contents

    def assert_local(self, module: str) -> None:
        self.assertRegex(
            (self.root / "go.mod").read_text(encoding="utf-8"),
            rf"(?m)^replace {module} => \./\.ci-dependencies/{CHECKOUTS[module]}$",
        )

    def test_pins_both_checkouts_to_exact_commits_not_branch_tips(self) -> None:
        gio, gio_pin = self.checkout(GIO)
        gogio, gogio_pin = self.checkout(GOGIO)
        for checkout, module in ((gio, GIO), (gogio, GOGIO)):
            tip = self.commit_module(checkout, "example.invalid/decoy")
            self.git(checkout, "update-ref", "refs/remotes/origin/main", tip)
        self.source(self.pin(GIO, gio_pin), self.pin(GOGIO, gogio_pin))

        self.assertEqual(self.historical("--list-checkouts"), "gio=true\ngogio=true\n")
        prepare_ci_gio.prepare_source(self.root)

        for module, path, revision in ((GIO, gio, gio_pin), (GOGIO, gogio, gogio_pin)):
            self.assert_local(module)
            self.assertEqual(self.git(path, "rev-parse", "HEAD"), revision)
            self.assertEqual(self.git(path, "rev-parse", "--abbrev-ref", "HEAD"), "HEAD")
            resolved = subprocess.run(
                ["go", "list", "-m", "-json", "-mod=readonly", module],
                cwd=self.root, check=True, capture_output=True, text=True,
                env={
                    **os.environ, "GOPROXY": "off", "GOTOOLCHAIN": "local",
                    "GOWORK": "off", "GOFLAGS": "",
                },
            )
            self.assertEqual(Path(json.loads(resolved.stdout)["Replace"]["Dir"]), path)

    def test_optional_gogio_legacy_or_absent_needs_no_checkout(self) -> None:
        _, gio = self.checkout(GIO)
        for legacy in ("", self.pin(GOGIO, MISSING, legacy=True)):
            with self.subTest(legacy=bool(legacy)):
                self.source(self.pin(GIO, gio), legacy)
                prepare_ci_gio.prepare_source(self.root)
                self.assert_local(GIO)
                if legacy:
                    self.assertIn(legacy, (self.root / "go.mod").read_text(encoding="utf-8"))

    def test_normal_legacy_gio_proxy_fallback_is_preserved(self) -> None:
        self.checkout(GIO)
        contents = self.source(self.pin(GIO, MISSING, legacy=True))
        with contextlib.redirect_stderr(io.StringIO()) as warning:
            prepare_ci_gio.prepare_source(self.root)
        self.assertIn("module proxy for legacy gioui.org", warning.getvalue())
        self.assertEqual((self.root / "go.mod").read_text(encoding="utf-8"), contents)

    def test_normal_legacy_gio_reachable_pin_still_requires_git_suffix(self) -> None:
        _, gio = self.checkout(GIO)
        self.source(self.pin(GIO, gio, legacy=True))
        with self.assertRaisesRegex(RuntimeError, r"must end in \.git"):
            prepare_ci_gio.prepare_source(self.root)

    def test_historical_legacy_source_needs_no_checkouts_and_stays_pristine(self) -> None:
        contents = self.source(
            self.pin(GIO, MISSING, legacy=True), self.pin(GOGIO, MISSING, legacy=True)
        )
        self.assertEqual(self.historical("--list-checkouts"), "gio=false\ngogio=false\n")
        self.historical()
        self.assertEqual((self.root / "go.mod").read_text(encoding="utf-8"), contents)

    def test_historical_mixed_pins_use_trusted_script_and_only_pin_git_dependency(self) -> None:
        _, gogio = self.checkout(GOGIO)
        legacy = self.pin(GIO, MISSING, legacy=True)
        self.source(legacy, self.pin(GOGIO, gogio))
        decoy = self.root / "scripts" / "prepare_ci_gio.py"
        decoy.parent.mkdir()
        decoy.write_text("raise SystemExit('the decoy ran')\n", encoding="utf-8")

        self.assertEqual(self.historical("--list-checkouts"), "gio=false\ngogio=true\n")
        self.historical()
        self.assert_local(GOGIO)
        self.assertIn(legacy, (self.root / "go.mod").read_text(encoding="utf-8"))

    def historical(self, *args: str) -> str:
        return subprocess.run(
            [sys.executable, str(Path(prepare_ci_gio.__file__).resolve()), "--historical", *args],
            cwd=self.root, check=True, capture_output=True, text=True,
        ).stdout

    def test_new_gogio_pin_fails_closed_without_checkout_or_commit(self) -> None:
        _, gio = self.checkout(GIO)
        contents = self.source(self.pin(GIO, gio), self.pin(GOGIO, MISSING))
        with self.assertRaisesRegex(RuntimeError, "missing dependency checkout"):
            prepare_ci_gio.prepare_source(self.root)
        checkout, _ = self.checkout(GOGIO)
        self.git(checkout, "branch", MISSING, "HEAD")
        with self.assertRaisesRegex(RuntimeError, "missing from its checkout"):
            prepare_ci_gio.prepare_source(self.root)
        self.assertEqual((self.root / "go.mod").read_text(encoding="utf-8"), contents)

    def test_gogio_pin_must_be_reachable_from_origin_not_a_tag_or_other_remote(self) -> None:
        _, gio = self.checkout(GIO)
        gogio, _ = self.checkout(GOGIO)
        local = self.commit_module(gogio, "example.invalid/bellagio")
        self.git(gogio, "tag", "vault", local)
        self.git(gogio, "update-ref", "refs/remotes/other/main", local)
        self.source(self.pin(GIO, gio), self.pin(GOGIO, local))
        with self.assertRaisesRegex(RuntimeError, "not reachable from a remote branch"):
            prepare_ci_gio.prepare_source(self.root)

    def test_gogio_pin_must_declare_canonical_module_at_the_pinned_commit(self) -> None:
        _, gio = self.checkout(GIO)
        gogio, wrong = self.checkout(GOGIO, declared="example.invalid/decoy")
        tip = self.commit_module(gogio, GOGIO)
        self.git(gogio, "update-ref", "refs/remotes/origin/main", tip)
        self.source(self.pin(GIO, gio), self.pin(GOGIO, wrong))
        with self.assertRaisesRegex(RuntimeError, "expected gioui.org/cmd"):
            prepare_ci_gio.prepare_source(self.root)

    def test_rejects_noncanonical_or_ambiguous_gogio_replacements(self) -> None:
        _, gio = self.checkout(GIO)
        valid = self.pin(GOGIO, MISSING)
        for pin, message in (
            (f"replace {GOGIO} => ./decoy\n", "must be replaced by"),
            (valid.replace(MISSING, "not-a-revision"), "not a pinned pseudo-version"),
            (valid.replace(f"{GOGIO} =>", f"{GOGIO} v0.10.3 =>"), "unversioned"),
            (valid + valid.replace(f"{GOGIO} =>", f"{GOGIO} v0.10.3 =>"),
             "at most one replacement"),
        ):
            with self.subTest(pin=pin):
                self.source(self.pin(GIO, gio), pin)
                with self.assertRaisesRegex(RuntimeError, message):
                    prepare_ci_gio.prepare_source(self.root)

    def test_rejects_dependency_checkout_symlink(self) -> None:
        _, gio = self.checkout(GIO)
        gogio, revision = self.checkout(GOGIO)
        decoy = gogio.with_name("decoy")
        gogio.rename(decoy)
        gogio.symlink_to(decoy, target_is_directory=True)
        self.source(self.pin(GIO, gio), self.pin(GOGIO, revision))
        with self.assertRaisesRegex(RuntimeError, "missing dependency checkout"):
            prepare_ci_gio.prepare_source(self.root)


if __name__ == "__main__":
    unittest.main()
