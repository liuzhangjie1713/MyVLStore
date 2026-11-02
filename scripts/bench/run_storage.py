#!/usr/bin/env python3
"""E6: reconcile sealed write results with saved SSD files, without opening the engine."""

import argparse
import csv
import datetime
import hashlib
import json
import math
import os
from pathlib import Path
import stat
import statistics
import tarfile

import run_write as common

T95 = {3: 4.302652729696142, 5: 2.7764451051977987}
METRICS = (
    "total_bytes", "allocated_bytes", "vlog_bytes", "index_bytes", "metadata_bytes",
    "allocated_vlog_bytes", "allocated_index_bytes", "allocated_metadata_bytes",
    "logical_data_bytes", "bytes_per_record", "storage_amplification",
    "allocated_storage_amplification", "index_bytes_per_record",
    "index_bytes_per_frozen_record", "index_coverage", "index_share",
    "frozen_records", "active_records", "file_count", "reopen_ms", "write_peak_rss_mib",
)


def sha256(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def verify_seal(root):
    entries = {}
    for line in (root/"checksums.sha256").read_text().splitlines():
        digest, name = line.split("  ", 1)
        path = (root/name).resolve()
        if not path.is_relative_to(root) or sha256(path) != digest:
            raise RuntimeError("invalid original artifact checksum: "+name)
        entries[name] = digest
    return entries


def inventory(directory):
    files = []
    for path in sorted(directory.iterdir()):
        info = path.lstat()
        if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1:
            raise RuntimeError("unexpected nonregular or linked file: "+str(path))
        if path.suffix == ".vlog":
            category = "vlog"
        elif path.suffix == ".idx":
            category = "index"
        elif path.name in ("dataset.json", "LOCK"):
            category = "metadata"
        else:
            raise RuntimeError("unexpected dataset file: "+str(path))
        files.append(dict(name=path.name, category=category, logical_bytes=info.st_size,
                          allocated_bytes=info.st_blocks*512, mtime_ns=info.st_mtime_ns,
                          ctime_ns=info.st_ctime_ns, device=info.st_dev, inode=info.st_ino))
    return files


def collect(source, origin, output):
    run_id = source["run_id"]
    write_path = origin/"runs"/run_id/"write.json"
    verify_path = origin/"runs"/run_id/"verify.json"
    saved, verified = (json.loads(p.read_text()) for p in (write_path, verify_path))
    n, v, k = (int(source["records"]), int(source["value_size"]), saved["state"]["MaxCompRecords"])
    c, active = divmod(n, k)
    frozen = c*k
    directory = Path(saved["options"]["Directory"])
    if output.is_relative_to(directory.resolve()):
        raise RuntimeError("analysis output must be outside database")
    if saved["status"] != "success" or verified["status"] != "success":
        raise RuntimeError("unverified source dataset: "+run_id)
    if verified["verified_records"] != n or verified["root_hex"] != saved["root_hex"]:
        raise RuntimeError("source oracle verification mismatch: "+run_id)
    if saved["state"]["TotalRecords"] != n or saved["state"]["ActiveState"]["RecordCount"] != active:
        raise RuntimeError("source record count mismatch: "+run_id)
    if int(source["seed"]) != saved["options"]["Seed"] or int(source["batch"]) != 100:
        raise RuntimeError("source selection mismatch: "+run_id)
    files = inventory(directory)
    old = {f["name"]: f for f in saved["storage"]["files"]}
    observed = {f["name"]: {key: f[key] for key in ("name", "logical_bytes", "allocated_bytes")}
                for f in files}
    if observed != old:
        raise RuntimeError("SSD inventory changed since build: "+run_id)
    metadata_data = (directory/"dataset.json").read_bytes()
    metadata = json.loads(metadata_data)
    if metadata["State"] != saved["state"] or metadata["IndexKind"] != "mmr":
        raise RuntimeError("saved checkpoint mismatch: "+run_id)
    if metadata["ActiveLogEnd"] != 8+active*(20+v):
        raise RuntimeError("saved tail boundary mismatch: "+run_id)
    arena = saved["after_stats"]["ComponentMemory"]["ArenaSize"]
    expected_names = {"dataset.json", "LOCK"}
    expected_names.update(f"{i:06d}.idx" for i in range(1, c+1))
    expected_names.update(f"{i:06d}.vlog" for i in range(1, c+2))
    if set(old) != expected_names:
        raise RuntimeError("unexpected frozen/active files: "+run_id)
    for i in range(1, c+1):
        if old[f"{i:06d}.idx"]["logical_bytes"] != arena+4096:
            raise RuntimeError("index format length mismatch: "+run_id)
        if old[f"{i:06d}.vlog"]["logical_bytes"] != 8+k*(20+v):
            raise RuntimeError("frozen record length mismatch: "+run_id)
    if old[f"{c+1:06d}.vlog"]["logical_bytes"] != 8+active*(20+v):
        raise RuntimeError("active record length mismatch: "+run_id)
    if inventory(directory) != files or (directory/"dataset.json").read_bytes() != metadata_data:
        raise RuntimeError("dataset changed while taking inventory: "+run_id)
    category = lambda name, field: sum(f[field] for f in files if f["category"] == name)
    total = sum(f["logical_bytes"] for f in files)
    allocated = sum(f["allocated_bytes"] for f in files)
    logical = n*(16+v)
    idx = category("index", "logical_bytes")
    vlog = category("vlog", "logical_bytes")
    if total != saved["storage"]["total_bytes"] or allocated != saved["storage"]["allocated_bytes"]:
        raise RuntimeError("storage total mismatch: "+run_id)
    if idx != c*(arena+4096) or vlog != n*(20+v)+8*(c+1):
        raise RuntimeError("historical format total mismatch: "+run_id)
    groups = []
    if source["profile"] == "controlled" and v == 128:
        groups.append("scale")
    if source["profile"] == "controlled" and n == 1000000:
        groups.append("value")
    if source["profile"] == "default":
        groups.append("default")
    row = dict(
        run_id=run_id, repeat=int(source["repeat"]), seed=int(source["seed"]),
        profile=source["profile"], records=n, batch=100, value_size=v, k=k, groups=",".join(groups),
        frozen_components=c, frozen_records=frozen, active_records=active, file_count=len(files),
        total_bytes=total, allocated_bytes=allocated, logical_data_bytes=logical,
        body_bytes=n*v, vlog_bytes=vlog, index_bytes=idx,
        metadata_bytes=category("metadata", "logical_bytes"),
        allocated_vlog_bytes=category("vlog", "allocated_bytes"),
        allocated_index_bytes=category("index", "allocated_bytes"),
        allocated_metadata_bytes=category("metadata", "allocated_bytes"),
        bytes_per_record=total/n, storage_amplification=total/logical,
        allocated_storage_amplification=allocated/logical, index_bytes_per_record=idx/n,
        index_bytes_per_frozen_record=idx/frozen if frozen else None,
        index_coverage=frozen/n, index_share=idx/total,
        reopen_ms=verified["open_ns"]/1e6,
        write_peak_rss_mib=saved["resources_at_checkpoint"]["process_peak_rss_kib"]/1024,
        root_hex=saved["root_hex"], database_dir=str(directory),
        component_arena_bytes=arena, index_footer_bytes=4096,
        source_write_sha256=sha256(write_path), source_verify_sha256=sha256(verify_path),
        dataset_metadata_sha256=hashlib.sha256(metadata_data).hexdigest(),
    )
    folder = output/"datasets"/run_id
    folder.mkdir(parents=True)
    (folder/"dataset.json").write_bytes(metadata_data)
    common.save(folder/"inventory.json", dict(schema=1, run_id=run_id, database_dir=str(directory),
                                             files=files, source_storage=saved["storage"], metrics=row))
    return row


def summarize(rows, repeats):
    groups = {}
    for row in rows:
        groups.setdefault((row["profile"], row["records"], row["value_size"]), []).append(row)
    result = []
    for (profile, n, v), runs in sorted(groups.items()):
        if len(runs) != repeats or {r["seed"] for r in runs} != set(common.SEEDS[:repeats]):
            raise RuntimeError("incomplete storage repetitions")
        row = dict(profile=profile, records=n, value_size=v, k=runs[0]["k"],
                   groups=runs[0]["groups"], runs=len(runs), frozen_components=runs[0]["frozen_components"])
        for metric in METRICS:
            values = [r[metric] for r in runs]
            if all(v is None for v in values):
                row[metric+"_mean"] = row[metric+"_ci95_half"] = None
            elif any(v is None for v in values):
                raise RuntimeError("inconsistent metric availability")
            else:
                row[metric+"_mean"] = statistics.mean(values)
                row[metric+"_ci95_half"] = T95[repeats]*statistics.stdev(values)/math.sqrt(repeats)
        result.append(row)
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--write-results", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--repeats", type=int, choices=(3, 5), default=3)
    args = parser.parse_args()
    origin, output = args.write_results.resolve(), args.output.resolve()
    if output.exists() or output.is_relative_to(origin):
        raise RuntimeError("storage output must be a fresh directory outside original results")
    seal = verify_seal(origin)
    original = json.loads((origin/"manifest.json").read_text())
    audit = json.loads((origin/"audit.json").read_text())
    if original["status"] != "complete" or audit["status"] != "passed":
        raise RuntimeError("source write suite incomplete or unaudited")
    with (origin/"raw.csv").open() as file:
        sources = [r for r in csv.DictReader(file)
                   if int(r["batch"]) == 100 and int(r["repeat"]) <= args.repeats]
    if len(sources) != 9*args.repeats:
        raise RuntimeError("E6 requires nine unique saved configurations")
    device = common.device_info(Path(original["database_root"]))
    output.mkdir(parents=True)
    manifest = dict(
        schema=1, status="collecting", analysis_date="2026-11-02",
        started_utc=datetime.datetime.now(datetime.timezone.utc).isoformat(),
        source_write_results=str(origin), source_code_commit=original["code_commit"],
        analysis_code_commit=common.command(["git", "rev-parse", "HEAD"]),
        analysis_source_sha256={str(p.relative_to(common.REPO)): sha256(p)
                               for p in (Path(__file__).resolve(), common.REPO/"scripts/bench/run_write.py")},
        source_manifest_sha256=sha256(origin/"manifest.json"),
        source_checksums_sha256=sha256(origin/"checksums.sha256"), sealed_source_artifacts=len(seal),
        storage_device=device, repeats=args.repeats, seeds=common.SEEDS[:args.repeats],
        selected_runs=[r["run_id"] for r in sources], configurations=9,
        collection_method="read-only lstat; st_size; st_blocks*512; compare exact archived file inventory",
        logical_data_definition="N*(16+V), key plus value; excludes 4B record length field",
        historical_format="03013ca: 8B vlog header, 20B record header, ArenaSize+4096B per frozen idx",
        confidence_interval=f"independent build datasets; 95% t, n={args.repeats}, df={args.repeats-1}",
        directory_and_filesystem_metadata_included=False, temporary_file_peak=None,
        rss_scope="historical writer prefix peak at Checkpoint; includes runtime and latency buffer",
        reopen_scope="historical independent verifier Open; natural OS cache; not full oracle verification",
        engine_reopened_for_analysis=False,
    )
    common.save(output/"manifest.json", manifest)
    with tarfile.open(output/"collection-source.tar.gz", "w:gz") as archive:
        for name in manifest["analysis_source_sha256"]:
            archive.add(common.REPO/name, arcname=name)
    try:
        rows = [collect(r, origin, output) for r in sources]
        common.write_csv(output/"raw.csv", rows)
        common.write_csv(output/"summary.csv", summarize(rows, args.repeats))
        manifest.update(status="complete", completed_datasets=len(rows),
                        files_checked=sum(r["file_count"] for r in rows),
                        finished_utc=datetime.datetime.now(datetime.timezone.utc).isoformat())
    except BaseException as exc:
        manifest.update(status="failed", error=repr(exc))
        raise
    finally:
        common.save(output/"manifest.json", manifest)
    print(json.dumps(dict(status=manifest["status"], datasets=len(rows),
                         configurations=9, files_checked=manifest["files_checked"])))


if __name__ == "__main__":
    main()
