#!/usr/bin/env python3
"""Independently audit E6 file accounting, format lengths, coverage and run statistics."""

import argparse
import csv
import hashlib
import json
import math
from pathlib import Path
import statistics
import tarfile


def read_json(path):
    return json.loads(path.read_text())


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("results", type=Path)
    parser.add_argument("--check-live", action="store_true",
                        help="also reconcile the current database files against the inventory")
    args = parser.parse_args()
    root = args.results.resolve()
    m = read_json(root/"manifest.json")
    assert m["status"] == "complete"
    repeats = m["repeats"]
    origin = Path(m["source_write_results"])
    assert digest(origin/"manifest.json") == m["source_manifest_sha256"]
    assert digest(origin/"checksums.sha256") == m["source_checksums_sha256"]
    with (root/"raw.csv").open() as file:
        raw = list(csv.DictReader(file))
    with (root/"summary.csv").open() as file:
        summary = list(csv.DictReader(file))
    assert len(raw) == m["completed_datasets"] == 9*repeats
    assert len(summary) == 9
    assert {r["run_id"] for r in raw} == set(m["selected_runs"])
    expected_configs = {("controlled", n, 128) for n in (10000, 100000, 1000000, 10000000)}
    expected_configs |= {("controlled", 1000000, v) for v in (32, 128, 512, 1024, 4096)}
    expected_configs.add(("default", 10000000, 128))
    groups, file_count = {}, 0
    for r in raw:
        n, v, k = (int(r[x]) for x in ("records", "value_size", "k"))
        saved = read_json(origin/"runs"/r["run_id"]/"write.json")
        verified = read_json(origin/"runs"/r["run_id"]/"verify.json")
        folder = root/"datasets"/r["run_id"]
        inv = read_json(folder/"inventory.json")
        files = inv["files"]
        assert len(files) == int(r["file_count"]) == 2*(n//k)+3
        assert inv["source_storage"] == saved["storage"]
        assert digest(origin/"runs"/r["run_id"]/"write.json") == r["source_write_sha256"]
        assert digest(origin/"runs"/r["run_id"]/"verify.json") == r["source_verify_sha256"]
        assert verified["status"] == "success" and verified["verified_records"] == n
        assert verified["root_hex"] == saved["root_hex"] == r["root_hex"]
        assert read_json(folder/"dataset.json")["State"] == saved["state"]
        assert digest(folder/"dataset.json") == r["dataset_metadata_sha256"]
        source_files = {f["name"]: f for f in saved["storage"]["files"]}
        for f in files:
            assert all(f[key] == source_files[f["name"]][key]
                       for key in ("name", "logical_bytes", "allocated_bytes"))
            assert f["allocated_bytes"] % 512 == 0
        assert {f["name"] for f in files} == set(source_files)
        if args.check_live:
            directory = Path(r["database_dir"])
            assert {p.name for p in directory.iterdir()} == set(source_files)
            for f in files:
                info = (directory/f["name"]).lstat()
                assert info.st_size == f["logical_bytes"]
                assert info.st_blocks*512 == f["allocated_bytes"]
                assert info.st_mtime_ns == f["mtime_ns"] and info.st_ctime_ns == f["ctime_ns"]
            assert digest(directory/"dataset.json") == r["dataset_metadata_sha256"]
        total = sum(f["logical_bytes"] for f in files)
        allocated = sum(f["allocated_bytes"] for f in files)
        assert total == int(r["total_bytes"]) == saved["storage"]["total_bytes"]
        assert allocated == int(r["allocated_bytes"]) == saved["storage"]["allocated_bytes"]
        for category in ("vlog", "index", "metadata"):
            a = sum(f["logical_bytes"] for f in files if f["category"] == category)
            b = sum(f["allocated_bytes"] for f in files if f["category"] == category)
            assert a == int(r[category+"_bytes"])
            assert b == int(r["allocated_"+category+"_bytes"])
        assert total == sum(int(r[x+"_bytes"]) for x in ("vlog", "index", "metadata"))
        assert allocated == sum(int(r["allocated_"+x+"_bytes"]) for x in ("vlog", "index", "metadata"))
        frozen = n//k*k
        assert int(r["frozen_records"]) == frozen
        assert int(r["active_records"]) == n-frozen == saved["state"]["ActiveState"]["RecordCount"]
        assert int(r["index_bytes"]) == (n//k)*(int(r["component_arena_bytes"])+4096)
        assert int(r["vlog_bytes"]) == n*(20+v)+8*(n//k+1)
        assert int(r["logical_data_bytes"]) == n*(16+v)
        for field, value in {
            "bytes_per_record": total/n, "storage_amplification": total/(n*(16+v)),
            "allocated_storage_amplification": allocated/(n*(16+v)),
            "index_bytes_per_record": int(r["index_bytes"])/n,
            "index_coverage": frozen/n, "index_share": int(r["index_bytes"])/total,
            "reopen_ms": verified["open_ns"]/1e6,
            "write_peak_rss_mib": saved["resources_at_checkpoint"]["process_peak_rss_kib"]/1024,
        }.items():
            assert math.isclose(float(r[field]), value, rel_tol=1e-12, abs_tol=1e-12), field
        if frozen:
            assert math.isclose(float(r["index_bytes_per_frozen_record"]),
                                int(r["index_bytes"])/frozen, rel_tol=1e-12)
        else:
            assert r["index_bytes_per_frozen_record"] == ""
            assert int(r["index_bytes"]) == 0
        if r["profile"] == "controlled" and frozen:
            assert float(r["index_bytes_per_frozen_record"]) == 132.25
        key = r["profile"], n, v
        groups.setdefault(key, []).append(r)
        file_count += len(files)
    assert set(groups) == expected_configs
    t = {3: 4.302652729696142, 5: 2.7764451051977987}[repeats]
    for s in summary:
        key = s["profile"], int(s["records"]), int(s["value_size"])
        runs = groups[key]
        assert len(runs) == int(s["runs"]) == repeats
        assert {int(r["seed"]) for r in runs} == set((17, 29, 43, 71, 101)[:repeats])
        for field in (name[:-5] for name in s if name.endswith("_mean")):
            values = [r[field] for r in runs]
            if all(value == "" for value in values):
                assert s[field+"_mean"] == s[field+"_ci95_half"] == ""
                continue
            values = [float(value) for value in values]
            mean = statistics.mean(values)
            half = t*statistics.stdev(values)/math.sqrt(repeats)
            assert math.isclose(float(s[field+"_mean"]), mean, rel_tol=1e-12, abs_tol=1e-12)
            assert math.isclose(float(s[field+"_ci95_half"]), half, rel_tol=1e-12, abs_tol=1e-12)
    with tarfile.open(root/"collection-source.tar.gz", "r:gz") as archive:
        for path, expected in m["analysis_source_sha256"].items():
            assert hashlib.sha256(archive.extractfile(path).read()).hexdigest() == expected
    audit = dict(
        status="passed", configurations=len(summary), independent_build_datasets=len(raw),
        files_checked=file_count, repeats=repeats, confidence_interval_df=repeats-1,
        live_files_checked=file_count if args.check_live else 0,
        checks=["sealed original inputs", "exact archived and SSD file inventories",
                "logical and allocated byte sums by category", "historical record/index format lengths",
                "trusted source roots and original full oracle verification",
                "frozen/active counts and index coverage", "amplification denominators",
                "N/A index bytes per frozen record when frozen=0",
                "historical reopen/RSS provenance", "three/five fixed seeds and run-level t intervals",
                "analysis source fingerprints"])
    (root/"audit.json").write_text(json.dumps(audit, indent=2)+"\n")
    print(json.dumps(audit))


if __name__ == "__main__":
    main()
