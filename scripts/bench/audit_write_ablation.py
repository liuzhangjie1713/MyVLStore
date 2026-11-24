#!/usr/bin/env python3
"""Independently audit saved write ablations without reopening deleted databases."""
import argparse
import csv
import hashlib
import json
import math
from pathlib import Path
import statistics
import struct
import tarfile


def close(actual, expected):
    assert math.isclose(float(actual), float(expected), rel_tol=1e-10, abs_tol=1e-7), (actual, expected)


def audit(directory):
    manifest = json.loads((directory / "manifest.json").read_text())
    assert manifest["status"] == "complete"
    with (directory / "raw.csv").open() as source:
        rows = list(csv.DictReader(source))
    assert len(rows) == manifest["completed_runs"] == manifest["planned_runs"]
    expected = {(seed, n, b, v, variant) for seed in manifest["seeds"] for n, b, v in manifest["configs"]
                for variant in ("before", "after")}
    actual = {(int(r["seed"]), int(r["records"]), int(r["batch"]), int(r["value_size"]), r["variant"]) for r in rows}
    assert len(actual) == len(rows) and actual == expected
    with tarfile.open(directory / "source.tar.gz") as archive:
        for name, digest in manifest["source_sha256"].items():
            assert hashlib.sha256(archive.extractfile(name).read()).hexdigest() == digest
    if "before_source_archive_sha256" in manifest:
        assert hashlib.sha256((directory / "before-source.tar.gz").read_bytes()).hexdigest() == manifest["before_source_archive_sha256"]
    for variant, digest in manifest["binary_sha256"].items():
        assert hashlib.sha256(Path(manifest["binaries"][variant]).read_bytes()).hexdigest() == digest
    content, roots, main_roots, verified = {}, {}, {}, 0
    versions = manifest.get("bmb_versions", {"before": 2, "after": 2})
    for row in rows:
        run = directory / "runs" / row["run_id"]
        result, check = [json.loads((run / name).read_text()) for name in ("write.json", "verify.json")]
        n, b, v, seed = [int(row[k]) for k in ("records", "batch", "value_size", "seed")]
        assert result["status"] == check["status"] == "success"
        assert result["accepted_records"] == result["state"]["TotalRecords"] == check["verified_records"] == n
        assert result["state"]["Algorithm"] == 1 and result["state"]["MaxCompRecords"] == 32768
        version = result["state"]["ActiveState"]["Version"]
        assert version == versions[row["variant"]] == int(row.get("bmb_version", 2))
        assert result["root_hex"] == check["root_hex"] == row["root_hex"]
        assert result["configuration"]["no_sync"] is False
        assert result["configuration"]["sync_writes"] == manifest["sync_writes"]
        assert result["configuration"]["gomaxprocs"] == manifest["gomaxprocs"]
        close(row["records_per_second"], n * 1e9 / result["timing"]["build_ns"])
        close(row["allocated_bytes_per_record"], result["go_memory"]["total_allocated_bytes"] / n)
        flags = manifest["flags"][row["variant"]]
        mask = sum({{"parallel": 1, "overlap": 2, "reuse": 4, "auth": 8}[name] for name in flags.split(",") if name != "none"})
        if "write_optimizations" in result["configuration"]:
            assert result["configuration"]["write_optimizations"] == mask
        else:
            assert row["variant"] == "before" and mask == 0
            assert result["configuration"]["value_hash_workers"] == 1
        identity = n, v, seed
        assert check["content_sha256"] == row["content_sha256"]
        assert content.setdefault(identity, check["content_sha256"]) == check["content_sha256"]
        assert roots.setdefault((*identity, version), result["root_hex"]) == result["root_hex"]
        if versions["before"] != versions["after"]:
            component_roots = check["component_main_roots"]
            assert len(component_roots) == n // 32768 + 1
            assert main_roots.setdefault(identity, component_roots) == component_roots
        stats, storage = result["after_stats"], result["storage"]
        frozen = n // 32768
        assert storage["vlog_bytes"] == n * (20 + v) + 8 * (frozen + 1) + 64 * stats["BatchFragments"]
        assert storage["index_bytes"] == frozen * (stats["ComponentMemory"]["ArenaSize"] + 4096)
        samples = [item[0] for item in struct.iter_unpack("<Q", (run / "write.json.latencies.u64le").read_bytes())]
        latency = result["batch_latency_ns"]
        assert len(samples) == latency["count"] == (n + b - 1) // b
        ordered = sorted(samples)
        assert min(samples) == latency["min"] and max(samples) == latency["max"]
        close(latency["mean"], statistics.mean(samples))
        for name, q in (("p50", .5), ("p95", .95), ("p99", .99)):
            assert ordered[math.ceil(len(ordered) * q) - 1] == latency[name]
        assert latency["p99_reliable"] == (len(samples) >= 10000)
        verified += n
    with (directory / "summary.csv").open() as source:
        summaries = list(csv.DictReader(source))
    assert len(summaries) == len(manifest["configs"])
    for summary in summaries:
        key = tuple(int(summary[k]) for k in ("records", "batch", "value_size"))
        groups = {variant: {int(r["seed"]): float(r["records_per_second"]) for r in rows if
                  tuple(int(r[k]) for k in ("records", "batch", "value_size")) == key and r["variant"] == variant}
                  for variant in ("before", "after")}
        ratios = [groups["after"][s] / groups["before"][s] for s in manifest["seeds"]]
        close(summary["before_rps"], statistics.mean(groups["before"].values()))
        close(summary["after_rps"], statistics.mean(groups["after"].values()))
        close(summary["gain_pct"], (statistics.mean(ratios) - 1) * 100)
        if len(ratios) == 5:
            close(summary["gain_ci95_half_pct"], 2.7764451051977987 * statistics.stdev(ratios) / math.sqrt(5) * 100)
        else:
            assert not summary["gain_ci95_half_pct"]
    assert verified == manifest["verified_records"]
    result = dict(status="passed", runs=len(rows), configurations=len(summaries), verified_records=verified,
                  checks=["source archive and binary fingerprints", "complete paired matrix", "SHA-256 and scheduler configuration",
                          "independent verifier roots and content", "all latency samples and quantiles", "format lengths",
                          "throughput and allocation arithmetic", "paired throughput ratio confidence intervals"])
    (directory / "audit.json").write_text(json.dumps(result, indent=2) + "\n")
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directories", nargs="+", type=Path)
    args = parser.parse_args()
    content, roots = {}, {}
    for directory in args.directories:
        print(json.dumps(dict(directory=str(directory), **audit(directory.resolve()))))
        with (directory / "raw.csv").open() as source:
            for row in csv.DictReader(source):
                key = tuple(int(row[k]) for k in ("records", "value_size", "seed"))
                version = int(row.get("bmb_version", 2))
                assert content.setdefault(key, row["content_sha256"]) == row["content_sha256"], "cross-stage content mismatch"
                assert roots.setdefault((*key, version), row["root_hex"]) == row["root_hex"], "cross-stage root mismatch"
    print(json.dumps(dict(cross_stage_root_content="passed", unique_inputs=len(content))))


if __name__ == "__main__":
    main()
