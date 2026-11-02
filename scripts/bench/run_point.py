#!/usr/bin/env python3
"""E2 point-query matrix on existing SSD datasets, with fixed calibrated counts."""

import argparse
import csv
import datetime
import hashlib
import json
import math
import os
from pathlib import Path
import random
import statistics
import tarfile
import time

import run_write as common


QUERY_SEED_XOR = 0x6A09E667F3BCC909
ORDER_SEED = 20261103
METRICS = ("verified_qps", "local_mean_us", "local_p50_us", "local_p95_us", "local_p99_us",
           "query_mean_us", "encode_mean_us", "decode_mean_us", "codec_mean_us",
           "verify_mean_us", "proof_encoded_bytes", "proof_payload_bytes", "response_bytes",
           "cpu_query_us", "cpu_verify_us", "open_s", "peak_rss_mib", "clock_chain_mean_ns")


def matrix():
    points = [dict(profile="controlled", records=n, query_class="uniform", group="scale")
              for n in (10000, 100000, 1000000, 10000000)]
    points += [dict(profile="controlled", records=10000000, query_class=q, group="classes")
               for q in ("frozen", "active", "inside_miss", "gap_miss", "outside_miss")]
    points.append(dict(profile="default", records=10000000, query_class="uniform", group="default"))
    return points


def identity(config):
    return f"{config['profile']}-n{config['records']}-{config['query_class']}"


def pair(config):
    return f"n{config['records']}-{config['query_class']}"


def fingerprint():
    files = common.sources()
    files["scripts/bench/run_point.py"] = hashlib.sha256(Path(__file__).read_bytes()).hexdigest()
    return files


def flatten(run_id, repeat, seed, config, result):
    row = dict(run_id=run_id, repeat=repeat, dataset_seed=seed, query_seed=result["options"]["Seed"],
               **config, queries=result["verified_queries"], warmup=result["options"]["Warmup"],
               window_s=result["window_ns"] / 1e9, verified_qps=result["verified_qps"],
               proof_encoded_bytes=result["proof_encoded_bytes"]["mean"],
               proof_payload_bytes=result["proof_payload_bytes"]["mean"],
               response_bytes=result["response_bytes"]["mean"],
               result_bytes=result["result_encoded_bytes"]["mean"],
               checkpoint_bytes=result["checkpoint_encoded_bytes"],
               found_queries=result["found_queries"], frozen_hits=result["frozen_hits"],
               active_hits=result["active_hits"], open_s=result["open_ns"] / 1e9,
               peak_rss_mib=result["resources"]["process_peak_rss_kib"] / 1024,
               cpu_query_us=result["cpu_replay"]["query_cpu_ns_per_request"] / 1000,
               cpu_verify_us=result["cpu_replay"]["verify_cpu_ns_per_request"] / 1000,
               clock_chain_mean_ns=result["clock_chain_baseline"]["mean_ns"],
               process_read_bytes=result["resources"]["process_read_bytes"],
               trace_sha256=result["trace_sha256"],
               root_hex=bytes(result["state"]["Root"]).hex(),
               metadata_sha256=result["dataset_metadata_sha256"],
               samples=result["sample_count"], sample_file=result["sample_file"],
               point_result=str(Path(result["options"]["Output"])))
    for phase in ("query", "encode", "decode", "codec", "verify", "local"):
        h = result["histograms"][phase]
        row[phase + "_mean_us"] = h["mean_ns"] / 1000
        for p in ("p50", "p95", "p99", "max"):
            row[f"{phase}_{p}_us"] = h[p + "_ns"] / 1000
    return row


