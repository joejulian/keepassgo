#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf 'usage: %s SOURCE_DIR RELEASE_TAG OUTPUT_APK\n' "$0" >&2
}

if [[ "$#" -ne 3 ]]; then
  usage
  exit 2
fi

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
source_dir="$(cd "$1" && pwd)"
release_tag="$2"
output_argument="$3"
mkdir -p "$(dirname "${output_argument}")"
output_apk="$(cd "$(dirname "${output_argument}")" && pwd)/$(basename "${output_argument}")"

if [[ ! "${release_tag}" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  printf 'release tag is not a canonical version: %s\n' "${release_tag}" >&2
  exit 1
fi

android_sdk_root="${ANDROID_SDK_ROOT:-/opt/android-sdk}"
android_ndk_root="${ANDROID_NDK_ROOT:-/opt/android-ndk}"
java_home="${JAVA_HOME:-/usr/lib/jvm/java-25-openjdk}"
apk_version="$("${script_dir}/../hack/android-version.sh" "${release_tag}" "${source_dir}")"

for required_dir in \
  "${source_dir}/androidsrc" \
  "${source_dir}/cmd/keepassgo" \
  "${android_sdk_root}" \
  "${android_ndk_root}"
do
  if [[ ! -d "${required_dir}" ]]; then
    printf 'required directory does not exist: %s\n' "${required_dir}" >&2
    exit 1
  fi
done

for required_file in \
  "${source_dir}/go.mod" \
  "${source_dir}/internal/assets/keepassgo-icon.png" \
  "${android_sdk_root}/platforms/android-35/android.jar"
do
  if [[ ! -f "${required_file}" ]]; then
    printf 'required file does not exist: %s\n' "${required_file}" >&2
    exit 1
  fi
done

for required_tool in "${java_home}/bin/java" "${java_home}/bin/javac" "${java_home}/bin/jar"; do
  if [[ ! -x "${required_tool}" ]]; then
    printf 'required Java 25 tool is not executable: %s\n' "${required_tool}" >&2
    exit 1
  fi
done

if ! "${java_home}/bin/java" -version 2>&1 | grep -q 'version "25'; then
  printf 'JAVA_HOME must point to Java 25: %s\n' "${java_home}" >&2
  exit 1
fi

mapfile -t java_sources < <(find "${source_dir}/androidsrc" -type f -name '*.java' -print | sort)
if [[ "${#java_sources[@]}" -eq 0 ]]; then
  printf 'no Android helper sources found under %s\n' "${source_dir}/androidsrc" >&2
  exit 1
fi

classes_dir="$(mktemp -d)"
cleanup_classes() {
  if [[ -d "${classes_dir}" ]]; then
    rm -r -- "${classes_dir}"
  fi
}
trap cleanup_classes EXIT

mkdir -p "${source_dir}/android"
"${java_home}/bin/javac" \
  -classpath "${android_sdk_root}/platforms/android-35/android.jar" \
  -d "${classes_dir}" \
  "${java_sources[@]}"
"${java_home}/bin/jar" --create \
  --file "${source_dir}/android/keepassgo-android.jar" \
  -C "${classes_dir}" .

(
  cd "${source_dir}"
  ANDROID_HOME="${android_sdk_root}" \
  ANDROID_SDK_ROOT="${android_sdk_root}" \
  ANDROID_NDK_ROOT="${android_ndk_root}" \
  JAVA_HOME="${java_home}" \
    go tool gogio \
      -target android \
      -arch arm64,amd64 \
      -buildmode exe \
      -appid org.julianfamily.keepassgo \
      -ldflags "-X git.julianfamily.org/keepassgo/internal/appui.appVersion=${release_tag}" \
      -o "${output_apk}" \
      -version "${apk_version}" \
      -minsdk 28 \
      -targetsdk 35 \
      -icon internal/assets/keepassgo-icon.png \
      ./cmd/keepassgo
)

if [[ ! -s "${output_apk}" ]]; then
  printf 'unsigned APK build did not produce output: %s\n' "${output_apk}" >&2
  exit 1
fi
"${script_dir}/remove_android_v4_idsig.sh" "${output_apk}"
"${script_dir}/verify_android_apk_version.sh" "${output_apk}" "${apk_version}"

printf 'Built audited unsigned APK from %s.\n' "${release_tag}"
