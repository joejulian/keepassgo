#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
sign_script="${repo_root}/scripts/sign_android_apk.sh"
verify_script="${repo_root}/scripts/verify_android_signing_lineage.sh"
test_dir="$(mktemp -d)"

cleanup() {
  rm -r -- "${test_dir}"
}
trap cleanup EXIT

resolve_tool() {
  local tool_name="$1"
  local sdk_tool

  if command -v "${tool_name}" >/dev/null 2>&1; then
    command -v "${tool_name}"
    return
  fi

  sdk_tool="$(find "${ANDROID_SDK_ROOT:-/opt/android-sdk}/build-tools" -mindepth 2 -maxdepth 2 -type f -name "${tool_name}" -print 2>/dev/null | sort -V | tail -n 1)"
  test -n "${sdk_tool}"
  printf '%s\n' "${sdk_tool}"
}

apksigner_bin="$(resolve_tool apksigner)"
aapt2_bin="$(resolve_tool aapt2)"
java_home="${JAVA_HOME:-/usr/lib/jvm/java-25-openjdk}"
if [[ ! -x "${java_home}/bin/keytool" ]]; then
  for java_candidate in /usr/lib/jvm/java-26-openjdk /usr/lib/jvm/default; do
    if [[ -x "${java_candidate}/bin/keytool" ]]; then
      java_home="${java_candidate}"
      break
    fi
  done
fi
keytool_bin="${java_home}/bin/keytool"
old_keystore="${test_dir}/danny-ocean.keystore"
old_password_file="${test_dir}/danny-ocean.pass"
new_keystore="${test_dir}/debbie-ocean.keystore"
new_password_file="${test_dir}/debbie-ocean.pass"
lineage_file="${test_dir}/ocean-crew.lineage"
apk_path="${test_dir}/bellagio-vault.apk"
manifest_path="${test_dir}/AndroidManifest.xml"

printf '%s\n' 'eleven-crew-original-signer' >"${old_password_file}"
printf '%s\n' 'eight-crew-rotated-signer' >"${new_password_file}"
chmod 600 "${old_password_file}" "${new_password_file}"

"${keytool_bin}" -genkeypair -noprompt \
  -alias keepassgo-release \
  -keyalg RSA \
  -keysize 2048 \
  -validity 3650 \
  -dname "CN=Danny Ocean, OU=Bellagio Crew, O=Heist Movie, C=US" \
  -keystore "${old_keystore}" \
  -storepass:file "${old_password_file}" \
  -keypass:file "${old_password_file}" >/dev/null 2>&1

"${keytool_bin}" -genkeypair -noprompt \
  -alias keepassgo-release \
  -keyalg RSA \
  -keysize 2048 \
  -validity 3650 \
  -dname "CN=Debbie Ocean, OU=Met Gala Crew, O=Heist Movie, C=US" \
  -keystore "${new_keystore}" \
  -storepass:file "${new_password_file}" \
  -keypass:file "${new_password_file}" >/dev/null 2>&1

"${apksigner_bin}" rotate \
  --out "${lineage_file}" \
  --old-signer \
  --ks "${old_keystore}" \
  --ks-key-alias keepassgo-release \
  --ks-pass "file:${old_password_file}" \
  --set-installed-data true \
  --set-shared-uid false \
  --set-permission false \
  --set-rollback false \
  --set-auth false \
  --new-signer \
  --ks "${new_keystore}" \
  --ks-key-alias keepassgo-release \
  --ks-pass "file:${new_password_file}" >/dev/null

cat >"${manifest_path}" <<'MANIFEST'
<manifest xmlns:android="http://schemas.android.com/apk/res/android"
    package="invalid.example.bellagio">
    <uses-sdk android:minSdkVersion="28" android:targetSdkVersion="35" />
    <application android:label="Ocean's Eleven" />
</manifest>
MANIFEST
"${aapt2_bin}" link \
  -o "${apk_path}" \
  --manifest "${manifest_path}" \
  -I "${ANDROID_SDK_ROOT:-/opt/android-sdk}/platforms/android-35/android.jar"

APKSIGNER="${apksigner_bin}" "${sign_script}" \
  "${apk_path}" \
  "${new_keystore}" \
  "${new_password_file}" \
  "${lineage_file}"

verify_output="$("${apksigner_bin}" verify --min-sdk-version 28 --verbose --print-certs "${apk_path}")"
old_digest="$("${keytool_bin}" -list -v -keystore "${old_keystore}" -storepass:file "${old_password_file}" | sed -n -E 's/^[[:space:]]*SHA256: //p' | tr -d ':')"
new_digest="$("${keytool_bin}" -list -v -keystore "${new_keystore}" -storepass:file "${new_password_file}" | sed -n -E 's/^[[:space:]]*SHA256: //p' | tr -d ':')"

printf '%s\n' "${verify_output}" | grep -Fqi "certificate SHA-256 digest: ${new_digest}"
printf '%s\n' "${verify_output}" | grep -Fq 'Verified using v3 scheme (APK Signature Scheme v3): true'
APKSIGNER="${apksigner_bin}" "${verify_script}" "${apk_path}" "${old_digest}" "${new_digest}"

printf '%s\n' 'Android signing-lineage behavior test passed.'
