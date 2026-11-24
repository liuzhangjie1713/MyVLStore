#!/usr/bin/env python3
"""Serial, independent-process E1a/E1b/E1c ingestion runs with full replay validation."""

import argparse
import csv
import datetime
import hashlib
import json
import math
import os
from pathlib import Path
import platform
import random
import resource
import shutil
import statistics
import subprocess
import tarfile
import time


REPO = Path(__file__).resolve().parents[2]
SEEDS = [17, 29, 43, 71, 101]
ORDER_SEED = 20261102
T95_DF4 = 2.7764451051977987


def save(path, value):
    path.write_text(json.dumps(value, indent=2, ensure_ascii=False) + "\n")


def command(args):
    return subprocess.check_output(args, cwd=REPO, text=True).strip()


def sources():
    files = []
    for root in ("cmd", "component", "disktable", "engine", "index", "internal", "memtable", "model"):
        files.extend((REPO / root).rglob("*.go"))
    files.extend([REPO / "go.mod", REPO / "go.sum", Path(__file__).resolve()])
    return {str(p.relative_to(REPO)): hashlib.sha256(p.read_bytes()).hexdigest()
            for p in sorted(files)}


def device_info(path):
    dev = path.stat().st_dev
    ident = f"{os.major(dev)}:{os.minor(dev)}"
    root = (Path("/sys/dev/block") / ident).resolve()
    pending, seen, devices = [root], set(), []
    while pending:
        p = pending.pop()
        if p in seen:
            continue
        seen.add(p)
        data = {"name": p.name, "sysfs": str(p)}
        for field in ("queue/rotational", "device/model", "dm/name"):
            q = p / field
            if q.is_file():
                data[field] = q.read_text().strip()
        devices.append(data)
        slaves = p / "slaves"
        if slaves.is_dir():
            pending.extend(q.resolve() for q in slaves.iterdir())
        if (p / "partition").is_file():
            pending.append(p.parent)
    physical = [d for d in devices if "device/model" in d]
    if not physical or any(d.get("queue/rotational") != "0" for d in physical):
        raise RuntimeError(f"dataset path is not backed by a verified nonrotational device: {devices}")
    return {"major_minor": ident, "devices": devices}


def matrix(mode):
    if mode == "pilot":
        return [
            dict(profile="controlled", records=100000, batch=100, value_size=128, groups=["pilot"]),
            dict(profile="controlled", records=100000, batch=1000, value_size=4096, groups=["pilot"]),
            dict(profile="default", records=100000, batch=100, value_size=128, groups=["pilot"]),
        ]
    configs = {}

    def add(group, profile, n, batch, value):
        ident = (profile, n, batch, value)
        if ident not in configs:
            configs[ident] = dict(profile=profile, records=n, batch=batch, value_size=value, groups=[])
        configs[ident]["groups"].append(group)

    for n in (10000, 100000, 1000000, 10000000):
        add("E1a", "controlled", n, 100, 128)
    for b in (1, 10, 100, 1000):
        add("E1b", "controlled", 1000000, b, 128)
    for v in (32, 128, 512, 1024, 4096):
        add("E1c", "controlled", 1000000, 100, v)
    add("D", "default", 10000000, 100, 128)
    return list(configs.values())


def process(args, log, env):
    with log.open("w") as output:
        done = subprocess.run(args, stdout=output, stderr=subprocess.STDOUT, env=env,
                              cwd=REPO, timeout=24 * 3600)
    if done.returncode != 0:
        raise RuntimeError(f"command exited {done.returncode}: {args}; see {log}")


def flatten(run_id, seed, repeat, config, result, check):
    timing = result["timing"]
    latency = result["batch_latency_ns"]
    stats, before = result["after_stats"], result["before_stats"]
    return {
        "run_id": run_id, "seed": seed, "repeat": repeat, **config,
        "groups": ",".join(config["groups"]), "status": "verified",
        "sync_writes": result["configuration"].get("sync_writes", False),
        "records_per_second": result["records_per_second"],
        "create_records_per_second": result["create_records_per_second"],
        "logical_mib_per_second": result["logical_mib_per_second"],
        **{k.replace("_ns", "_s"): v / 1e9 for k, v in timing.items()},
        "batch_count": latency["count"],
        **{f"batch_{k}_us": latency[k] / 1000 for k in ("p50", "p95", "p99", "max", "mean")},
        "p99_reliable": latency["p99_reliable"],
        "k": result["state"]["MaxCompRecords"],
        "frozen_components": stats["DiskComponents"],
        "active_records": result["state"]["ActiveState"]["RecordCount"],
        "flushes": stats["Flushes"] - before["Flushes"],
        "flush_s": (stats["FlushTime"] - before["FlushTime"]) / 1e9,
        "queue_wait_s": (stats["QueueWait"] - before["QueueWait"]) / 1e9,
        "peak_rss_mib": result["resources_at_checkpoint"]["process_peak_rss_kib"] / 1024,
        "user_cpu_s": result["resources_at_checkpoint"]["user_cpu_ns"] / 1e9,
        "system_cpu_s": result["resources_at_checkpoint"]["system_cpu_ns"] / 1e9,
        "gc_cycles": result["go_memory"]["gc_cycles"],
        "gc_pause_s": result["go_memory"]["gc_pause_ns"] / 1e9,
        "storage_bytes": result["storage"]["total_bytes"],
        "vlog_bytes": result["storage"]["vlog_bytes"],
        "index_bytes": result["storage"]["index_bytes"],
        "reopen_s": check["open_ns"] / 1e9,
        "oracle_verify_s": check["verify_ns"] / 1e9,
        "verified_records": check["verified_records"],
        "content_sha256": check["content_sha256"],
        "root_hex": result["root_hex"],
        "database_dir": result["options"]["Directory"],
        "latency_file": result["latency_file"],
    }


