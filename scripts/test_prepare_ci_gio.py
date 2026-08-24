import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from scripts import prepare_ci_gio


class PrepareCIGioTest(unittest.TestCase):
    def test_append_pattern_preserves_existing_values(self) -> None:
        self.assertEqual(
            prepare_ci_gio.append_pattern("example.invalid,other.invalid", "new.invalid"),
            "example.invalid,other.invalid,new.invalid",
        )
        self.assertEqual(
            prepare_ci_gio.append_pattern("example.invalid", "example.invalid"),
            "example.invalid",
        )

    def test_prepare_source_exports_credential_free_git_redirect(self) -> None:
        with tempfile.TemporaryDirectory() as temporary_directory:
            root = Path(temporary_directory)
            checkout = root / "gio-patched"
            checkout.mkdir()
            github_env = root / "github-env"
            github_env.touch()

            with (
                mock.patch.object(
                    prepare_ci_gio,
                    "pin_dependency",
                    return_value=(checkout, prepare_ci_gio.REPLACEMENT_GIT_PATH),
                ),
                mock.patch.object(
                    prepare_ci_gio,
                    "run",
                    side_effect=(
                        subprocess.CompletedProcess([], 0, stdout="example.invalid\n"),
                        subprocess.CompletedProcess([], 0, stdout="\n"),
                    ),
                ),
                mock.patch.dict(os.environ, {}, clear=True),
            ):
                prepare_ci_gio.prepare_source(root, github_env)

            self.assertEqual(
                github_env.read_text(encoding="utf-8").splitlines(),
                [
                    f"GONOPROXY=example.invalid,{prepare_ci_gio.REPLACEMENT_GIT_PATH}",
                    f"GONOSUMDB={prepare_ci_gio.REPLACEMENT_GIT_PATH}",
                    "GIT_CONFIG_COUNT=1",
                    f"GIT_CONFIG_KEY_0=url.{checkout.as_uri()}.insteadOf",
                    (
                        "GIT_CONFIG_VALUE_0="
                        f"https://{prepare_ci_gio.REPLACEMENT_GIT_PATH}"
                    ),
                ],
            )

    def test_prepare_source_leaves_environment_unchanged_for_legacy_module(self) -> None:
        with tempfile.TemporaryDirectory() as temporary_directory:
            root = Path(temporary_directory)
            github_env = root / "github-env"
            github_env.touch()
            with mock.patch.object(
                prepare_ci_gio,
                "pin_dependency",
                return_value=None,
            ):
                prepare_ci_gio.prepare_source(root, github_env)
            self.assertEqual(github_env.read_text(encoding="utf-8"), "")


if __name__ == "__main__":
    unittest.main()
