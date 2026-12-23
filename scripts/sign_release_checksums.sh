#!/usr/bin/env bash
set -euo pipefail

if [[ "$#" -ne 2 ]]; then
  printf 'Usage: %s DIST_DIR PUBLIC_KEY\n' "$0" >&2
  exit 2
fi

: "${COSIGN_KEY_B64:?Cosign key is required}"
: "${COSIGN_PASSWORD:?Cosign password is required}"
# Pass signing material to the signer alone.
export -n COSIGN_KEY_B64 COSIGN_PASSWORD

dist_dir="$1"
public_key="$2"
manifest="${dist_dir}/checksums.txt"
umask 077
work_dir="$(mktemp -d "${dist_dir}/.checksums-signing.XXXXXX")"
config="${work_dir}/signing-config.json"
bundle="${work_dir}/checksums.txt.sigstore.json"
signature="${work_dir}/checksums.txt.sig"
cleanup() {
  local file
  for file in "${config}" "${bundle}" "${signature}"; do
    if [[ -f "${file}" ]]; then
      rm -- "${file}"
    fi
  done
  rmdir -- "${work_dir}"
}
trap cleanup EXIT

# Cosign 2 detached verification looks up the signature in Rekor v1.
cosign signing-config create \
  --rekor 'url=https://rekor.sigstore.dev,api-version=1,start-time=2024-01-01T00:00:00Z,operator=sigstore.dev' \
  --rekor-config EXACT:1 \
  --out "${config}"

signing_key="$(printf '%s' "${COSIGN_KEY_B64}" | base64 -d)"
COSIGN_RELEASE_KEY="${signing_key}" COSIGN_PASSWORD="${COSIGN_PASSWORD}" \
  cosign sign-blob --yes --key env://COSIGN_RELEASE_KEY \
    --signing-config "${config}" --bundle "${bundle}" "${manifest}"
unset signing_key COSIGN_KEY_B64 COSIGN_PASSWORD

(cd "${dist_dir}" && sha256sum -c checksums.txt)
cosign verify-blob --key "${public_key}" --bundle "${bundle}" "${manifest}"
python3 - "${bundle}" > "${signature}" <<'PY'
import json
import sys

with open(sys.argv[1], encoding="utf-8") as bundle:
    signature = json.load(bundle).get("messageSignature", {}).get("signature")
if not isinstance(signature, str) or not signature:
    sys.exit("Cosign bundle has no message signature")
print(signature)
PY

mv -- "${signature}" "${dist_dir}/checksums.txt.sig"
mv -- "${bundle}" "${dist_dir}/checksums.txt.sigstore.json"