def write_csv(path, rows):
    if not rows:
        return
    with path.open("w", newline="") as f:
        writer = csv.DictWriter(f, fieldnames=list(rows[0]))
        writer.writeheader()
        writer.writerows(rows)


def summarize(rows):
    grouped = {}
    for row in rows:
        ident = (row["profile"], row["records"], row["batch"], row["value_size"])
        grouped.setdefault(ident, []).append(row)
    output = []
    metrics = ("records_per_second", "create_records_per_second", "logical_mib_per_second",
               "build_s", "checkpoint_s", "open_s", "close_s", "peak_rss_mib", "batch_p50_us",
               "batch_p95_us", "batch_p99_us", "batch_max_us", "queue_wait_s", "flush_s",
               "storage_bytes", "reopen_s")
    for ident, samples in sorted(grouped.items()):
        profile, n, b, v = ident
        entry = dict(profile=profile, records=n, batch=b, value_size=v,
                     sync_writes=samples[0].get("sync_writes", False),
                     groups=samples[0]["groups"], runs=len(samples), k=samples[0]["k"],
                     p99_reliable=all(s["p99_reliable"] for s in samples))
        for metric in metrics:
            values = [s[metric] for s in samples]
            entry[metric + "_mean"] = statistics.mean(values)
            entry[metric + "_median"] = statistics.median(values)
            entry[metric + "_ci95_half"] = (
                T95_DF4 * statistics.stdev(values) / math.sqrt(5) if len(values) == 5 else None)
        output.append(entry)
    return output


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--database-root", type=Path, required=True)
    parser.add_argument("--mode", choices=("pilot", "full"), default="full")
    parser.add_argument("--cpus", default="8,10,12,14")
    parser.add_argument("--sync-writes", action=argparse.BooleanOptionalAction, default=True,
                        help="wait for durable logs on each atomic batch")
    args = parser.parse_args()
    binary = args.binary.resolve()
    output, dbroot = args.output.resolve(), args.database_root.resolve()
    if output.exists() or dbroot.exists():
        raise RuntimeError("suite output and database root must be new paths")
    device = device_info(dbroot.parent)
    configs = matrix(args.mode)
    seeds = SEEDS if args.mode == "full" else SEEDS[:1]
    estimate = sum(c["records"] * (20 + c["value_size"] + 140) for c in configs) * len(seeds)
    if shutil.disk_usage(dbroot.parent).free < estimate + (16 << 30):
        raise RuntimeError("insufficient SSD free space including 16GiB reserve")
    output.mkdir(parents=True)
    dbroot.mkdir(parents=True)
    (dbroot / ".vlbench-suite").write_text(str(output) + "\n")
    fingerprint = sources()
    env = dict(os.environ, GOMAXPROCS="4", GOGC="100", GOMEMLIMIT="off")
    prefix = ["taskset", "-c", args.cpus, str(binary)]
    manifest = {
        "schema": 1, "status": "running", "mode": args.mode,
        "sync_writes": args.sync_writes,
        "started_utc": datetime.datetime.now(datetime.timezone.utc).isoformat(),
        "code_commit": command(["git", "rev-parse", "HEAD"]),
        "git_status": command(["git", "status", "--short"]),
        "source_sha256": fingerprint,
        "binary_sha256": hashlib.sha256(binary.read_bytes()).hexdigest(),
        "build_info": command([shutil.which("go") or "/usr/local/go/bin/go", "version", "-m", str(binary)]),
        "binary": str(binary), "database_root": str(dbroot), "output": str(output),
        "storage_device": device, "configs": configs, "seeds": seeds,
        "order_seed": ORDER_SEED, "cpus": args.cpus, "gomaxprocs": 4,
        "child_environment": {k: env.get(k) for k in ("GOMAXPROCS", "GOGC", "GOMEMLIMIT", "GODEBUG")},
        "platform": platform.platform(), "cpu": command(["lscpu"]),
        "meminfo": Path("/proc/meminfo").read_text(),
        "mount": command(["findmnt", "-T", str(dbroot), "-o", "TARGET,SOURCE,FSTYPE,OPTIONS"]),
        "fd_limit": list(resource.getrlimit(resource.RLIMIT_NOFILE)),
        "df_before": command(["df", "-B1", str(dbroot)]),
        "cpu_frequency_policy": "existing host settings; no governor changes",
        "system_load_before": Path("/proc/loadavg").read_text().strip(),
        "settle_seconds": 1, "estimated_database_bytes": estimate,
        "latency_format": "one unsigned little-endian uint64 nanosecond duration per AppendBatch, ordered",
        "confidence_interval": "mean +/- t(0.975,df=4)*sample_sd/sqrt(5); independent run is the unit",
        "completed_runs": 0, "planned_runs": len(configs) * len(seeds),
    }
    save(output / "manifest.json", manifest)
    (output / "tracked.diff").write_text(command(["git", "diff", "--binary", "HEAD"]) + "\n")
    with tarfile.open(output / "source.tar.gz", "w:gz") as archive:
        for relative in fingerprint:
            archive.add(REPO / relative, arcname=relative)
        archive.add(REPO / "doc/实验套件方案.md", arcname="doc/实验套件方案.md")
    rows, digests, roots = [], {}, {}
    rng = random.Random(ORDER_SEED)
    try:
        # Generator-only diagnostics share the exact input implementation and CPU allocation.
        drivers = sorted({(c["batch"], c["value_size"]) for c in configs})
        for b, v in drivers:
            name = f"driver-b{b}-v{v}"
            process(prefix + ["generate", "-records", "1000000", "-batch", str(b),
                              "-value-size", str(v), "-seed", str(SEEDS[0]),
                              "-output", str(output / (name + ".json"))],
                    output / (name + ".log"), env)
        for repeat, seed in enumerate(seeds, 1):
            order = list(configs)
            rng.shuffle(order)
            for config in order:
                if sources() != fingerprint:
                    raise RuntimeError("benchmark source changed during the suite")
                run_id = (f"r{repeat:02d}-{config['profile']}-n{config['records']}"
                          f"-b{config['batch']}-v{config['value_size']}")
                run_dir = output / "runs" / run_id
                run_dir.mkdir(parents=True)
                manifest["current_run"] = run_id
                manifest["current_phase"] = "build"
                save(output / "manifest.json", manifest)
                print(json.dumps({"event": "start", "run": run_id,
                                  "index": len(rows) + 1, "total": manifest["planned_runs"]}), flush=True)
                time.sleep(1)
                command_args = prefix + [
                    "build", "-dir", str(dbroot / run_id), "-output", str(run_dir / "write.json"),
                    "-profile", config["profile"], "-records", str(config["records"]),
                    "-batch", str(config["batch"]), "-value-size", str(config["value_size"]),
                    "-seed", str(seed), f"-sync-writes={str(args.sync_writes).lower()}",
                ]
                save(run_dir / "command.json", command_args)
                process(command_args, run_dir / "build.log", env)
                result = json.loads((run_dir / "write.json").read_text())
                if result["status"] != "success":
                    raise RuntimeError(f"failed build: {run_id}")
                if result["configuration"]["sync_writes"] != args.sync_writes:
                    raise RuntimeError(f"unexpected durability mode: {run_id}")
                manifest["current_phase"] = "full_replay_verification"
                save(output / "manifest.json", manifest)
                process(prefix + ["verify", "-input", str(run_dir / "write.json"),
                                  "-output", str(run_dir / "verify.json")],
                        run_dir / "verify.log", env)
                check = json.loads((run_dir / "verify.json").read_text())
                if check["status"] != "success" or check["verified_records"] != config["records"]:
                    raise RuntimeError(f"incomplete verification: {run_id}")
                digest_key = (config["records"], config["value_size"], seed)
                if digests.setdefault(digest_key, check["content_sha256"]) != check["content_sha256"]:
                    raise RuntimeError("same input has different content across batches/profiles")
                root_key = (config["profile"], *digest_key)
                if roots.setdefault(root_key, result["root_hex"]) != result["root_hex"]:
                    raise RuntimeError("batching changed the authenticated root")
                row = flatten(run_id, seed, repeat, config, result, check)
                rows.append(row)
                write_csv(output / "raw.csv", rows)
                write_csv(output / "summary.csv", summarize(rows))
                with (output / "runs.jsonl").open("a") as journal:
                    journal.write(json.dumps(row) + "\n")
                manifest["completed_runs"] = len(rows)
                save(output / "manifest.json", manifest)
                print(json.dumps({"event": "verified", "run": run_id,
                                  "records_per_second": round(row["records_per_second"], 2),
                                  "build_s": round(row["build_s"], 4),
                                  "checkpoint_s": round(row["checkpoint_s"], 4)}), flush=True)
        manifest["status"] = "complete"
        manifest["df_after"] = command(["df", "-B1", str(dbroot)])
        manifest["finished_utc"] = datetime.datetime.now(datetime.timezone.utc).isoformat()
        save(output / "manifest.json", manifest)
    except BaseException as exc:
        manifest["status"] = "failed"
        manifest["error"] = repr(exc)
        save(output / "manifest.json", manifest)
        raise
    print(json.dumps({"event": "complete", "runs": len(rows), "output": str(output)}), flush=True)


if __name__ == "__main__":
    main()
