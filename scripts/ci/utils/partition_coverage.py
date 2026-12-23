# SPDX-License-Identifier: Apache-2.0
"""Check that CPU partitions run every test of an unpartitioned collection exactly once."""

from __future__ import annotations

import argparse
import json
import os
import sys
from collections import Counter
from collections.abc import Sequence
from dataclasses import dataclass, field
from pathlib import Path
from typing import Literal, TypedDict

MANIFEST_FORMAT_VERSION = 1
LISTED_NODE_ID_LIMIT = 50

ManifestRole = Literal["reference", "shard"]
TestOutcome = Literal["passed", "failed", "error", "skipped", "xfailed", "xpassed"]


class CollectionRecord(TypedDict):
    nodeid: str
    outcome: Literal["skipped", "failed"]


class CoverageManifest(TypedDict):
    format_version: int
    role: ManifestRole
    partition_id: int | None
    partition_size: int | None
    commit: str
    run_attempt: int
    pytest_attempt: int
    finished: bool
    exit_status: int | None
    selected_node_ids: list[str]
    collection_records: list[CollectionRecord]
    outcome_by_node_id: dict[str, TestOutcome]


@dataclass(frozen=True, kw_only=True)
class LoadedManifest:
    path: Path
    manifest: CoverageManifest


@dataclass(kw_only=True)
class CoverageReport:
    errors: list[str] = field(default_factory=list)
    summary_lines: list[str] = field(default_factory=list)


def load_manifests(manifest_directory: Path) -> tuple[list[LoadedManifest], list[str]]:
    loaded: list[LoadedManifest] = []
    errors: list[str] = []
    for manifest_path in sorted(manifest_directory.rglob("*.json")):
        try:
            manifest: CoverageManifest = json.loads(
                manifest_path.read_text(encoding="utf-8")
            )
        except (OSError, json.JSONDecodeError) as error:
            errors.append(f"{manifest_path}: unreadable coverage manifest ({error}).")
            continue
        if manifest.get("format_version") != MANIFEST_FORMAT_VERSION:
            errors.append(
                f"{manifest_path}: unsupported coverage manifest format {manifest.get('format_version')!r}."
            )
        else:
            loaded.append(LoadedManifest(path=manifest_path, manifest=manifest))
    return loaded, errors


def latest_attempt(candidates: Sequence[LoadedManifest]) -> LoadedManifest:
    return max(
        candidates,
        key=lambda candidate: (
            candidate.manifest["run_attempt"],
            candidate.manifest["pytest_attempt"],
        ),
    )


def format_node_ids(label: str, node_ids: Counter[str]) -> str:
    listed = sorted(node_ids.elements())
    shown = ", ".join(listed[:LISTED_NODE_ID_LIMIT])
    hidden_count = len(listed) - LISTED_NODE_ID_LIMIT
    suffix = f", and {hidden_count} more" if hidden_count > 0 else ""
    return f"{len(listed)} {label}: {shown}{suffix}."


