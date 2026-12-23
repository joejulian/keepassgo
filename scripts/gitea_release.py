#!/usr/bin/env python3
import argparse
import hashlib
import json
import mimetypes
import pathlib
import re
import sys
import urllib.error
import urllib.parse
import urllib.request
import uuid
from collections.abc import Mapping
from types import MappingProxyType


SIGNATURE_ASSET = "checksums.txt.sig"
BUNDLE_ASSET = "checksums.txt.sigstore.json"
REQUIRED_EVIDENCE = {"checksums.txt", SIGNATURE_ASSET, BUNDLE_ASSET, "cosign.pub"}
SHA256 = re.compile(r"[0-9a-f]{64}")
MANIFEST_ENTRY = re.compile(rb"([0-9a-f]{64})  ([A-Za-z0-9][A-Za-z0-9._-]*)")


class ReleaseTransactionError(RuntimeError):
    """Raised when a release cannot be replaced without violating its invariants."""


def request_json(method: str, url: str, token: str, payload: dict | None = None) -> dict:
    data = None
    headers = {"Authorization": f"token {token}", "Accept": "application/json"}
    if payload is not None:
        data = json.dumps(payload).encode()
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(url, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req) as resp:
            return json.loads(resp.read().decode())
    except urllib.error.HTTPError as err:
        err.close()
        raise


def request_no_content(method: str, url: str, token: str) -> None:
    req = urllib.request.Request(
        url,
        headers={"Authorization": f"token {token}", "Accept": "application/json"},
        method=method,
    )
    try:
        with urllib.request.urlopen(req):
            return
    except urllib.error.HTTPError as err:
        err.close()
        raise


def _repo_base(server: str, repo: str) -> str:
    return f"{server.rstrip('/')}/api/v1/repos/{repo}"


def _release_by_tag(server: str, repo: str, token: str, tag: str) -> dict:
    tag_url = (
        f"{_repo_base(server, repo)}/releases/tags/"
        f"{urllib.parse.quote(tag, safe='')}"
    )
    return request_json("GET", tag_url, token)


def _get_or_create_release_with_status(
    server: str, repo: str, token: str, tag: str
) -> tuple[dict, bool]:
    try:
        return _release_by_tag(server, repo, token, tag), False
    except urllib.error.HTTPError as err:
        if err.code != 404:
            raise
    payload = {
        "tag_name": tag,
        "name": tag,
        "draft": False,
        "prerelease": False,
    }
    release = request_json(
        "POST", f"{_repo_base(server, repo)}/releases", token, payload
    )
    return release, True


def get_or_create_release(server: str, repo: str, token: str, tag: str) -> dict:
    release, _ = _get_or_create_release_with_status(server, repo, token, tag)
    return release


def _asset_id(asset: dict) -> int:
    asset_id = asset.get("id")
    if not isinstance(asset_id, int):
        raise ReleaseTransactionError("release asset is missing an integer id")
    return asset_id


def _asset_names(assets: list[dict]) -> list[str]:
    names = []
    for asset in assets:
        name = asset.get("name")
        if not isinstance(name, str) or not name:
            raise ReleaseTransactionError("release asset is missing a name")
        names.append(name)
    return names


def _require_exact_names(assets: list[dict], expected: set[str], context: str) -> None:
    names = _asset_names(assets)
    if len(names) != len(expected) or set(names) != expected:
        raise ReleaseTransactionError(
            f"{context} asset names do not match the expected release manifest"
        )


def _upload_asset(
    server: str,
    repo: str,
    token: str,
    release_id: int,
    path: pathlib.Path,
    name: str,
    expected_digest: str,
) -> None:
    data = path.read_bytes()
    if hashlib.sha256(data).hexdigest() != expected_digest:
        raise ReleaseTransactionError(f"upload asset failed SHA-256 verification: {path.name}")
    query = urllib.parse.urlencode({"name": name})
    url = f"{_repo_base(server, repo)}/releases/{release_id}/assets?{query}"
    content_type = mimetypes.guess_type(path.name)[0] or "application/octet-stream"
    req = urllib.request.Request(
        url,
        data=data,
        headers={
            "Authorization": f"token {token}",
            "Accept": "application/json",
            "Content-Type": content_type,
        },
        method="POST",
    )
    try:
        with urllib.request.urlopen(req) as resp:
            resp.read()
    except urllib.error.HTTPError as err:
        err.close()
        raise


