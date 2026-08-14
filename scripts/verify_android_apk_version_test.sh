#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
verify_script="${script_dir}/verify_android_apk_version.sh"
test_root="$(mktemp -d)"
trap 'rm -r -- "${test_root}"' EXIT

apk="${test_root}/bellagio-vault.apk"
aapt="${test_root}/aapt"
touch "${apk}"
cat > "${aapt}" <<'AAPT'
#!/usr/bin/env bash
printf "package: name='org.julianfamily.keepassgo' versionCode='%s' versionName='%s'\n" \
  "${HEIST_VERSION_CODE}" "${HEIST_VERSION_NAME}"
AAPT
chmod 755 "${aapt}"

AAPT="${aapt}" HEIST_VERSION_CODE=354 HEIST_VERSION_NAME=0.9.9.354 \
  "${verify_script}" "${apk}" 0.9.9.354

if AAPT="${aapt}" HEIST_VERSION_CODE=298 HEIST_VERSION_NAME=0.9.9.354 \
  "${verify_script}" "${apk}" 0.9.9.354 >/dev/null 2>&1; then
  echo "APK version verifier accepted Danny Ocean's stale versionCode" >&2
  exit 1
fi

if AAPT="${aapt}" HEIST_VERSION_CODE=354 HEIST_VERSION_NAME=0.8.2.298 \
  "${verify_script}" "${apk}" 0.9.9.354 >/dev/null 2>&1; then
  echo "APK version verifier accepted the wrong Bellagio versionName" >&2
  exit 1
fi

if AAPT="${aapt}" HEIST_VERSION_CODE=354 HEIST_VERSION_NAME=0.9.9.354 \
  "${verify_script}" "${apk}" The-Big-Store >/dev/null 2>&1; then
  echo "APK version verifier accepted a non-gogio version" >&2
  exit 1
fi
