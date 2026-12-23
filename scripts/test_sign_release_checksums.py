#!/usr/bin/env python3
import base64
import hashlib
import json
import os
import pathlib
import subprocess
import tempfile
import unittest


SIGNER = pathlib.Path(__file__).resolve().with_name("sign_release_checksums.sh")
FAKE_SIGNATURE = base64.b64encode(b"Tess signs the Bellagio manifest").decode()
FAKE_COSIGN = """#!/usr/bin/env python3
import json
import os
from pathlib import Path
import sys

args = sys.argv[1:]
with open("cosign-calls.jsonl", "a", encoding="utf-8") as log:
    print(json.dumps(args), file=log)

def option(name):
    return args[args.index(name) + 1]

assert "COSIGN_KEY_B64" not in os.environ
if args[0] != "sign-blob":
    assert "COSIGN_PASSWORD" not in os.environ
    assert "COSIGN_RELEASE_KEY" not in os.environ

if args[:2] == ["signing-config", "create"]:
    Path(option("--out")).write_text(option("--rekor"), encoding="utf-8")
elif args[0] == "sign-blob":
    assert os.environ["COSIGN_RELEASE_KEY"] == "Saul's synthetic encrypted key"
    assert os.environ["COSIGN_PASSWORD"] == "Rusty's synthetic passphrase"
    assert Path(option("--signing-config")).is_file()
    Path(option("--bundle")).write_text(os.environ["BELLAGIO_BUNDLE"], encoding="utf-8")
elif args[0] == "verify-blob":
    assert Path(option("--bundle")).is_file()
    if os.environ.get("BELLAGIO_VERIFY_FAILURE"):
        sys.exit("The Bellagio rejected the signature")
else:
    sys.exit("Unexpected Cosign command")
"""


class SignReleaseChecksumsTest(unittest.TestCase):
    def setUp(self) -> None:
        temporary_directory = tempfile.TemporaryDirectory()
        self.addCleanup(temporary_directory.cleanup)
        self.root = pathlib.Path(temporary_directory.name)
        self.dist = self.root / "Bellagio dist"
        self.dist.mkdir()
        self.manifest = self.dist / "checksums.txt"
        self.bundle = self.dist / "checksums.txt.sigstore.json"
        self.signature = self.dist / "checksums.txt.sig"
        artifact = self.dist / "bellagio-blueprint.bin"
        payload = b"Linus maps the Bellagio vault\n"
        artifact.write_bytes(payload)
        self.manifest.write_text(
            f"{hashlib.sha256(payload).hexdigest()}  {artifact.name}\n",
            encoding="utf-8",
        )
        self.public_key = self.root / "Saul's key.pub"
        self.public_key.write_text("Saul's public verification key\n", encoding="utf-8")
        fake_cosign = self.root / "cosign"
        fake_cosign.write_text(FAKE_COSIGN, encoding="utf-8")
        fake_cosign.chmod(0o755)
        self.bundle_json = json.dumps({"messageSignature": {"signature": FAKE_SIGNATURE}})
        self.env = {
            "PATH": f"{self.root}:{os.environ['PATH']}",
            "COSIGN_KEY_B64": base64.b64encode(b"Saul's synthetic encrypted key").decode(),
            "COSIGN_PASSWORD": "Rusty's synthetic passphrase",
            "BELLAGIO_BUNDLE": self.bundle_json,
        }

    def run_signer(self) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            [SIGNER, self.dist, self.public_key],
            cwd=self.root,
            env=self.env,
            capture_output=True,
            text=True,
            timeout=10,
        )

    def test_verifies_one_rekor_v1_bundle_and_exports_both_signatures(self) -> None:
        result = self.run_signer()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.bundle.read_text(encoding="utf-8"), self.bundle_json)
        self.assertEqual(self.signature.read_text(encoding="utf-8"), FAKE_SIGNATURE + "\n")
        configure, sign, verify = [
            json.loads(line)
            for line in (self.root / "cosign-calls.jsonl").read_text().splitlines()
        ]
        config = configure[-1]
        bundle = str(pathlib.Path(config).with_name(self.bundle.name))
        self.assertEqual(configure, [
            "signing-config", "create",
            "--rekor",
            "url=https://rekor.sigstore.dev,api-version=1,start-time=2024-01-01T00:00:00Z,operator=sigstore.dev",
            "--rekor-config", "EXACT:1",
            "--out", config,
        ])
        self.assertEqual(sign, [
            "sign-blob", "--yes", "--key", "env://COSIGN_RELEASE_KEY",
            "--signing-config", config, "--bundle", bundle, str(self.manifest),
        ])
        self.assertEqual(verify, [
            "verify-blob", "--key", str(self.public_key), "--bundle", bundle,
            str(self.manifest),
        ])
        self.assertFalse(pathlib.Path(config).parent.exists())

    def assert_no_signature_outputs(self) -> None:
        self.assertFalse(self.bundle.exists())
        self.assertFalse(self.signature.exists())
        self.assertEqual(list(self.dist.glob(".checksums-signing.*")), [])

    def test_verification_failure_leaves_no_signature_outputs(self) -> None:
        self.env["BELLAGIO_VERIFY_FAILURE"] = "1"
        self.assertNotEqual(self.run_signer().returncode, 0)
        self.assert_no_signature_outputs()

    def test_invalid_message_signature_leaves_no_signature_outputs(self) -> None:
        for invalid in (None, "", 11):
            with self.subTest(signature=invalid):
                self.env["BELLAGIO_BUNDLE"] = json.dumps(
                    {"messageSignature": {"signature": invalid}}
                )
                result = self.run_signer()
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("Cosign bundle has no message signature", result.stderr)
                self.assert_no_signature_outputs()


if __name__ == "__main__":
    unittest.main()
