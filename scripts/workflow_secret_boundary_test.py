#!/usr/bin/env python3
"""Verify pull-request CI cannot receive release-signing secrets."""

import re
from pathlib import Path


WORKFLOW = Path(".gitea/workflows/ci.yml")
REBUILD_WORKFLOW = Path(".gitea/workflows/rebuild-release.yml")
STEP_PREFIX = "      - name: "
PUBLISH_JOB_MARKER = "  publish-release:\n"
PUBLISH_EVENT_GUARD = (
    "if: startsWith(gitea.ref, 'refs/tags/') || "
    "(gitea.ref == 'refs/heads/main' && gitea.event_name == 'push')"
)
SECRET_STEPS = {
    "Sign release APK",
    "Sign and verify release checksums",
    "Publish release artifacts",
}
REBUILD_SECRET_STEPS = {
    "Sign APK with trusted rotated lineage tooling",
    "Sign and verify rebuilt artifacts",
    "Transactionally replace historical release assets",
}
SECRET_REFERENCE = re.compile(r"\$\{\{\s*secrets\.")
AUTOMATIC_TOKEN_BINDING = "GITEA_TOKEN: ${{ secrets.GITEA_TOKEN }}"
LEGACY_RELEASE_TOKEN = "KEEPASSGO_RELEASE_TOKEN"
COSIGN_RELEASE = 'cosign-release: "v2.6.3"'


def step_block(workflow: str, name: str) -> str:
    marker = f"{STEP_PREFIX}{name}\n"
    start = workflow.find(marker)
    if start < 0:
        raise AssertionError(f"missing CI step: {name}")
    end = workflow.find(f"\n{STEP_PREFIX}", start + len(marker))
    if end < 0:
        end = len(workflow)
    return workflow[start:end]


def assert_publish_permissions(job_header: str, path: Path) -> None:
    permissions = re.search(
        r"^    permissions:\n((?:^      [a-z-]+: [a-z]+\n)+)",
        job_header,
        flags=re.MULTILINE,
    )
    if permissions is None:
        raise AssertionError(f"publish-release job has no permissions in {path}")
    permission_lines = permissions.group(1).splitlines()
    if permission_lines != ["      contents: write"]:
        raise AssertionError(
            f"publish-release permissions are not contents: write only in {path}"
        )


def assert_secret_boundary(
    path: Path,
    expected_secret_steps: set[str],
    required_event_guard: str | None = None,
) -> str:
    workflow = path.read_text(encoding="utf-8")
    if LEGACY_RELEASE_TOKEN in workflow:
        raise AssertionError(f"legacy release token is still referenced in {path}")

    publish_start = workflow.find(PUBLISH_JOB_MARKER)
    if publish_start < 0:
        raise AssertionError(f"missing publish-release job in {path}")

    untrusted_jobs = workflow[:publish_start]
    publish_job = workflow[publish_start:]
    job_header = publish_job.split("    steps:\n", maxsplit=1)[0]
    if SECRET_REFERENCE.search(untrusted_jobs):
        raise AssertionError(f"a build job references a repository secret in {path}")
    if "contents: write" in untrusted_jobs:
        raise AssertionError(f"a non-publication job can write repository contents in {path}")
    if required_event_guard is not None and required_event_guard not in job_header:
        raise AssertionError(f"publish-release job is not restricted to trusted events in {path}")
    assert_publish_permissions(job_header, path)

    if publish_job.count(AUTOMATIC_TOKEN_BINDING) != 1:
        raise AssertionError(
            f"publish-release must use exactly one automatic GITEA_TOKEN in {path}"
        )

    secret_steps = {
        line.removeprefix(STEP_PREFIX)
        for block in publish_job.split(f"\n{STEP_PREFIX}")
        if SECRET_REFERENCE.search(block)
        for line in block.splitlines()[:1]
    }
    if secret_steps != expected_secret_steps:
        raise AssertionError(
            f"unexpected set of secret-bearing steps in {path}: {sorted(secret_steps)}"
        )
    return workflow


def main() -> None:
    workflow = assert_secret_boundary(
        WORKFLOW,
        SECRET_STEPS,
        required_event_guard=PUBLISH_EVENT_GUARD,
    )
    assert_secret_boundary(REBUILD_WORKFLOW, REBUILD_SECRET_STEPS)

    unsigned_apk_block = step_block(workflow, "Build unsigned APK")
    if SECRET_REFERENCE.search(unsigned_apk_block):
        raise AssertionError("unsigned APK build references a repository secret")

    for path, expected_setup_go_steps in (
        (WORKFLOW, 2),
        (REBUILD_WORKFLOW, 1),
    ):
        contents = path.read_text(encoding="utf-8")
        if contents.count(COSIGN_RELEASE) != 1:
            raise AssertionError(f"{path} does not pin the patched Cosign release")
        setup_go_steps = re.findall(
            r"uses: actions/setup-go@[0-9a-f]{40}.*?(?=\n      - name:|\Z)",
            contents,
            flags=re.DOTALL,
        )
        if len(setup_go_steps) != expected_setup_go_steps:
            raise AssertionError(f"unexpected setup-go step count in {path}")
        if any("cache: false" not in step for step in setup_go_steps):
            raise AssertionError(f"setup-go cache is enabled in {path}")


if __name__ == "__main__":
    main()
