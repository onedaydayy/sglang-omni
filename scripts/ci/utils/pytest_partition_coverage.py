# SPDX-License-Identifier: Apache-2.0
"""Record the tests one pytest run selects and their outcomes for partition_coverage."""

from __future__ import annotations

import json
import os
import subprocess
from pathlib import Path

import pytest

if __package__:
    from scripts.ci.utils.partition_coverage import (
        MANIFEST_FORMAT_VERSION,
        CollectionRecord,
        CoverageManifest,
        TestOutcome,
    )
else:
    from partition_coverage import (
        MANIFEST_FORMAT_VERSION,
        CollectionRecord,
        CoverageManifest,
        TestOutcome,
    )

# note (onedaydayy): pytest_partition re-runs pytest with this variable set to probe an empty shard; that probe must not write a report.
PROBE_ENVIRONMENT_VARIABLE = "SGLANG_PYTEST_PARTITION_PROBE"


class CoverageRecorder:
    """Write the selection when collection ends and again with the outcomes at session end."""

    def __init__(self, manifest_path: Path, manifest: CoverageManifest) -> None:
        self.manifest_path = manifest_path
        self.manifest = manifest

    def write_manifest(self) -> None:
        temporary_path = self.manifest_path.with_suffix(".json.partial")
        temporary_path.write_text(json.dumps(self.manifest), encoding="utf-8")
        os.replace(temporary_path, self.manifest_path)

    def pytest_collectreport(self, report: pytest.CollectReport) -> None:
        if report.failed or report.skipped:
            self.manifest["collection_records"].append(
                CollectionRecord(
                    nodeid=report.nodeid,
                    outcome="failed" if report.failed else "skipped",
                )
            )
        else:
            pass

    @pytest.hookimpl(trylast=True)
    def pytest_collection_finish(self, session: pytest.Session) -> None:
        self.manifest["selected_node_ids"] = [item.nodeid for item in session.items]
        self.write_manifest()

    def pytest_runtest_logreport(self, report: pytest.TestReport) -> None:
        if report.outcome not in ("passed", "failed", "skipped"):
            return None
        else:
            expected_failure = hasattr(report, "wasxfail")
        outcome: TestOutcome
        if report.when == "teardown":
            if not report.failed:
                return None
            else:
                outcome = "error"
        elif report.when == "setup" and report.passed:
            return None
        elif report.when == "setup" and report.failed:
            outcome = "error"
        elif report.failed:
            outcome = "failed"
        elif report.skipped:
            outcome = "xfailed" if expected_failure else "skipped"
        else:
            outcome = "xpassed" if expected_failure else "passed"
        self.manifest["outcome_by_node_id"][report.nodeid] = outcome

    @pytest.hookimpl(trylast=True)
    def pytest_sessionfinish(self, session: pytest.Session) -> None:
        self.manifest["finished"] = True
        self.manifest["exit_status"] = int(session.exitstatus)
        self.write_manifest()


def pytest_addoption(parser: pytest.Parser) -> None:
    parser.addoption(
        "--partition-coverage-dir",
        type=Path,
        default=None,
        help="Write the selected tests and their outcomes to attempt-N.json in this directory.",
    )


def pytest_configure(config: pytest.Config) -> None:
    manifest_directory: Path | None = config.getoption("--partition-coverage-dir")
    if manifest_directory is None or os.environ.get(PROBE_ENVIRONMENT_VARIABLE) == "1":
        return None
    elif "workerinput" in vars(config) or config.getoption(
        "numprocesses", default=None
    ) not in (None, 0):
        raise pytest.UsageError(
            "--partition-coverage-dir is not supported with pytest-xdist."
        )
    else:
        manifest_directory.mkdir(parents=True, exist_ok=True)
    pytest_attempt = 1 + len(list(manifest_directory.glob("attempt-*.json")))
    partition_id: int | None = config.getoption("--auto-partition-id", default=None)
    completed_git = subprocess.run(
        ["git", "-c", "safe.directory=*", "rev-parse", "HEAD"],
        cwd=config.rootpath,
        capture_output=True,
        text=True,
        check=False,
    )
    config.pluginmanager.register(
        CoverageRecorder(
            manifest_path=manifest_directory / f"attempt-{pytest_attempt}.json",
            manifest=CoverageManifest(
                format_version=MANIFEST_FORMAT_VERSION,
                role="reference" if partition_id is None else "shard",
                partition_id=partition_id,
                partition_size=config.getoption("--auto-partition-size", default=None),
                commit=(
                    completed_git.stdout.strip()
                    if completed_git.returncode == 0
                    else ""
                ),
                run_attempt=int(os.environ.get("GITHUB_RUN_ATTEMPT", "1")),
                pytest_attempt=pytest_attempt,
                finished=False,
                exit_status=None,
                selected_node_ids=[],
                collection_records=[],
                outcome_by_node_id={},
            ),
        ),
        "partition-coverage-recorder",
    )
