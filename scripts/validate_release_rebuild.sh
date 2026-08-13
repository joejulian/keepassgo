#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf 'usage: %s RELEASE_TAG\n' "$0" >&2
}

if [[ "$#" -ne 1 ]]; then
  usage
  exit 2
fi

release_tag="$1"
repo_root="$(git -C "$(dirname "${BASH_SOURCE[0]}")/.." rev-parse --show-toplevel)"

case "${release_tag}" in
  v0.9.3)
    expected_tag_object=0dded04787c367abced312c460e3b5807e94120b
    expected_commit=2db6cab63e6eb16cf0dd675f5ac2280c1583070e
    ;;
  v0.9.4)
    expected_tag_object=e46b9d6abcd146acca8964be69a27c61cf7aae93
    expected_commit=bfc193fba514fa45e7f64b301dbf49b243722f26
    ;;
  v0.9.5)
    expected_tag_object=36ee88d9fdf62408fb4d08f67e8a7ef7b22b0a25
    expected_commit=e93f4809e6da03931aa4913eefddad4a7faadb25
    ;;
  v0.9.6)
    expected_tag_object=82b5ab08c331a6a8182dd13db80fdddee4b08c13
    expected_commit=8bbb0137e6a0dfe2d1dcd768671d5435ae5715eb
    ;;
  v0.9.7)
    expected_tag_object=f2ac80c481d4481050406257174e0666c417f547
    expected_commit=d3759ab77eeab5aaea2ea54bcd5cdc1f27def8d0
    ;;
  *)
    printf 'release tag is not in the audited rebuild allowlist: %s\n' "${release_tag}" >&2
    exit 1
    ;;
esac

tag_ref="refs/tags/${release_tag}"
if ! git -C "${repo_root}" show-ref --verify --quiet "${tag_ref}"; then
  printf 'audited release tag is missing: %s\n' "${release_tag}" >&2
  exit 1
fi

actual_tag_object="$(git -C "${repo_root}" rev-parse "${tag_ref}")"
actual_commit="$(git -C "${repo_root}" rev-parse "${tag_ref}^{commit}")"
actual_type="$(git -C "${repo_root}" cat-file -t "${tag_ref}")"

if [[ "${actual_type}" != tag ]]; then
  printf 'audited release ref is not an annotated tag: %s\n' "${release_tag}" >&2
  exit 1
fi
if [[ "${actual_tag_object}" != "${expected_tag_object}" ]]; then
  printf 'audited release tag object changed for %s\n' "${release_tag}" >&2
  exit 1
fi
if [[ "${actual_commit}" != "${expected_commit}" ]]; then
  printf 'audited release commit changed for %s\n' "${release_tag}" >&2
  exit 1
fi

printf '%s\n' "${expected_commit}"
