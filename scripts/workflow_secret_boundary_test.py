#!/usr/bin/env python3
"""Verify pull-request CI cannot receive release-signing secrets."""

import os
import re
import subprocess
import tempfile
from pathlib import Path

WORKFLOW = Path(".gitea/workflows/ci.yml")
REBUILD_WORKFLOW = Path(".gitea/workflows/rebuild-release.yml")
STEP_PREFIX = "      - name: "
PUBLISH_EVENT_GUARD = (
    "if: (startsWith(gitea.ref, 'refs/tags/') || "
    "(gitea.ref == 'refs/heads/main' && gitea.event_name == 'push')) && "
    "needs.release-plan.outputs.mode == 'release'"
)
GENERATED_TAG_SKIP_GUARD = (
    "if: needs.release-plan.outputs.mode != 'skip-generated-tag'"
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
AUTOMATIC_TOKEN_BINDING = "GITEA_TOKEN: ${{ secrets.RELEASE_GITEA_TOKEN }}"
LEGACY_RELEASE_TOKEN = "KEEPASSGO_RELEASE_TOKEN"
COSIGN_INSTALL_COMMAND = "scripts/install_cosign.sh /usr/local/bin/cosign"
BUILD_RUNNER_LABEL = "keepassgo-android"
SIGNING_RUNNER_LABEL = "keepassgo-signing"
CHECKOUT_NODE24_PIN = "3d3c42e5aac5ba805825da76410c181273ba90b1"
SETUP_GO_NODE24_PIN = "d8cbb8045d7f43706b9177cceb36c1f91a6644d5"
GIO_CHECKOUTS = {
    "Gio": ("gio", "gio-patched"),
    "gogio": ("gogio", "gio-cmd-patched"),
}
EXPECTED_BUILD_JOBS = {
    WORKFLOW: {"release-plan", "lint-test", "build"},
    REBUILD_WORKFLOW: {"build-historical"},
}


def step_block(workflow: str, name: str) -> str:
    marker = f"{STEP_PREFIX}{name}\n"
    start = workflow.find(marker)
    if start < 0:
        raise AssertionError(f"missing CI step: {name}")
    end = workflow.find(f"\n{STEP_PREFIX}", start + len(marker))
    if end < 0:
        end = len(workflow)
    return workflow[start:end]


def workflow_jobs(workflow: str, path: Path) -> dict[str, str]:
    jobs_marker = "jobs:\n"
    jobs_start = workflow.find(jobs_marker)
    if jobs_start < 0:
        raise AssertionError(f"missing jobs section in {path}")

    jobs_body = workflow[jobs_start + len(jobs_marker) :]
    job_markers = list(
        re.finditer(r"^  ([a-z0-9-]+):\n", jobs_body, flags=re.MULTILINE)
    )
    if not job_markers:
        raise AssertionError(f"missing workflow jobs in {path}")

    return {
        marker.group(1): jobs_body[
            marker.start() : (
                job_markers[index + 1].start()
                if index + 1 < len(job_markers)
                else len(jobs_body)
            )
        ]
        for index, marker in enumerate(job_markers)
    }


def assert_required_validation(lint_job: str, build_job: str) -> None:
    steps = {
        "Checkout": ("source", "SOURCE"),
        "Test KeePass source interoperability": ("keepass_interop", "KEEPASS_INTEROP"),
        "Lint": ("go_lint", "GO_LINT"),
        "Test": ("go_test", "GO_TEST"),
        "Firefox extension lint": ("firefox_lint", "FIREFOX_LINT"),
    }
    gate = step_block(lint_job, "Confirm required validation completed")
    if "    outputs:\n      validated: ${{ steps.validation.outputs.validated }}\n" not in lint_job:
        raise AssertionError("lint-test does not expose its validation outcome")
    if "id: validation\n" not in gate or "if: always()\n" not in gate or not lint_job.rstrip().endswith(gate.rstrip()):
        raise AssertionError("required validation must always run at the end of lint-test")
    for name, (identifier, env) in steps.items():
        if f"id: {identifier}\n" not in step_block(lint_job, name):
            raise AssertionError(f"missing required CI step identifier: {identifier}")
        if f"{env}: ${{{{ steps.{identifier}.outcome }}}}\n" not in gate:
            raise AssertionError(f"gate does not inspect required outcome for {name}")
    if "PRIOR_JOB_STATUS: ${{ job.status }}\n" not in gate:
        raise AssertionError("gate does not check for other earlier failures")
    build_gate = step_block(build_job, "Require completed validation")
    if "needs: lint-test\n" not in build_job or not build_job.split("    steps:\n", 1)[1].startswith(build_gate):
        raise AssertionError("build must check validation before any work")
    if "VALIDATED: ${{ needs.lint-test.outputs.validated }}\n" not in build_gate:
        raise AssertionError("build does not consume the lint-test gate outcome")

    def run(block: str, variables: dict[str, str]) -> subprocess.CompletedProcess[str]:
        script = block.split("\n        run: |\n", 1)[1]
        return subprocess.run(
            ["bash", "-c", script], env={"PATH": os.defpath, **variables},
            capture_output=True, text=True, check=False,
        )

    with tempfile.TemporaryDirectory() as scratch:
        output = Path(scratch) / "outputs"
        success = {env: "success" for _, env in steps.values()}
        success.update(GITHUB_OUTPUT=str(output), PRIOR_JOB_STATUS="success")
        for name in (env for env in success if env != "GITHUB_OUTPUT"):
            for status in ("", "failure", "skipped", "cancelled"):
                result = run(gate, {**success, name: status})
                if result.returncode == 0 or output.exists() or name not in result.stderr:
                    raise AssertionError(f"gate accepted required validation {name}={status!r}")
        if run(gate, success).returncode != 0 or output.read_text() != "validated=true\n":
            raise AssertionError("gate did not attest successful validation")
    for status in ("", "false", "success", "true"):
        if (run(build_gate, {"VALIDATED": status}).returncode == 0) != (status == "true"):
            raise AssertionError(f"build accepted the wrong validation status: {status!r}")


def job_runner(job: str, name: str, path: Path) -> str:
    runner = re.search(r"^    runs-on: ([^\s]+)\s*$", job, flags=re.MULTILINE)
    if runner is None:
        raise AssertionError(f"job {name} has no literal runs-on label in {path}")
    return runner.group(1)


def assert_runner_boundary(
    jobs: dict[str, str], path: Path, expected_build_jobs: set[str]
) -> None:
    publish_job = jobs.get("publish-release")
    if publish_job is None:
        raise AssertionError(f"missing publish-release job in {path}")
    if job_runner(publish_job, "publish-release", path) != SIGNING_RUNNER_LABEL:
        raise AssertionError(
            f"publish-release must run on {SIGNING_RUNNER_LABEL} in {path}"
        )

    for name in expected_build_jobs:
        job = jobs.get(name)
        if job is None:
            raise AssertionError(f"missing build job {name} in {path}")
        if job_runner(job, name, path) != BUILD_RUNNER_LABEL:
            raise AssertionError(
                f"build job {name} must run on {BUILD_RUNNER_LABEL} in {path}"
            )

    for name, job in jobs.items():
        if (
            SECRET_REFERENCE.search(job)
            and job_runner(job, name, path) != SIGNING_RUNNER_LABEL
        ):
            raise AssertionError(
                f"secret-bearing job {name} must run on {SIGNING_RUNNER_LABEL} in {path}"
            )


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

    jobs = workflow_jobs(workflow, path)
    assert_runner_boundary(jobs, path, EXPECTED_BUILD_JOBS[path])
    publish_job = jobs["publish-release"]
    untrusted_jobs = "".join(
        job for name, job in jobs.items() if name != "publish-release"
    )
    job_header = publish_job.split("    steps:\n", maxsplit=1)[0]
    if SECRET_REFERENCE.search(untrusted_jobs):
        raise AssertionError(f"a build job references a repository secret in {path}")
    if "contents: write" in untrusted_jobs:
        raise AssertionError(
            f"a non-publication job can write repository contents in {path}"
        )
    if required_event_guard is not None and required_event_guard not in job_header:
        raise AssertionError(
            f"publish-release job is not restricted to trusted events in {path}"
        )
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


def assert_gio_checkout(job: str, name: str, job_name: str, *, historical: bool) -> None:
    output, repo = GIO_CHECKOUTS[name]
    prefix = "release-source/" if historical else ""
    checkout = step_block(job, f"Checkout patched {name}")
    required_checkout_fragments = {
        f"repository: joejulian/{repo}",
        f"path: {prefix}.ci-dependencies/{repo}",
        f"uses: actions/checkout@{CHECKOUT_NODE24_PIN}",
        "ref: main",
        "fetch-depth: 0",
        "persist-credentials: false",
    }
    fetch = step_block(job, f"Fetch patched {name if historical else 'Gio'} refs")
    required_fetch_fragments = {
        "set -euo pipefail",
        f"git -C .ci-dependencies/{repo} fetch --prune --no-tags origin",
        "+refs/heads/*:refs/remotes/origin/*",
    }
    if historical:
        guard = f"if: steps.gio-dependencies.outputs.{output} == 'true'"
        required_checkout_fragments.add(guard)
        required_fetch_fragments.update({guard, "working-directory: release-source"})
    if any(fragment not in checkout for fragment in required_checkout_fragments):
        raise AssertionError(f"{name} is not a pinned, credential-free checkout in {job_name}")
    if any(fragment not in fetch for fragment in required_fetch_fragments):
        raise AssertionError(f"{job_name} does not fetch the {name} dependency refs")
    if not (
        job.index(checkout) < job.index(fetch)
        < job.index(step_block(job, "Prepare pinned Gio source"))
    ):
        raise AssertionError(f"{name} must be fetched before source preparation in {job_name}")


def assert_historical_gio(workflow: str) -> None:
    job = workflow_jobs(workflow, REBUILD_WORKFLOW)["build-historical"]
    for name in GIO_CHECKOUTS:
        assert_gio_checkout(job, name, "build-historical", historical=True)
    plan = step_block(job, "Plan pinned Gio checkouts")
    prepare = step_block(job, "Prepare pinned Gio source")
    if "id: gio-dependencies" not in plan:
        raise AssertionError("historical dependency checkouts must use the trusted plan outputs")
    trusted_helper = "python3 ../release-tools/scripts/prepare_ci_gio.py --historical"
    for block, command in (
        (plan, f'{trusted_helper} --list-checkouts >> "${{GITHUB_OUTPUT}}"'),
        (prepare, trusted_helper),
    ):
        if "working-directory: release-source" not in block or command not in {
            line.strip() for line in block.splitlines()
        }:
            raise AssertionError("historical pinning must use trusted tooling on audited sources")
    ordered_steps = (
        "Validate dispatch and audited release tag",
        "Verify checked-out release source",
        "Generate pristine historical source SBOM",
        "Plan pinned Gio checkouts",
        "Checkout patched Gio",
        "Checkout patched gogio",
        "Prepare pinned Gio source",
        "Test audited source",
        "Build unsigned APK with trusted tooling",
    )
    positions = [job.index(step_block(job, name)) for name in ordered_steps]
    if positions != sorted(positions):
        raise AssertionError("historical pins must be prepared after verification and before builds")


def main() -> None:
    workflow = assert_secret_boundary(
        WORKFLOW,
        SECRET_STEPS,
        required_event_guard=PUBLISH_EVENT_GUARD,
    )
    rebuild_workflow = assert_secret_boundary(REBUILD_WORKFLOW, REBUILD_SECRET_STEPS)
    assert_historical_gio(rebuild_workflow)

    unsigned_apk_block = step_block(workflow, "Build unsigned APK")
    if SECRET_REFERENCE.search(unsigned_apk_block):
        raise AssertionError("unsigned APK build references a repository secret")

    secret_boundary_block = step_block(workflow, "Test CI secret boundaries")
    if "python3 -m unittest -v scripts/test_prepare_ci_gio.py" not in secret_boundary_block:
        raise AssertionError("CI does not test the credential-free Gio redirect")

    jobs = workflow_jobs(workflow, WORKFLOW)
    release_plan_job = jobs["release-plan"]
    required_release_plan_fragments = {
        "mode: ${{ steps.plan.outputs.mode }}",
        "ref: ${{ gitea.sha }}",
        "GITEA_REF: ${{ gitea.ref }}",
        "GITEA_REF_NAME: ${{ gitea.ref_name }}",
        'plan="$(hack/release-plan.sh)"',
        "${GITHUB_OUTPUT}",
    }
    if any(
        fragment not in release_plan_job
        for fragment in required_release_plan_fragments
    ):
        raise AssertionError("release-plan job does not publish the guarded plan mode")

    lint_job = jobs["lint-test"]
    if "needs: release-plan" not in lint_job:
        raise AssertionError("lint-test does not wait for release-plan")
    if GENERATED_TAG_SKIP_GUARD not in lint_job:
        raise AssertionError("lint-test does not skip CI-generated tag runs")
    assert_required_validation(lint_job, jobs["build"])

    for job_name in ("lint-test", "build"):
        job = jobs[job_name]
        for name in GIO_CHECKOUTS:
            assert_gio_checkout(job, name, job_name, historical=False)

        source = step_block(job, "Prepare pinned Gio source")
        required_source_fragments = {
            "set -euo pipefail",
            "scripts/prepare_ci_gio.py",
        }
        if any(fragment not in source for fragment in required_source_fragments):
            raise AssertionError(f"{job_name} does not prepare the pinned Gio source")

    publish_job = jobs["publish-release"]
    publish_header = publish_job.split("    steps:\n", maxsplit=1)[0]
    if not re.search(
        r"^    needs:\n      - build\n      - release-plan\n",
        publish_header,
        flags=re.MULTILINE,
    ):
        raise AssertionError("publish-release does not depend on the release plan")

    for path, expected_setup_go_steps, expected_checkout_steps, bundled_node in (
        (WORKFLOW, 2, 8, 26),
        (REBUILD_WORKFLOW, 1, 5, 24),
    ):
        contents = path.read_text(encoding="utf-8")
        if contents.count(COSIGN_INSTALL_COMMAND) != 1:
            raise AssertionError(f"{path} does not use the pinned Cosign installer")
        if "sigstore/cosign-installer@" in contents:
            raise AssertionError(f"{path} still uses the non-retrying Cosign action")
        setup_go_steps = re.findall(
            r"uses: actions/setup-go@[0-9a-f]{40}.*?(?=\n      - name:|\Z)",
            contents,
            flags=re.DOTALL,
        )
        if len(setup_go_steps) != expected_setup_go_steps:
            raise AssertionError(f"unexpected setup-go step count in {path}")
        if any("cache: false" not in step for step in setup_go_steps):
            raise AssertionError(f"setup-go cache is enabled in {path}")
        toolchain_file = "go.mod" if path == WORKFLOW else "release-tools/go.mod"
        for step in setup_go_steps:
            version_files = re.findall(r"^\s+go-version-file: (\S+)\s*$", step, re.MULTILINE)
            if version_files != [toolchain_file] or re.search(r"^\s+go-version:", step, re.MULTILINE):
                raise AssertionError(f"setup-go must read its version from {toolchain_file} in {path}")
        if (
            contents.count(f"uses: actions/setup-go@{SETUP_GO_NODE24_PIN}")
            != expected_setup_go_steps
        ):
            raise AssertionError(
                f"setup-go is not pinned to the Node 24-compatible release in {path}"
            )

        if "uses: actions/setup-node@" in contents:
            raise AssertionError(
                f"setup-node must not fetch a second Node runtime in {path}"
            )
        bundled_node_steps = re.findall(
            rf"      - name: Verify bundled Node {bundled_node}\n.*?(?=\n      - name:|\Z)",
            contents,
            flags=re.DOTALL,
        )
        if len(bundled_node_steps) != expected_setup_go_steps:
            raise AssertionError(
                f"unexpected bundled Node verification step count in {path}"
            )
        required_node_checks = {
            "set -euo pipefail",
            'node_version="$(node --version)"',
            f'[[ ! "${{node_version}}" =~ ^v{bundled_node}\\. ]]',
            "npm --version",
        }
        if any(
            any(check not in step for check in required_node_checks)
            for step in bundled_node_steps
        ):
            raise AssertionError(
                f"bundled Node {bundled_node} runtime is not strictly verified in {path}"
            )

        if (
            contents.count(f"uses: actions/checkout@{CHECKOUT_NODE24_PIN}")
            != expected_checkout_steps
        ):
            raise AssertionError(
                f"checkout is not pinned to the Node 24-compatible release in {path}"
            )

    installer = Path("scripts/install_cosign.sh").read_text(encoding="utf-8")
    required_cosign_pins = {
        "cosign_version='v2.6.6'",
        "cosign_linux_amd64_sha256='5fa3aa8eb78b8bdb29f129ee080a7581b411fa2240e270174f8b0ce18ef78905'",
        "cosign_linux_arm64_sha256='542d347f063b024a68bdf6f84927f5093b9684c843021a04b0ecdf2fef9e39d7'",
        "--retry-all-errors",
        "--retry 5",
    }
    if any(fragment not in installer for fragment in required_cosign_pins):
        raise AssertionError("Cosign installer is not pinned with resilient downloads")


if __name__ == "__main__":
    main()
