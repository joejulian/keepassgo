#!/usr/bin/env python3
import contextlib
import json
import pathlib
import sys
import tempfile
import threading
import unittest
import urllib.error
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import gitea_release  # noqa: E402


class BellagioReleaseState:
    def __init__(self, assets: dict[str, bytes] | None):
        self.release_exists = assets is not None
        self.assets: dict[int, dict] = {}
        self.next_asset_id = 100
        self.origin = ""
        self.operations: list[tuple[str, str]] = []
        self.upload_attempts = 0
        self.fail_upload_attempt: int | None = None
        self.fail_upload_after_store = False
        self.fail_patch_name: str | None = None
        self.fail_patch_after_rename = False
        self.patch_failure_used = False
        if assets:
            for name, data in assets.items():
                self.add_asset(name, data)

    def add_asset(self, name: str, data: bytes) -> dict:
        asset_id = self.next_asset_id
        self.next_asset_id += 1
        asset = {"id": asset_id, "name": name, "data": data}
        self.assets[asset_id] = asset
        return asset

    def api_asset(self, asset: dict) -> dict:
        return {
            "id": asset["id"],
            "name": asset["name"],
            "browser_download_url": (
                "https://example.invalid/danny-ocean/bellagio/releases/"
                f"download/v11.0.0/{asset['name']}"
            ),
        }

    def api_release(self) -> dict:
        return {
            "id": 11,
            "tag_name": "v11.0.0",
            "name": "v11.0.0",
            "assets": [self.api_asset(asset) for asset in self.assets.values()],
        }

    def names_and_data(self) -> dict[str, bytes]:
        return {asset["name"]: asset["data"] for asset in self.assets.values()}


class BellagioReleaseHandler(BaseHTTPRequestHandler):
    server: "BellagioHTTPServer"

    def log_message(self, _format: str, *args) -> None:
        del args

    def _send_json(self, status: int, payload: dict) -> None:
        body = json.dumps(payload).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _send_empty(self, status: int) -> None:
        self.send_response(status)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def _require_test_token(self) -> bool:
        if self.headers.get("Authorization") == "token heist-movie-test-token":
            return True
        self._send_json(401, {"message": "The Benedict test token was missing"})
        return False

    def do_GET(self) -> None:
        if not self._require_test_token():
            return
        parsed = urllib.parse.urlsplit(self.path)
        if parsed.path.endswith("/releases/tags/v11.0.0"):
            if not self.server.state.release_exists:
                self._send_json(404, {"message": "The Bellagio release is missing"})
                return
            self._send_json(200, self.server.state.api_release())
            return
        if "/releases/11/assets/" in parsed.path:
            asset_id = int(parsed.path.rsplit("/", 1)[1])
            asset = self.server.state.assets.get(asset_id)
            if asset is None:
                self._send_json(404, {"message": "The vault artifact is missing"})
                return
            body = asset["data"]
            self.server.state.operations.append(("download", asset["name"]))
            self.send_response(200)
            self.send_header("Content-Type", "application/octet-stream")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        if parsed.path.startswith(
            "/danny-ocean/bellagio/releases/download/v11.0.0/"
        ):
            asset_name = urllib.parse.unquote(parsed.path.rsplit("/", 1)[1])
            asset = next(
                (
                    candidate
                    for candidate in self.server.state.assets.values()
                    if candidate["name"] == asset_name
                ),
                None,
            )
            if asset is None:
                self._send_json(404, {"message": "The vault artifact is missing"})
                return
            body = asset["data"]
            self.server.state.operations.append(("download", asset["name"]))
            self.send_response(200)
            self.send_header("Content-Type", "application/octet-stream")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        self._send_json(404, {"message": "Danny Ocean took the wrong hallway"})

    def do_POST(self) -> None:
        if not self._require_test_token():
            return
        parsed = urllib.parse.urlsplit(self.path)
        if parsed.path.endswith("/releases"):
            length = int(self.headers.get("Content-Length", "0"))
            payload = json.loads(self.rfile.read(length))
            if payload.get("tag_name") != "v11.0.0":
                self._send_json(400, {"message": "The release tag missed the mark"})
                return
            self.server.state.release_exists = True
            self.server.state.operations.append(("create", "v11.0.0"))
            self._send_json(201, self.server.state.api_release())
            return
        if parsed.path.endswith("/releases/11/assets"):
            length = int(self.headers.get("Content-Length", "0"))
            data = self.rfile.read(length)
            name = urllib.parse.parse_qs(parsed.query)["name"][0]
            self.server.state.upload_attempts += 1
            should_fail = (
                self.server.state.upload_attempts
                == self.server.state.fail_upload_attempt
            )
            asset = None
            if not should_fail or self.server.state.fail_upload_after_store:
                asset = self.server.state.add_asset(name, data)
                self.server.state.operations.append(("upload", name))
            if should_fail:
                self._send_json(500, {"message": "Basher interrupted the upload"})
                return
            assert asset is not None
            self._send_json(201, self.server.state.api_asset(asset))
            return
        self._send_json(404, {"message": "Rusty found no upload route"})

    def do_PATCH(self) -> None:
        if not self._require_test_token():
            return
        parsed = urllib.parse.urlsplit(self.path)
        asset_id = int(parsed.path.rsplit("/", 1)[1])
        asset = self.server.state.assets.get(asset_id)
        if asset is None:
            self._send_json(404, {"message": "The swapped artifact is missing"})
            return
        length = int(self.headers.get("Content-Length", "0"))
        name = json.loads(self.rfile.read(length))["name"]
        should_fail = (
            name == self.server.state.fail_patch_name
            and not self.server.state.patch_failure_used
        )
        if not should_fail or self.server.state.fail_patch_after_rename:
            asset["name"] = name
            self.server.state.operations.append(("rename", name))
        if should_fail:
            self.server.state.patch_failure_used = True
            self._send_json(500, {"message": "The casino swap alarm sounded"})
            return
        self._send_json(200, self.server.state.api_asset(asset))

    def do_DELETE(self) -> None:
        if not self._require_test_token():
            return
        parsed = urllib.parse.urlsplit(self.path)
        if parsed.path.endswith("/releases/11"):
            self.server.state.release_exists = False
            self.server.state.operations.append(("delete-release", "v11.0.0"))
            self._send_empty(204)
            return
        asset_id = int(parsed.path.rsplit("/", 1)[1])
        asset = self.server.state.assets.pop(asset_id, None)
        if asset is None:
            self._send_json(404, {"message": "The cleanup crew found nothing"})
            return
        self.server.state.operations.append(("delete", asset["name"]))
        self._send_empty(204)