def verify_coverage(loaded: Sequence[LoadedManifest]) -> CoverageReport:
    """Compare the shards' selections with the reference collection of the same commit."""
    report = CoverageReport()
    references = [
        candidate for candidate in loaded if candidate.manifest["role"] == "reference"
    ]
    shards_by_partition_id: dict[int, list[LoadedManifest]] = {}
    for candidate in loaded:
        partition_id = candidate.manifest["partition_id"]
        if candidate.manifest["role"] == "shard" and partition_id is not None:
            shards_by_partition_id.setdefault(partition_id, []).append(candidate)
        else:
            pass
    if not references:
        report.errors.append("The unpartitioned reference collection left no report.")
        return report
    else:
        reference = latest_attempt(references).manifest
    if not reference["finished"]:
        report.errors.append(
            "The unpartitioned reference collection did not finish, so its test list is incomplete."
        )
        return report
    else:
        pass
    partition_sizes = {
        candidate.manifest["partition_size"]
        for candidates in shards_by_partition_id.values()
        for candidate in candidates
    }
    if len(partition_sizes) != 1:
        report.errors.append(
            f"Shard reports disagree on the partition count or none exist: {sorted(map(str, partition_sizes))}."
        )
        return report
    else:
        partition_size = partition_sizes.pop() or 0
    missing_partition_ids = sorted(
        set(range(partition_size)) - set(shards_by_partition_id)
    )
    if missing_partition_ids:
        report.errors.append(
            f"No report from shard(s) {missing_partition_ids} of {partition_size}."
        )
    else:
        pass
    final_shards: dict[int, CoverageManifest] = {}
    for partition_id, candidates in sorted(shards_by_partition_id.items()):
        shard = latest_attempt(candidates).manifest
        final_shards[partition_id] = shard
        same_run_attempts = [
            candidate.manifest
            for candidate in candidates
            if candidate.manifest["run_attempt"] == shard["run_attempt"]
        ]
        if any(
            attempt["selected_node_ids"] != shard["selected_node_ids"]
            for attempt in same_run_attempts
        ):
            report.errors.append(
                f"Shard {partition_id} selected different tests on different pytest attempts."
            )
        else:
            pass
        if not shard["finished"]:
            report.errors.append(
                f"Shard {partition_id} stopped before pytest finished, so its report is incomplete."
            )
        elif shard["exit_status"] == 0:
            unreported = Counter(
                node_id
                for node_id in shard["selected_node_ids"]
                if node_id not in shard["outcome_by_node_id"]
            )
            if unreported:
                report.errors.append(
                    f"Shard {partition_id} exited 0 without running "
                    + format_node_ids("selected test(s)", unreported)
                )
            else:
                pass
        else:
            pass
    commits = {
        reference["commit"],
        *(shard["commit"] for shard in final_shards.values()),
    }
    if len(commits) != 1:
        report.errors.append(f"Reports come from different commits: {sorted(commits)}.")
    else:
        pass
    expected = Counter(reference["selected_node_ids"])
    owners_by_node_id: dict[str, list[int]] = {}
    for partition_id, shard in final_shards.items():
        for node_id in shard["selected_node_ids"]:
            owners_by_node_id.setdefault(node_id, []).append(partition_id)
    actual = Counter(
        {node_id: len(owners) for node_id, owners in owners_by_node_id.items()}
    )
    missing = expected - actual
    surplus = actual - expected
    duplicated = Counter(
        {node_id: count for node_id, count in surplus.items() if node_id in expected}
    )
    unexpected = Counter(
        {
            node_id: count
            for node_id, count in surplus.items()
            if node_id not in expected
        }
    )
    if missing:
        report.errors.append(
            "Unpartitioned pytest selects tests that no shard ran: "
            + format_node_ids("missing test(s)", missing)
        )
    else:
        pass
    if duplicated:
        report.errors.append(
            "More than one shard ran the same test: "
            + format_node_ids("duplicated test(s)", duplicated)
        )
    else:
        pass
    if unexpected:
        report.errors.append(
            "Shards ran tests that unpartitioned pytest does not select: "
            + format_node_ids("unexpected test(s)", unexpected)
        )
    else:
        pass
    # note (onedaydayy): a module that skips itself at import yields no test, and several shards may import one module, so these records only need to appear somewhere.
    expected_records = {
        (record["nodeid"], record["outcome"])
        for record in reference["collection_records"]
    }
    actual_records = {
        (record["nodeid"], record["outcome"])
        for shard in final_shards.values()
        for record in shard["collection_records"]
    }
    missing_records = expected_records - actual_records
    unexpected_records = actual_records - expected_records
    if missing_records:
        report.errors.append(
            "No shard reproduced these collection results of unpartitioned pytest: "
            + format_node_ids(
                "record(s)",
                Counter(
                    f"{node_id} ({outcome})" for node_id, outcome in missing_records
                ),
            )
        )
    else:
        pass
    if unexpected_records:
        report.errors.append(
            "Shards reported collection results that unpartitioned pytest does not: "
            + format_node_ids(
                "record(s)",
                Counter(
                    f"{node_id} ({outcome})" for node_id, outcome in unexpected_records
                ),
            )
        )
    else:
        pass
    outcome_names: tuple[TestOutcome, ...] = (
        "passed",
        "failed",
        "error",
        "skipped",
        "xfailed",
        "xpassed",
    )
    report.summary_lines.extend(
        [
            "| Shard | Attempt | Exit | Selected | "
            + " | ".join(name.capitalize() for name in outcome_names)
            + " | Not run |",
            "| --- | ---: | ---: | ---: | "
            + " | ".join("---:" for _ in outcome_names)
            + " | ---: |",
        ]
    )
    for partition_id, shard in final_shards.items():
        outcome_counts = Counter(shard["outcome_by_node_id"].values())
        not_run_count = sum(
            1
            for node_id in shard["selected_node_ids"]
            if node_id not in shard["outcome_by_node_id"]
        )
        report.summary_lines.append(
            f"| {partition_id} | {shard['run_attempt']}.{shard['pytest_attempt']} | {shard['exit_status']} | "
            f"{len(shard['selected_node_ids'])} | "
            + " | ".join(str(outcome_counts[name]) for name in outcome_names)
            + f" | {not_run_count} |"
        )
    report.summary_lines.append("")
    report.summary_lines.append(
        f"Unpartitioned collection selects {sum(expected.values())} tests and records "
        f"{len(expected_records)} module-level skips or collection errors; the shards select "
        f"{sum(actual.values())} tests."
    )
    return report


def main(argv: Sequence[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "manifest_directory",
        type=Path,
        help="Directory holding the reference and shard manifests, searched recursively.",
    )
    arguments = parser.parse_args(argv)
    loaded, load_errors = load_manifests(arguments.manifest_directory)
    report = verify_coverage(loaded)
    errors = [*load_errors, *report.errors]
    title = "CPU partition coverage: " + (
        "FAILED" if errors else "every selected test ran exactly once"
    )
    summary = "\n".join(
        [
            f"### {title}",
            "",
            *(f"- {error}" for error in errors),
            "",
            *report.summary_lines,
        ]
    )
    print(summary)
    for error in errors:
        print(f"::error title=CPU partition coverage::{error}")
    step_summary_path = os.environ.get("GITHUB_STEP_SUMMARY")
    if step_summary_path:
        with open(step_summary_path, "a", encoding="utf-8") as step_summary:
            step_summary.write(summary + "\n")
    else:
        pass
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main())
