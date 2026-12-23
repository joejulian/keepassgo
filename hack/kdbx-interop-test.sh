#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work_dir="$(mktemp -d "${TMPDIR:-/tmp}/keepassgo-kdbx-interop.XXXXXX")"

source "${repo_root}/hack/kdbx-interop-download.sh"
source "${repo_root}/hack/kdbx-interop-git.sh"

cleanup() {
  local resolved
  resolved="$(realpath -e "${work_dir}")" || return
  if [[ "${resolved}" != "${work_dir}" || "$(basename "${resolved}")" != keepassgo-kdbx-interop.* ]]; then
    printf 'Refusing to remove unexpected interoperability test directory: %s\n' "${resolved}" >&2
    return 1
  fi
  rm -r -- "${resolved}"
}
trap cleanup EXIT

keepass_version='2.62'
keepass_sha256='9c07b0539a013ee5e22b26fd806e472c1858bc2f3f7b3b4406f4404774263ac0'
keepass_archive="${work_dir}/keepass-source.zip"
keepass_source="${work_dir}/keepass-source"
download_verified \
  "https://sourceforge.net/projects/keepass/files/KeePass%202.x/${keepass_version}/KeePass-${keepass_version}-Source.zip/download" \
  "${keepass_sha256}" \
  "${keepass_archive}"
mkdir -p "${keepass_source}"
unzip -q "${keepass_archive}" -d "${keepass_source}"
xbuild /verbosity:minimal /property:Configuration=Release /property:SignAssembly=false \
  "${keepass_source}/KeePassLib/KeePassLib.csproj"

kp2a_revision='0130bb8207e6d95aa65d08331ee105351f2f450c'
kp2a_archive_sha256='7bab12f4f3441d76e9df933b627d0fcaca69415013b5767fabebe2645177fda8'
kp2a_checkout="${work_dir}/keepass2android-source"
fetch_verified_git_checkout \
  'https://github.com/PhilippC/keepass2android.git' \
  'refs/tags/v1.16-r2' \
  "${kp2a_revision}" \
  "${kp2a_archive_sha256}" \
  "${kp2a_checkout}"
kp2a_source="${kp2a_checkout}/src/KeePassLib2Android"
kp2a_build="${work_dir}/kp2a-build"
mkdir -p "${kp2a_build}"

mapfile -d '' kp2a_sources < <(
  find "${kp2a_source}" -type f -name '*.cs' \
    ! -path '*/Cryptography/KeyDerivation/Argon2Kdf.cs' \
    ! -path '*/Cryptography/KeyDerivation/Argon2Kdf.Core.cs' \
    ! -path '*/Cryptography/SelfTest.cs' \
    ! -path '*/Kp2aLog.cs' \
    ! -path '*/Utility/GfxUtil.cs' \
    -print0 | sort -z
)
mcs -target:library -unsafe -langversion:7.2 \
  -define:EXCLUDE_KEYTRANSFORM \
  -r:System.Drawing -r:System.Security -r:System.Xml \
  -out:"${kp2a_build}/KeePassLib2Android.dll" \
  "${repo_root}/hack/kdbx-interop/kp2a-stubs.cs" \
  "${kp2a_sources[@]}"

keepass_build="${keepass_source}/Build/KeePassLib/Release"
mcs -langversion:7.2 \
  -r:"${keepass_build}/KeePassLib.dll" \
  -out:"${keepass_build}/keepass2-check.exe" \
  "${repo_root}/hack/kdbx-interop/kdbx-uuid-check.cs"
mcs -langversion:7.2 -define:KP2A \
  -r:"${kp2a_build}/KeePassLib2Android.dll" \
  -out:"${kp2a_build}/kp2a-check.exe" \
  "${repo_root}/hack/kdbx-interop/kdbx-uuid-check.cs"

state_dir="${work_dir}/state"
mkdir -p "${state_dir}"
KEEPASSGO_STATE_DIR="${state_dir}" \
KEEPASSGO_KP2A_CHECK="${kp2a_build}/kp2a-check.exe" \
KEEPASSGO_KEEPASS2_CHECK="${keepass_build}/keepass2-check.exe" \
  go test -tags nox11,nowayland,novulkan ./internal/session \
    -run '^(TestKDBXUpgradeExternalReaderRoundTrip|TestPasskeyMetadataSurvivesExternalReaderRoundTrip|TestRemoteBindingSynchronizationPropagatesDeletedEntryAfterRestart|TestSynchronizeRemotePreservesEntriesWhileRepairingDuplicateUUIDs|TestOpenRemoteRewritesDuplicateSerializedUUIDAcrossLiveAndRecycleEntries|TestSynchronizeFromRemoteRewritesDuplicateSerializedUUIDAtSource)$' \
    -count=1 -v