def summaries(rows):
    groups = {}
    for r in rows:
        key = (r["profile"], r["records"], r["query_class"])
        groups.setdefault(key, []).append(r)
    result = []
    for key, runs in sorted(groups.items()):
        profile, n, query_class = key
        item = dict(profile=profile, records=n, query_class=query_class,
                    group=runs[0]["group"], runs=len(runs), queries_per_run=runs[0]["queries"])
        for metric in METRICS:
            values = [r[metric] for r in runs]
            item[metric + "_mean"] = statistics.mean(values)
            item[metric + "_median"] = statistics.median(values)
            item[metric + "_ci95_half"] = (
                common.T95_DF4 * statistics.stdev(values) / math.sqrt(5) if len(values) == 5 else None)
        result.append(item)
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--write-results", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--cpus", default="8,10,12,14")
    parser.add_argument("--minimum-seconds", type=float, default=30)
    parser.add_argument("--calibration-queries", type=int, default=200000)
    args = parser.parse_args()
    binary, write_root, output = args.binary.resolve(), args.write_results.resolve(), args.output.resolve()
    if output.exists():
        raise RuntimeError("point result directory must be new")
    if args.minimum_seconds < 30 or args.calibration_queries < 100000:
        raise RuntimeError("formal points need >=30 second targets and >=100000 calibration queries")
    write_manifest = json.loads((write_root / "manifest.json").read_text())
    if write_manifest["status"] != "complete":
        raise RuntimeError("write suite did not complete")
    device = common.device_info(Path(write_manifest["database_root"]))
    with (write_root / "raw.csv").open() as f:
        datasets = {(r["profile"], int(r["records"]), int(r["repeat"])): r
                    for r in csv.DictReader(f) if int(r["batch"]) == 100 and int(r["value_size"]) == 128}
    configs = matrix()
    for config in configs:
        for repeat in range(1, 6):
            source = datasets[(config["profile"], config["records"], repeat)]
            if not Path(source["database_dir"]).is_dir():
                raise RuntimeError(f"SSD dataset is missing: {source['database_dir']}")
    for relative, expected in write_manifest["source_sha256"].items():
        if relative in ("go.mod", "go.sum") or relative.split("/")[0] in (
                "engine", "component", "disktable", "index", "internal", "memtable", "model"):
            if hashlib.sha256((common.REPO / relative).read_bytes()).hexdigest() != expected:
                raise RuntimeError(f"storage code changed since dataset construction: {relative}")
    output.mkdir(parents=True)
    source_hashes = fingerprint()
    manifest = dict(schema=1, status="calibrating", completed_runs=0, planned_runs=50,
                    started_utc=datetime.datetime.now(datetime.timezone.utc).isoformat(),
                    write_results=str(write_root), write_manifest_sha256=hashlib.sha256(
                        (write_root / "manifest.json").read_bytes()).hexdigest(),
                    binary_sha256=hashlib.sha256(binary.read_bytes()).hexdigest(),
                    code_commit=common.command(["git", "rev-parse", "HEAD"]),
                    git_status=common.command(["git", "status", "--short"]),
                    source_sha256=source_hashes, storage_device=device,
                    cpus=args.cpus, gomaxprocs=4, seeds=common.SEEDS, order_seed=ORDER_SEED,
                    query_seed_xor=QUERY_SEED_XOR, configs=configs, minimum_seconds=args.minimum_seconds,
                    calibration_queries=args.calibration_queries, calibration_repeats=2,
                    calibration_headroom=1.2, warmup_queries=10000, cpu_replay_queries=100000,
                    codec="VLPQ v1, big endian, full State=307B in every response",
                    histogram="all requests; log2, 256 subdivisions, relative upper-bound error <=0.390625%",
                    diagnostic_samples="every 1024th query, 10 u64le fields, 80 bytes",
                    sample_fields=["sequence", "numeric_key", "query_ns", "encode_ns", "decode_ns",
                                   "verify_ns", "local_ns", "proof_bytes", "response_bytes", "found"],
                    cache_policy="fixed application cache and warmup; natural OS cache, no eviction",
                    cpu_replay="query loop includes sampler; verification uses decoded chunks of 256, prep excluded",
                    confidence_interval="five independent runs, mean +/- t(df=4)*sd/sqrt(5)",
                    cpu=common.command(["lscpu"]), load_before=Path("/proc/loadavg").read_text().strip())
    common.save(output / "manifest.json", manifest)
    with tarfile.open(output / "source.tar.gz", "w:gz") as archive:
        for relative in source_hashes:
            archive.add(common.REPO / relative, arcname=relative)
        archive.add(common.REPO / "doc/实验套件方案.md", arcname="doc/实验套件方案.md")
    env = dict(os.environ, GOMAXPROCS="4", GOGC="100", GOMEMLIMIT="off")
    prefix = ["taskset", "-c", args.cpus, str(binary), "point"]

    def execute(config, repeat, queries, destination, cpu_queries):
        dataset = datasets[(config["profile"], config["records"], repeat)]
        seed = int(dataset["seed"]) ^ QUERY_SEED_XOR
        source = write_root / "runs" / dataset["run_id"] / "write.json"
        command = prefix + ["-input", str(source), "-output", str(destination),
                            "-class", config["query_class"], "-queries", str(queries),
                            "-warmup", "10000", "-query-seed", str(seed),
                            "-cpu-queries", str(cpu_queries)]
        common.save(destination.with_suffix(".command.json"), command)
        common.process(command, destination.with_suffix(".log"), env)
        result = json.loads(destination.read_text())
        if result["status"] != "success" or result["verified_queries"] != queries:
            raise RuntimeError(f"invalid point result: {destination}")
        return result

    rows, calibration, paired_traces = [], {}, {}
    try:
        for config in configs:
            ident = identity(config)
            folder = output / "calibration" / ident
            folder.mkdir(parents=True)
            speeds = []
            for trial in (1, 2):
                manifest["current_run"] = f"calibration/{ident}/{trial}"
                common.save(output / "manifest.json", manifest)
                result = execute(config, 1, args.calibration_queries, folder / f"p{trial}.json", 0)
                speeds.append(result["verified_qps"])
            calibration[ident] = speeds
            print(json.dumps({"event": "calibrated", "config": ident, "qps": max(speeds)}), flush=True)
        counts = {}
        for config in configs:
            rate = max(calibration[identity(config)])
            count = math.ceil(max(100000, rate * args.minimum_seconds * 1.2) / 10000) * 10000
            counts[pair(config)] = max(counts.get(pair(config), 0), count)
        common.save(output / "calibration.json", dict(qps=calibration, queries=counts))
        manifest["queries_by_dataset_and_class"] = counts
        manifest["status"] = "running"
        manifest["current_phase"] = "formal"
        common.save(output / "manifest.json", manifest)
        rng = random.Random(ORDER_SEED)
        for repeat, seed in enumerate(common.SEEDS, 1):
            order = list(configs)
            rng.shuffle(order)
            for config in order:
                if fingerprint() != source_hashes:
                    raise RuntimeError("point measurement source changed during execution")
                run_id = f"r{repeat:02d}-{identity(config)}"
                folder = output / "runs" / run_id
                folder.mkdir(parents=True)
                manifest["current_run"] = run_id
                common.save(output / "manifest.json", manifest)
                queries = counts[pair(config)]
                print(json.dumps({"event": "start", "run": run_id, "index": len(rows) + 1,
                                  "total": 50, "queries": queries}), flush=True)
                time.sleep(1)
                result = execute(config, repeat, queries, folder / "point.json", 100000)
                trace_pair = (config["records"], config["query_class"], repeat)
                if paired_traces.setdefault(trace_pair, result["trace_sha256"]) != result["trace_sha256"]:
                    raise RuntimeError("paired configurations used different query traces")
                row = flatten(run_id, repeat, seed, config, result)
                rows.append(row)
                common.write_csv(output / "raw.csv", rows)
                common.write_csv(output / "summary.csv", summaries(rows))
                with (output / "runs.jsonl").open("a") as journal:
                    journal.write(json.dumps(row) + "\n")
                manifest["completed_runs"] = len(rows)
                common.save(output / "manifest.json", manifest)
                print(json.dumps({"event": "verified", "run": run_id, "qps": round(row["verified_qps"], 1),
                                  "local_p50_us": row["local_p50_us"], "window_s": row["window_s"]}), flush=True)
        manifest["status"], manifest["current_phase"] = "complete", "complete"
        manifest["finished_utc"] = datetime.datetime.now(datetime.timezone.utc).isoformat()
        manifest["short_windows"] = [r["run_id"] for r in rows if r["window_s"] < args.minimum_seconds]
        common.save(output / "manifest.json", manifest)
    except BaseException as exc:
        manifest["status"], manifest["error"] = "failed", repr(exc)
        common.save(output / "manifest.json", manifest)
        raise
    print(json.dumps({"event": "complete", "runs": len(rows), "queries": sum(r["queries"] for r in rows)}), flush=True)


if __name__ == "__main__":
    main()
