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
SECRET_REFERENCE = re.compile(r"\$\{\{\s*secrets\.")


def step_block(workflow: str, name: str) -> str:
    marker = f"{STEP_PREFIX}{name}\n"
    start = workflow.find(marker)
    if start < 0:
        raise AssertionError(f"missing CI step: {name}")
    end = workflow.find(f"\n{STEP_PREFIX}", start + len(marker))
    if end < 0:
        end = len(workflow)
    return workflow[start:end]


def main() -> None:
    workflow = WORKFLOW.read_text(encoding="utf-8")
    publish_start = workflow.find(PUBLISH_JOB_MARKER)
    if publish_start < 0:
        raise AssertionError("missing publish-release job")

    untrusted_jobs = workflow[:publish_start]
    publish_job = workflow[publish_start:]
    if SECRET_REFERENCE.search(untrusted_jobs):
        raise AssertionError("a pull-request-capable job references a repository secret")
    if PUBLISH_EVENT_GUARD not in publish_job.split("    steps:\n", maxsplit=1)[0]:
        raise AssertionError("publish-release job is not restricted to trusted events")

    secret_steps = {
        line.removeprefix(STEP_PREFIX)
        for block in publish_job.split(f"\n{STEP_PREFIX}")
        if SECRET_REFERENCE.search(block)
        for line in block.splitlines()[:1]
    }
    if secret_steps != SECRET_STEPS:
        raise AssertionError(
            f"unexpected set of secret-bearing CI steps: {sorted(secret_steps)}"
        )

    unsigned_apk_block = step_block(workflow, "Build unsigned APK")
    if SECRET_REFERENCE.search(unsigned_apk_block):
        raise AssertionError("unsigned APK build references a repository secret")

    for path, expected_setup_go_steps in (
        (WORKFLOW, 2),
        (REBUILD_WORKFLOW, 1),
    ):
        contents = path.read_text(encoding="utf-8")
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
