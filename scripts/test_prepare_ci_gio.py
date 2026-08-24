import tempfile
import unittest
from pathlib import Path
from unittest import mock

from scripts import prepare_ci_gio


class PrepareCIGioTest(unittest.TestCase):
    def test_prepare_source_uses_verified_local_checkout(self) -> None:
        with tempfile.TemporaryDirectory() as temporary_directory:
            root = Path(temporary_directory)
            checkout = root / prepare_ci_gio.CHECKOUT_PATH
            checkout.mkdir(parents=True)
            (root / "go.mod").write_text(
                "module example.invalid/keepassgo\n\n"
                "go 1.26.1\n\n"
                "replace gioui.org => "
                f"{prepare_ci_gio.REPLACEMENT_GIT_PATH} "
                "v0.9.1-0.20260824045754-95d4557ecec6\n",
                encoding="utf-8",
            )

            with mock.patch.object(
                prepare_ci_gio,
                "pin_dependency",
                return_value=(checkout, prepare_ci_gio.REPLACEMENT_GIT_PATH),
            ):
                prepare_ci_gio.prepare_source(root)

            replacement = prepare_ci_gio.replacement(root)
            self.assertEqual(
                replacement,
                (f"./{prepare_ci_gio.CHECKOUT_PATH.as_posix()}", ""),
            )

    def test_prepare_source_leaves_legacy_module_unchanged(self) -> None:
        with tempfile.TemporaryDirectory() as temporary_directory:
            root = Path(temporary_directory)
            with (
                mock.patch.object(
                    prepare_ci_gio,
                    "pin_dependency",
                    return_value=None,
                ),
                mock.patch.object(prepare_ci_gio, "run") as run,
            ):
                prepare_ci_gio.prepare_source(root)
            run.assert_not_called()


if __name__ == "__main__":
    unittest.main()