def _rename_asset(
    server: str,
    repo: str,
    token: str,
    release_id: int,
    asset_id: int,
    name: str,
) -> None:
    url = f"{_repo_base(server, repo)}/releases/{release_id}/assets/{asset_id}"
    request_json("PATCH", url, token, {"name": name})


def _delete_asset(
    server: str, repo: str, token: str, release_id: int, asset_id: int
) -> None:
    url = f"{_repo_base(server, repo)}/releases/{release_id}/assets/{asset_id}"
    request_no_content("DELETE", url, token)


def _delete_release(
    server: str, repo: str, token: str, release_id: int
) -> None:
    url = f"{_repo_base(server, repo)}/releases/{release_id}"
    request_no_content("DELETE", url, token)


def _download_sha256(server: str, token: str, asset: dict) -> str:
    browser_url = asset.get("browser_download_url")
    if not isinstance(browser_url, str) or not browser_url:
        raise ReleaseTransactionError("release asset is missing a download URL")

    server_url = urllib.parse.urlsplit(server)
    asset_url = urllib.parse.urlsplit(browser_url)
    if not asset_url.path:
        raise ReleaseTransactionError("release asset download URL is missing a path")
    url = urllib.parse.urlunsplit(
        server_url._replace(
            path=asset_url.path,
            query=asset_url.query,
            fragment="",
        )
    )

    req = urllib.request.Request(
        url,
        headers={
            "Authorization": f"token {token}",
            "Accept": "application/octet-stream",
        },
        method="GET",
    )
    digest = hashlib.sha256()
    try:
        with urllib.request.urlopen(req) as resp:
            while chunk := resp.read(1024 * 1024):
                digest.update(chunk)
    except urllib.error.HTTPError as err:
        err.close()
        raise
    return digest.hexdigest()


