#!/usr/bin/env bash
set -euo pipefail

if [[ "$#" -ne 3 ]]; then
  printf 'Usage: %s DIST_DIR PUBLIC_KEY VERIFIED_MANIFEST\n' "$0" >&2
  exit 2
fi

: "${COSIGN_KEY_B64:?Cosign key is required}"
: "${COSIGN_PASSWORD:?Cosign password is required}"
# Pass signing material to the signer alone.
export -n COSIGN_KEY_B64 COSIGN_PASSWORD

dist_dir="$(cd -- "$1" && pwd)"
umask 077
work_dir="$(mktemp -d "${dist_dir}/.checksums-signing.XXXXXX")"
manifest="${work_dir}/checksums.txt"
public_key="${work_dir}/cosign.pub"
config="${work_dir}/signing-config.json"
bundle="${work_dir}/checksums.txt.sigstore.json"
signature="${work_dir}/checksums.txt.sig"
verified_manifest="${work_dir}/verified-release.sha256"
cleanup() {
  local file
  for file in "${manifest}" "${public_key}" "${config}" "${bundle}" \
    "${signature}" "${verified_manifest}"; do
    if [[ -f "${file}" ]]; then
      rm -- "${file}"
    fi
  done
  rmdir -- "${work_dir}"
}
trap cleanup EXIT

sha256_digest() {
  local checksum
  checksum="$(sha256sum < "$1")" || return
  printf '%s\n' "${checksum%% *}"
}

cp -- "${dist_dir}/checksums.txt" "${manifest}"
cp -- "$2" "${public_key}"
manifest_digest="$(sha256_digest "${manifest}")"
key_digest="$(sha256_digest "${public_key}")"

# Cosign 2 detached verification looks up the signature in Rekor v1.
cosign signing-config create \
  --rekor 'url=https://rekor.sigstore.dev,api-version=1,start-time=2024-01-01T00:00:00Z,operator=sigstore.dev' \
  --rekor-config EXACT:1 \
  --out "${config}" >&2

signing_key="$(printf '%s' "${COSIGN_KEY_B64}" | base64 -d)"
COSIGN_RELEASE_KEY="${signing_key}" COSIGN_PASSWORD="${COSIGN_PASSWORD}" \
  cosign sign-blob --yes --key env://COSIGN_RELEASE_KEY \
    --signing-config "${config}" --bundle "${bundle}" "${manifest}" >&2
unset signing_key COSIGN_KEY_B64 COSIGN_PASSWORD

bundle_digest="$(sha256_digest "${bundle}")"
(cd "${dist_dir}" && sha256sum --check --strict "${manifest}") >&2
cosign verify-blob --key "${public_key}" --bundle "${bundle}" "${manifest}" >&2
staged_digests="$(
  python3 - "${work_dir}" "${manifest_digest}" "${key_digest}" "${bundle_digest}" <<'PY'
import hashlib
import json
from pathlib import Path
import sys

work_dir = Path(sys.argv[1])
expected = dict(zip(
    ("checksums.txt", "cosign.pub", "checksums.txt.sigstore.json"),
    sys.argv[2:],
    strict=True,
))
detached_name = "checksums.txt.sig"


def checked_bytes(name):
    data = (work_dir / name).read_bytes()
    if hashlib.sha256(data).hexdigest() != expected[name]:
        sys.exit(f"{name}: FAILED (verification input changed)")
    return data


# Parse the exact byte buffer checked against the pre-verification digest.
bundle = json.loads(checked_bytes("checksums.txt.sigstore.json").decode("utf-8"))
message = bundle.get("messageSignature") if isinstance(bundle, dict) else None
signature = message.get("signature") if isinstance(message, dict) else None
if not isinstance(signature, str) or not signature:
    sys.exit("Cosign bundle has no message signature")
detached = signature.encode("ascii") + b"\n"
expected[detached_name] = hashlib.sha256(detached).hexdigest()
sealed = checked_bytes("checksums.txt") + "".join(
    f"{digest}  {name}\n" for name, digest in expected.items()
).encode("ascii")
(work_dir / detached_name).write_bytes(detached)
(work_dir / "verified-release.sha256").write_bytes(sealed)
print(expected[detached_name], hashlib.sha256(sealed).hexdigest())
PY
)"
read -r signature_digest verified_digest <<< "${staged_digests}"

# Check the on-disk outputs before promotion against digests derived from their
# intended bytes. Never bless a truncated signature by hashing the staged file.
(
  cd "${work_dir}"
  printf '%s  %s\n' \
    "${manifest_digest}" checksums.txt \
    "${key_digest}" cosign.pub \
    "${bundle_digest}" checksums.txt.sigstore.json \
    "${signature_digest}" checksums.txt.sig \
    "${verified_digest}" verified-release.sha256 |
    sha256sum --check --strict
) >&2
mv -- "${signature}" "${dist_dir}/checksums.txt.sig"
mv -- "${bundle}" "${dist_dir}/checksums.txt.sigstore.json"
mv -- "${verified_manifest}" "$3"
printf '%s\n' "${verified_digest}"
