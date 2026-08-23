#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
gitea_ref="${GITEA_REF:-}"

if [[ "${gitea_ref}" == refs/tags/* ]]; then
  tag_name="${GITEA_REF_NAME:-}"
  if [[ -z "${tag_name}" ]]; then
    echo "GITEA_REF_NAME is required for a tag build" >&2
    exit 1
  fi

  tag_ref="refs/tags/${tag_name}"
  if ! git show-ref --verify --quiet "${tag_ref}"; then
    printf 'tag ref is unavailable: %s\n' "${tag_ref}" >&2
    exit 1
  fi
  if [[ "$(git cat-file -t "${tag_ref}")" == "tag" ]]; then
    tagger_name="$(git for-each-ref --format='%(taggername)' "${tag_ref}")"
    tagger_email="$(git for-each-ref --format='%(taggeremail)' "${tag_ref}")"
    if [[ "${tagger_name}" == "Gitea Actions" && "${tagger_email}" == "<keepassgo-ci@example.invalid>" ]]; then
      echo "skip-generated-tag"
      exit 0
    fi
  fi

  echo "release"
  exit 0
fi

if [[ "${gitea_ref}" == "refs/heads/main" ]]; then
  if [[ "$("${script_dir}/next-version.sh")" != "skip" ]]; then
    echo "release"
    exit 0
  fi
fi

echo "test"