def _local_sha256(path: pathlib.Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as artifact:
        while chunk := artifact.read(1024 * 1024):
            digest.update(chunk)
    return digest.hexdigest()


def _load_verified_manifest(path: pathlib.Path, expected_digest: str) -> Mapping[str, str]:
    if not SHA256.fullmatch(expected_digest) or not path.is_file():
        raise ReleaseTransactionError("missing verified release manifest or invalid signing digest")
    data = path.read_bytes()
    if hashlib.sha256(data).hexdigest() != expected_digest:
        raise ReleaseTransactionError("verified release manifest failed SHA-256 verification")
    digests = {}
    for line in data.splitlines():
        entry = MANIFEST_ENTRY.fullmatch(line)
        if entry is None:
            raise ReleaseTransactionError("invalid entry in verified release manifest")
        digest, name = (value.decode("ascii") for value in entry.groups())
        if name in digests:
            raise ReleaseTransactionError(f"duplicate entry in verified release manifest: {name}")
        digests[name] = digest
    return MappingProxyType(digests)


def _verify_local_assets(paths: list[pathlib.Path], digests: Mapping[str, str]) -> None:
    names = {path.name for path in paths}
    if len(names) != len(paths):
        raise ReleaseTransactionError("incoming artifacts have duplicate basenames")
    if not REQUIRED_EVIDENCE <= names:
        raise ReleaseTransactionError(
            "incoming artifacts must include checksums.txt, both signatures, and cosign.pub"
        )
    if names != set(digests):
        raise ReleaseTransactionError("incoming artifacts do not match verified release manifest")
    for path in paths:
        if not path.is_file():
            raise ReleaseTransactionError(f"missing regular release asset: {path.name}")
        if _local_sha256(path) != digests[path.name]:
            raise ReleaseTransactionError(f"local asset failed SHA-256 verification: {path.name}")


def _assets_by_name(assets: list[dict]) -> dict[str, dict]:
    names = _asset_names(assets)
    if len(names) != len(set(names)):
        raise ReleaseTransactionError("release contains duplicate asset names")
    return dict(zip(names, assets, strict=True))


def _delete_candidates_best_effort(
    server: str,
    repo: str,
    token: str,
    release_id: int,
    tag: str,
    candidate_names: set[str],
    candidate_ids: set[int],
) -> None:
    for _ in range(2):
        try:
            release = _release_by_tag(server, repo, token, tag)
            assets = release.get("assets", [])
            targets = [
                asset
                for asset in assets
                if asset.get("name") in candidate_names
                or asset.get("id") in candidate_ids
            ]
        except Exception:  # Best-effort cleanup must preserve the original error.
            continue
        if not targets:
            break
        for asset in targets:
            try:
                _delete_asset(server, repo, token, release_id, _asset_id(asset))
            except Exception:  # Best-effort cleanup tries every candidate.
                continue


def _restore_old_assets_best_effort(
    server: str,
    repo: str,
    token: str,
    release_id: int,
    tag: str,
    old_names_by_id: dict[int, str],
) -> None:
    for _ in range(2):
        try:
            release = _release_by_tag(server, repo, token, tag)
            assets_by_id = {_asset_id(asset): asset for asset in release.get("assets", [])}
        except Exception:  # Best-effort restoration must preserve the original error.
            continue
        pending = [
            (asset_id, original_name)
            for asset_id, original_name in old_names_by_id.items()
            if asset_id in assets_by_id
            and assets_by_id[asset_id].get("name") != original_name
        ]
        if not pending:
            break
        for asset_id, original_name in pending:
            try:
                _rename_asset(
                    server,
                    repo,
                    token,
                    release_id,
                    asset_id,
                    original_name,
                )
            except Exception:  # Best-effort restoration tries every old asset.
                continue


def _restore_after_failure(
    server: str,
    repo: str,
    token: str,
    release_id: int,
    tag: str,
    old_names_by_id: dict[int, str],
    candidate_names: set[str],
    candidate_ids: set[int],
    delete_created_release: bool,
) -> None:
    _delete_candidates_best_effort(
        server,
        repo,
        token,
        release_id,
        tag,
        candidate_names,
        candidate_ids,
    )
    _restore_old_assets_best_effort(
        server, repo, token, release_id, tag, old_names_by_id
    )
    try:
        restored = _release_by_tag(server, repo, token, tag)
        _require_exact_names(
            restored.get("assets", []), set(old_names_by_id.values()), "restored"
        )
        restored_by_id = {
            _asset_id(asset): asset for asset in restored.get("assets", [])
        }
        for asset_id, original_name in old_names_by_id.items():
            if restored_by_id.get(asset_id, {}).get("name") != original_name:
                raise ReleaseTransactionError(
                    "restored release contains a replacement for an original asset"
                )
        if delete_created_release:
            _delete_release(server, repo, token, release_id)
    except Exception as err:
        raise ReleaseTransactionError(
            "release asset transaction failed and rollback could not be verified"
        ) from err


def replace_release_assets(
    server: str,
    repo: str,
    token: str,
    tag: str,
    paths: list[pathlib.Path],
    expected_digests: Mapping[str, str],
) -> None:
    digests = MappingProxyType(dict(expected_digests))
    _verify_local_assets(paths, digests)
    incoming_names = [path.name for path in paths]
    incoming_name_set = set(incoming_names)
    signature_assets = {SIGNATURE_ASSET, BUNDLE_ASSET}

    release, created = _get_or_create_release_with_status(server, repo, token, tag)
    release_id = release.get("id")
    if not isinstance(release_id, int):
        raise ReleaseTransactionError("release is missing an integer id")
    old_assets = release.get("assets", [])
    old_names = _asset_names(old_assets)
    old_name_set = set(old_names)
    allowed_existing_names = {
        frozenset(incoming_name_set),
        frozenset(incoming_name_set - {BUNDLE_ASSET}),
        frozenset(incoming_name_set - signature_assets),
    }
    if not (created and not old_assets) and (
        len(old_names) != len(old_name_set)
        or frozenset(old_name_set) not in allowed_existing_names
    ):
        raise ReleaseTransactionError(
            "existing asset names do not match the incoming release manifest"
        )

    while True:
        transaction_id = uuid.uuid4().hex
        candidate_name_by_final = {
            name: f"candidate-{transaction_id}-{index}"
            for index, name in enumerate(incoming_names)
        }
        rollback_name_by_final = {
            name: f"rollback-{transaction_id}-{index}"
            for index, name in enumerate(old_names)
        }
        transaction_names = set(candidate_name_by_final.values()) | set(
            rollback_name_by_final.values()
        )
        if not transaction_names & incoming_name_set:
            break
    candidate_names = set(candidate_name_by_final.values())
    old_names_by_id = {_asset_id(asset): asset["name"] for asset in old_assets}
    candidate_ids: set[int] = set()

    try:
        for path in paths:
            _upload_asset(
                server,
                repo,
                token,
                release_id,
                path,
                candidate_name_by_final[path.name],
                digests[path.name],
            )

        staged_release = _release_by_tag(server, repo, token, tag)
        staged_assets = staged_release.get("assets", [])
        _require_exact_names(
            staged_assets,
            old_name_set | candidate_names,
            "staged",
        )
        staged_by_name = _assets_by_name(staged_assets)
        candidate_assets_by_final = {
            final_name: staged_by_name[candidate_name]
            for final_name, candidate_name in candidate_name_by_final.items()
        }
        candidate_ids = {
            _asset_id(asset) for asset in candidate_assets_by_final.values()
        }
        for name, expected_digest in digests.items():
            remote_digest = _download_sha256(
                server,
                token,
                candidate_assets_by_final[name],
            )
            if remote_digest != expected_digest:
                raise ReleaseTransactionError(
                    f"staged asset failed SHA-256 verification: {name}"
                )
    except Exception:
        _restore_after_failure(
            server,
            repo,
            token,
            release_id,
            tag,
            old_names_by_id,
            candidate_names,
            candidate_ids,
            created,
        )
        raise

    try:
        for asset in old_assets:
            final_name = asset["name"]
            _rename_asset(
                server,
                repo,
                token,
                release_id,
                _asset_id(asset),
                rollback_name_by_final[final_name],
            )

        for final_name in incoming_names:
            candidate = candidate_assets_by_final[final_name]
            _rename_asset(
                server,
                repo,
                token,
                release_id,
                _asset_id(candidate),
                final_name,
            )

        swapped_release = _release_by_tag(server, repo, token, tag)
        swapped_assets = swapped_release.get("assets", [])
        expected_swapped_names = incoming_name_set | set(
            rollback_name_by_final.values()
        )
        _require_exact_names(swapped_assets, expected_swapped_names, "swapped")
        swapped_by_name = _assets_by_name(swapped_assets)
        for name, expected_digest in digests.items():
            remote_digest = _download_sha256(
                server,
                token,
                swapped_by_name[name],
            )
            if remote_digest != expected_digest:
                raise ReleaseTransactionError(
                    f"published asset failed SHA-256 verification: {name}"
                )
        # Finish the transaction only if local inputs still match the audited release.
        _verify_local_assets(paths, digests)
    except Exception:
        _restore_after_failure(
            server,
            repo,
            token,
            release_id,
            tag,
            old_names_by_id,
            candidate_names,
            candidate_ids,
            created,
        )
        raise

    rollback_ids = {_asset_id(asset) for asset in old_assets}
    for _ in range(2):
        try:
            current = _release_by_tag(server, repo, token, tag)
            remaining = [
                asset
                for asset in current.get("assets", [])
                if asset.get("id") in rollback_ids
            ]
        except Exception:
            continue
        if not remaining:
            break
        for asset in remaining:
            try:
                _delete_asset(server, repo, token, release_id, _asset_id(asset))
            except Exception:
                continue

    final_release = _release_by_tag(server, repo, token, tag)
    _require_exact_names(final_release.get("assets", []), incoming_name_set, "final")


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--server", required=True)
    parser.add_argument("--repo", required=True)
    parser.add_argument("--token", required=True)
    parser.add_argument("--tag", required=True)
    parser.add_argument("--verified-manifest", type=pathlib.Path, required=True)
    parser.add_argument("--verified-manifest-sha256", required=True)
    parser.add_argument("--check-only", action="store_true")
    parser.add_argument("artifacts", nargs="+")
    args = parser.parse_args()

    paths = [pathlib.Path(p) for p in args.artifacts]
    try:
        digests = _load_verified_manifest(args.verified_manifest, args.verified_manifest_sha256)
        if args.check_only:
            _verify_local_assets(paths, digests)
        else:
            replace_release_assets(args.server, args.repo, args.token, args.tag, paths, digests)
    except (OSError, ReleaseTransactionError) as err:
        print(err, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