class BellagioHTTPServer(ThreadingHTTPServer):
    def __init__(self, state: BellagioReleaseState):
        super().__init__(("127.0.0.1", 0), BellagioReleaseHandler)
        self.state = state


@contextlib.contextmanager
def run_bellagio_server(state: BellagioReleaseState):
    server = BellagioHTTPServer(state)
    state.origin = f"http://127.0.0.1:{server.server_port}"
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        yield state.origin
    finally:
        server.shutdown()
        thread.join()
        server.server_close()


class TransactionalReleaseTest(unittest.TestCase):
    repo = "danny-ocean/bellagio"
    token = "heist-movie-test-token"
    tag = "v11.0.0"
    signature = "checksums.txt.sig"
    bundle = "checksums.txt.sigstore.json"
    unsigned_assets = {
        "bellagio-blueprint.bin": b"Rusty's old blueprint\n",
        "checksums.txt": b"Linus lists the vault artifacts\n",
        "cosign.pub": b"Saul's public verification key\n",
    }
    detached_assets = {
        **unsigned_assets,
        signature: b"Tess's old signature\n",
    }
    bundled_assets = {
        **detached_assets,
        bundle: b'{"fixture":"Tess logs the old signature"}\n',
    }

    def make_artifacts(self, directory: str) -> tuple[list[pathlib.Path], dict[str, bytes]]:
        payloads = {
            "bellagio-blueprint.bin": b"Linus maps the Bellagio vault\n",
            "checksums.txt": b"Linus lists the heist artifacts\n",
            "cosign.pub": self.unsigned_assets["cosign.pub"],
            self.signature: b"Tess signs the heist manifest\n",
            self.bundle: b'{"fixture":"Tess logs the new signature"}\n',
        }
        paths = []
        for name, payload in payloads.items():
            path = pathlib.Path(directory, name)
            path.write_bytes(payload)
            paths.append(path)
        return paths, payloads

    def replace(self, server: str, paths: list[pathlib.Path]) -> None:
        gitea_release.replace_release_assets(
            server, self.repo, self.token, self.tag, paths
        )

    def test_swaps_each_supported_asset_set_and_verifies_the_bundle(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            paths, incoming = self.make_artifacts(directory)
            for old_payloads in (
                self.unsigned_assets, self.detached_assets, self.bundled_assets
            ):
                with self.subTest(old_assets=sorted(old_payloads)):
                    state = BellagioReleaseState(old_payloads)
                    with run_bellagio_server(state) as server:
                        self.replace(server, paths)

                    self.assertEqual(state.names_and_data(), incoming)
                    self.assertEqual(len(state.assets), len(incoming))
                    operations = [operation for operation, _ in state.operations]
                    upload_names = [
                        name for operation, name in state.operations if operation == "upload"
                    ]
                    self.assertEqual(len(upload_names), len(set(upload_names)))
                    self.assertTrue(all(name.startswith("candidate-") for name in upload_names))
                    self.assertTrue(set(upload_names).isdisjoint(incoming))
                    first_rename = operations.index("rename")
                    self.assertEqual(operations[:first_rename].count("upload"), len(incoming))
                    self.assertEqual(operations[:first_rename].count("download"), len(incoming))
                    self.assertEqual(operations.count("download"), 2 * len(incoming))
                    self.assertIn(("download", self.bundle), state.operations)
                    last_download = max(
                        index
                        for index, operation in enumerate(operations)
                        if operation == "download"
                    )
                    self.assertGreater(operations.index("delete"), last_download)

    def test_upload_failure_after_acceptance_leaves_old_release_intact(self) -> None:
        old_payloads = self.detached_assets
        state = BellagioReleaseState(old_payloads)
        old_ids = set(state.assets)
        state.fail_upload_after_store = True
        with tempfile.TemporaryDirectory() as directory:
            paths, _ = self.make_artifacts(directory)
            state.fail_upload_attempt = next(
                index for index, path in enumerate(paths, 1) if path.name == self.bundle
            )
            with run_bellagio_server(state) as server:
                with self.assertRaises(urllib.error.HTTPError):
                    self.replace(server, paths)

        self.assertEqual(state.names_and_data(), old_payloads)
        self.assertEqual(set(state.assets), old_ids)
        self.assertFalse(any(operation == "rename" for operation, _ in state.operations))

    def test_bundle_rename_failure_restores_old_release(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            paths, _ = self.make_artifacts(directory)
            for old_payloads in (self.detached_assets, self.bundled_assets):
                with self.subTest(old_assets=sorted(old_payloads)):
                    state = BellagioReleaseState(old_payloads)
                    old_ids = set(state.assets)
                    state.fail_patch_name = self.bundle
                    state.fail_patch_after_rename = True
                    with run_bellagio_server(state) as server:
                        with self.assertRaises(urllib.error.HTTPError):
                            self.replace(server, paths)

                    self.assertEqual(state.names_and_data(), old_payloads)
                    self.assertEqual(set(state.assets), old_ids)
                    self.assertTrue(state.patch_failure_used)

    def test_creates_and_populates_a_new_release(self) -> None:
        state = BellagioReleaseState(None)
        with tempfile.TemporaryDirectory() as directory:
            paths, incoming = self.make_artifacts(directory)
            with run_bellagio_server(state) as server:
                self.replace(server, paths)

        self.assertTrue(state.release_exists)
        self.assertEqual(state.names_and_data(), incoming)
        self.assertIn(("create", self.tag), state.operations)

    def test_failed_upload_removes_a_newly_created_empty_release(self) -> None:
        state = BellagioReleaseState(None)
        state.fail_upload_attempt = 2
        state.fail_upload_after_store = True
        with tempfile.TemporaryDirectory() as directory:
            paths, _ = self.make_artifacts(directory)
            with run_bellagio_server(state) as server:
                with self.assertRaises(urllib.error.HTTPError):
                    self.replace(server, paths)

        self.assertFalse(state.release_exists)
        self.assertEqual(state.names_and_data(), {})
        self.assertIn(("delete-release", self.tag), state.operations)

    def test_rejects_unexpected_existing_asset_sets_before_upload(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            paths, _ = self.make_artifacts(directory)
            for old_payloads in (
                {**self.unsigned_assets, self.bundle: self.bundled_assets[self.bundle]},
                {name: data for name, data in self.bundled_assets.items() if name != "checksums.txt"},
                {**self.detached_assets, "benedict-ledger.txt": b"Benedict's guarded ledger\n"},
            ):
                with self.subTest(old_assets=sorted(old_payloads)):
                    state = BellagioReleaseState(old_payloads)
                    with run_bellagio_server(state) as server:
                        with self.assertRaisesRegex(
                            gitea_release.ReleaseTransactionError, "existing asset names"
                        ):
                            self.replace(server, paths)

                    self.assertEqual(state.names_and_data(), old_payloads)
                    self.assertEqual(state.operations, [])

    def test_requires_both_incoming_signatures_before_creating_release(self) -> None:
        state = BellagioReleaseState(None)
        with tempfile.TemporaryDirectory() as directory:
            paths, _ = self.make_artifacts(directory)
            with run_bellagio_server(state) as server:
                for omitted in (self.signature, self.bundle):
                    with self.subTest(omitted=omitted):
                        with self.assertRaisesRegex(
                            gitea_release.ReleaseTransactionError, "incoming artifacts"
                        ):
                            self.replace(server, [path for path in paths if path.name != omitted])

        self.assertFalse(state.release_exists)
        self.assertEqual(state.operations, [])


if __name__ == "__main__":
    unittest.main()
