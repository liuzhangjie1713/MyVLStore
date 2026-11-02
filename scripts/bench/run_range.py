#!/usr/bin/env python3
"""E3 range-query matrix on saved SSD datasets, with preregistered large-result budgets.

Repetition schedule amendment: user requested three runs on 2026-11-02.
"""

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

SEED_XOR = 0x6A09E667F3BCC909
ORDER_SEED = 20261104
T95 = {3: 4.302652729696142, 5: common.T95_DF4}
METRICS = ("verified_qps", "verified_records_per_second", "verified_body_mib_per_second",
           "local_mean_us", "local_p50_us", "local_p95_us", "local_p99_us",
           "query_mean_us", "encode_mean_us", "decode_mean_us", "codec_mean_us", "verify_mean_us",
           "proof_encoded_bytes", "proof_payload_bytes", "response_bytes", "result_bytes",
           "body_bytes", "selected_components", "full_components", "active_records",
           "cpu_query_us", "cpu_verify_us", "open_s", "peak_rss_mib", "clock_chain_mean_ns")


def matrix():
    configs = {}

    def add(group, n, r, mode, value=128, profile="controlled"):
        key = profile, n, value, mode, r
        if key not in configs:
            configs[key] = dict(profile=profile, records=n, value_size=value, mode=mode,
                                rows=r, groups=[])
        configs[key]["groups"].append(group)

    for q in (2, 4, 8, 16, 32, 64, 128):
        add("E3a", 10000000, 100*q, "frozen")
    for n in (10000, 100000, 1000000, 10000000):
        add("E3b", n, 1600, "uniform")
    for mode in ("within", "cross"):
        add("E3c", 10000000, 1600, mode)
    for c in (1, 2, 4, 8):
        for mode in ("aligned", "offset"):
            add("E3d", 10000000, c*32768, mode)
    for value in (32, 128, 512, 1024, 4096):
        add("E3e", 1000000, 1600, "uniform", value)
    add("D", 10000000, 1600, "uniform", profile="default")
    add("latest", 10000000, 1600, "latest")
    for mode in ("empty_inside", "empty_gap", "empty_outside"):
        add("empty", 10000000, 0, mode)
    return list(configs.values())


def identity(c):
    return f"{c['profile']}-n{c['records']}-v{c['value_size']}-{c['mode']}-r{c['rows']}"


def pair(c):
    suffix = c["mode"] if c["rows"] == 0 else "nonempty"
    return f"n{c['records']}-v{c['value_size']}-r{c['rows']}-{suffix}"


def fingerprint():
    values = common.sources()
    values["scripts/bench/run_range.py"] = hashlib.sha256(Path(__file__).read_bytes()).hexdigest()
    return values


def warmup(c):
    if c["rows"] == 0:
        return 10000
    return min(2000, max(2, math.ceil((16 << 20) / (c["rows"]*(20+c["value_size"])))))


def cpu_queries(c):
    if c["rows"] == 0:
        return 10000
    record_budget = min(1000000, (64 << 20)//(20+c["value_size"]))
    return min(1000, max(2, math.ceil(record_budget/c["rows"])))


def flatten(run_id, repeat, seed, config, result):
    row = dict(config)
    row.update(run_id=run_id, repeat=repeat, dataset_seed=seed, query_seed=result["options"]["Seed"],
               queries=result["verified_queries"], warmup=result["options"]["Warmup"],
               groups=",".join(config["groups"]), window_s=result["window_ns"]/1e9,
               verified_qps=result["verified_qps"],
               verified_records_per_second=result["verified_records_per_second"],
               verified_body_mib_per_second=result["verified_body_mib_per_second"],
               returned_records=result["returned_records"],
               proof_encoded_bytes=result["proof_encoded_bytes"]["mean"],
               proof_payload_bytes=result["proof_payload_bytes"]["mean"],
               response_bytes=result["response_bytes"]["mean"],
               result_bytes=result["result_encoded_bytes"]["mean"],
               body_bytes=result["body_bytes"]["mean"],
               selected_components=result["selected_components"]["mean"],
               full_components=result["full_components"]["mean"],
               active_records=result["active_records"]["mean"],
               checkpoint_bytes=result["checkpoint_encoded_bytes"],
               open_s=result["open_ns"]/1e9,
               peak_rss_mib=result["resources"]["process_peak_rss_kib"]/1024,
               cpu_query_us=result["cpu_replay"]["query_cpu_ns_per_request"]/1000,
               cpu_verify_us=result["cpu_replay"]["verify_cpu_ns_per_request"]/1000,
               cpu_queries=result["cpu_replay"]["queries"],
               clock_chain_mean_ns=result["clock_chain_baseline"]["mean_ns"],
               process_read_bytes=result["resources"]["process_read_bytes"],
               trace_sha256=result["trace_sha256"], root_hex=bytes(result["state"]["Root"]).hex(),
               metadata_sha256=result["dataset_metadata_sha256"],
               samples=result["sample_count"], sample_stride=result["sample_stride"],
               sample_file=result["sample_file"], range_result=result["options"]["Output"],
               p95_stable=result["verified_queries"] >= 1000,
               p99_stable=result["verified_queries"] >= 10000)
    for phase in ("query", "encode", "decode", "codec", "verify", "local"):
        h = result["histograms"][phase]
        row[phase+"_mean_us"] = h["mean_ns"]/1000
        for p in ("p50", "p95", "p99", "max"):
            row[f"{phase}_{p}_us"] = h[p+"_ns"]/1000
    return row


def summaries(rows):
    groups = {}
    for r in rows:
        key = (r["profile"], r["records"], r["value_size"], r["mode"], r["rows"])
        groups.setdefault(key, []).append(r)
    output = []
    for key, samples in sorted(groups.items()):
        profile, n, v, mode, r = key
        item = dict(profile=profile, records=n, value_size=v, mode=mode, rows=r,
                    groups=samples[0]["groups"], runs=len(samples),
                    queries_per_run=samples[0]["queries"], p95_stable=samples[0]["p95_stable"],
                    p99_stable=samples[0]["p99_stable"])
        for metric in METRICS:
            values = [s[metric] for s in samples]
            item[metric+"_mean"] = statistics.mean(values)
            item[metric+"_median"] = statistics.median(values)
            item[metric+"_ci95_half"] = (
                T95[len(samples)]*statistics.stdev(values)/math.sqrt(len(samples))
                if len(samples) in T95 else None)
        output.append(item)
    return output


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--write-results", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--cpus", default="8,10,12,14")
    parser.add_argument("--repeats", type=int, choices=(3, 5), default=3)
    parser.add_argument("--resume", action="store_true")
    args = parser.parse_args()
    binary, origin, output = args.binary.resolve(), args.write_results.resolve(), args.output.resolve()
    if output.exists() and not args.resume:
        raise RuntimeError("range result directory must be new")
    previous = json.loads((output/"manifest.json").read_text()) if args.resume else None
    if previous and previous["status"] == "complete":
        raise RuntimeError("completed suite cannot be resumed")
    original = json.loads((origin/"manifest.json").read_text())
    if original["status"] != "complete":
        raise RuntimeError("write suite did not complete")
    device = common.device_info(Path(original["database_root"]))
    with (origin/"raw.csv").open() as f:
        datasets = {(r["profile"], int(r["records"]), int(r["value_size"]), int(r["repeat"])): r
                    for r in csv.DictReader(f) if int(r["batch"]) == 100}
    configs = matrix()
    for c in configs:
        for repeat in range(1, 6):
            source = datasets[(c["profile"], c["records"], c["value_size"], repeat)]
            if not Path(source["database_dir"]).is_dir():
                raise RuntimeError("missing SSD dataset: "+source["database_dir"])
    for relative, expected in original["source_sha256"].items():
        if relative in ("go.mod", "go.sum") or relative.split("/")[0] in (
                "engine", "component", "disktable", "index", "internal", "memtable", "model"):
            if hashlib.sha256((common.REPO/relative).read_bytes()).hexdigest() != expected:
                raise RuntimeError("storage code changed since dataset construction: "+relative)
    output.mkdir(parents=True, exist_ok=args.resume)
    source_hashes = fingerprint()
    if previous:
        if hashlib.sha256(binary.read_bytes()).hexdigest() != previous["binary_sha256"]:
            raise RuntimeError("resume requires the same measurement binary")
        for relative, expected in previous["source_sha256"].items():
            if relative != "scripts/bench/run_range.py" and source_hashes.get(relative) != expected:
                raise RuntimeError("measurement source changed before resume: "+relative)
    manifest = dict(schema=1, status="calibrating", completed_runs=0,
                    planned_runs=len(configs)*args.repeats, configs=configs,
                    repeats=args.repeats, seeds=common.SEEDS[:args.repeats],
                    started_utc=datetime.datetime.now(datetime.timezone.utc).isoformat(),
                    code_commit=common.command(["git", "rev-parse", "HEAD"]),
                    source_sha256=source_hashes, binary_sha256=hashlib.sha256(binary.read_bytes()).hexdigest(),
                    build_info=common.command(["/usr/local/go/bin/go", "version", "-m", str(binary)]),
                    write_results=str(origin), storage_device=device, cpus=args.cpus, gomaxprocs=4,
                    cpu=common.command(["lscpu"]), order_seed=ORDER_SEED, query_seed_xor=SEED_XOR,
                    minimum_seconds=30, calibration_headroom=1.25,
                    calibration_policy="two passes; first approx 64MiB or >=8 requests, second >=1 second estimated",
                    large_result_policy="paired positive-R group: if any pilot predicts >60s for 1000 requests, "
                                        "use minimum64; otherwise minimum1000; max calibrated rate sets common Q",
                    quantile_policy="all-request histogram; p95 descriptive below1000, p99 descriptive below10000",
                    histogram="log2/256 subdivisions, quantile upper bound error <=0.390625%",
                    sample_policy="stride=ceil(Q/4096), max approximately4096; all queries sampled for Q<=4096",
                    sample_fields=["sequence", "start", "lo", "hi", "rows", "query_ns", "encode_ns",
                                   "decode_ns", "verify_ns", "local_ns", "proof_bytes", "response_bytes",
                                   "result_bytes", "selected_components", "full_components", "body_bytes"],
                    sample_format="16 unsigned little-endian uint64 fields, 128 bytes",
                    cpu_policy="max1000 queries and approx min(1M records,64MiB) per replay; min2; empty10000; "
                               "verification prep chunks approx2MiB, min1 max256 responses",
                    cache_policy="fixed application cache, deterministic bounded warmup, natural OS cache",
                    codec="VLRQ v1, big endian, 307B global State; response=321+proof+8+sum(record bytes)",
                    meminfo=Path("/proc/meminfo").read_text(),
                    platform=common.command(["uname", "-a"]),
                    runtime=dict(GOMAXPROCS=4, GOGC=100, GOMEMLIMIT="off"))
    source_archive = "source.tar.gz"
    if previous:
        common.save(output/"manifest-before-amendment.json", previous)
        source_archive = "source-revision-2.tar.gz"
        manifest = dict(previous, status="resuming", planned_runs=len(configs)*args.repeats,
                        repeats=args.repeats, seeds=common.SEEDS[:args.repeats],
                        source_sha256=source_hashes,
                        repetition_amendment="repetition-amendment.json",
                        execution_revisions=[
                            dict(source_archive="source.tar.gz",
                                 source_sha256=previous["source_sha256"],
                                 completed_runs=previous["completed_runs"]),
                            dict(source_archive=source_archive, source_sha256=source_hashes)])
        for key in ("error", "finished_utc", "short_windows"):
            manifest.pop(key, None)
    common.save(output/"manifest.json", manifest)
    with tarfile.open(output/source_archive, "w:gz") as archive:
        for relative in source_hashes:
            archive.add(common.REPO/relative, arcname=relative)
        archive.add(common.REPO/"doc/实验套件方案.md", arcname="doc/实验套件方案.md")
    env = dict(os.environ, GOMAXPROCS="4", GOGC="100", GOMEMLIMIT="off")
    prefix = ["taskset", "-c", args.cpus, str(binary), "range"]

    def execute(c, repeat, count, target, cpu):
        dataset = datasets[(c["profile"], c["records"], c["value_size"], repeat)]
        source = origin/"runs"/dataset["run_id"]/"write.json"
        seed = int(dataset["seed"]) ^ SEED_XOR
        command = prefix+["-input", str(source), "-output", str(target), "-mode", c["mode"],
                          "-rows", str(c["rows"]), "-queries", str(count), "-warmup", str(warmup(c)),
                          "-query-seed", str(seed), "-cpu-queries", str(cpu)]
        common.save(target.with_suffix(".command.json"), command)
        common.process(command, target.with_suffix(".log"), env)
        result = json.loads(target.read_text())
        if result["status"] != "success" or result["verified_queries"] != count:
            raise RuntimeError("invalid range result: "+str(target))
        return result

    rows = ([json.loads(line) for line in (output/"runs.jsonl").read_text().splitlines()]
            if previous else [])
    if any(r["repeat"] > args.repeats for r in rows):
        raise RuntimeError("resume cannot silently remove completed repetitions")
    completed_ids = {r["run_id"] for r in rows}
    calibration, counts, paired_traces = {}, {}, {}
    for row in rows:
        key = (row["records"], row["value_size"], row["rows"], row["mode"], row["repeat"])
        paired_traces[key] = row["trace_sha256"]
    if previous:
        common.write_csv(output/"summary.csv", summaries(rows))
    try:
        for c in ([] if previous else configs):
            ident = identity(c)
            folder = output/"calibration"/ident
            folder.mkdir(parents=True)
            manifest["current_run"] = "calibration/"+ident
            common.save(output/"manifest.json", manifest)
            first_count = (100000 if c["rows"] == 0 else
                           min(2000, max(8, math.ceil((64 << 20)/(c["rows"]*(20+c["value_size"]))))))
            first = execute(c, 1, first_count, folder/"p1.json", 0)
            second_count = max(first_count, math.ceil(first["verified_qps"]))
            second = execute(c, 1, second_count, folder/"p2.json", 0)
            calibration[ident] = [first["verified_qps"], second["verified_qps"]]
            print(json.dumps(dict(event="calibrated", config=ident, qps=max(calibration[ident]))), flush=True)
        budgets = {}
        for c in ([] if previous else configs):
            key = pair(c)
            rates = calibration[identity(c)]
            group = budgets.setdefault(key, dict(max_rate=0, min_rate=float("inf"), large=False))
            group["max_rate"] = max(group["max_rate"], max(rates))
            group["min_rate"] = min(group["min_rate"], max(rates))
            group["large"] = group["large"] or c["rows"] >= 32768
        for key, group in budgets.items():
            minimum = 64 if group["large"] and 1000/group["min_rate"] > 60 else 1000
            counts[key] = max(minimum, math.ceil(group["max_rate"]*30*1.25))
            group["minimum_queries"] = minimum
            group["queries"] = counts[key]
        if previous:
            saved_calibration = json.loads((output/"calibration.json").read_text())
            calibration, budgets, counts = (saved_calibration[k] for k in ("qps", "budgets", "queries"))
        else:
            common.save(output/"calibration.json", dict(qps=calibration, budgets=budgets, queries=counts))
        manifest["queries_by_comparison_group"] = counts
        manifest["budget_adjustments"] = {k:v for k,v in budgets.items() if v["minimum_queries"] < 1000}
        manifest["status"], manifest["current_phase"] = "running", "formal"
        common.save(output/"manifest.json", manifest)
        rng = random.Random(ORDER_SEED)
        for repeat, seed in enumerate(common.SEEDS[:args.repeats], 1):
            order = list(configs)
            rng.shuffle(order)
            for c in order:
                run_id = f"r{repeat:02d}-{identity(c)}"
                if run_id in completed_ids:
                    continue
                if fingerprint() != source_hashes:
                    raise RuntimeError("range measurement source changed during execution")
                folder = output/"runs"/run_id
                folder.mkdir(parents=True)
                manifest["current_run"] = run_id
                common.save(output/"manifest.json", manifest)
                count = counts[pair(c)]
                print(json.dumps(dict(event="start", run=run_id, index=len(rows)+1,
                                      total=manifest["planned_runs"], queries=count)), flush=True)
                time.sleep(1)
                result = execute(c, repeat, count, folder/"range.json", cpu_queries(c))
                key = (c["records"], c["value_size"], c["rows"], c["mode"], repeat)
                if paired_traces.setdefault(key, result["trace_sha256"]) != result["trace_sha256"]:
                    raise RuntimeError("paired range traces differ")
                row = flatten(run_id, repeat, seed, c, result)
                rows.append(row)
                common.write_csv(output/"raw.csv", rows)
                common.write_csv(output/"summary.csv", summaries(rows))
                with (output/"runs.jsonl").open("a") as f:
                    f.write(json.dumps(row)+"\n")
                manifest["completed_runs"] = len(rows)
                common.save(output/"manifest.json", manifest)
                print(json.dumps(dict(event="verified", run=run_id, qps=row["verified_qps"],
                                      mean_ms=row["local_mean_us"]/1000, window_s=row["window_s"])), flush=True)
        manifest["status"], manifest["current_phase"] = "complete", "complete"
        manifest["short_windows"] = [r["run_id"] for r in rows if r["window_s"] < 30]
        manifest["finished_utc"] = datetime.datetime.now(datetime.timezone.utc).isoformat()
        common.save(output/"manifest.json", manifest)
    except BaseException as exc:
        manifest["status"], manifest["error"] = "failed", repr(exc)
        common.save(output/"manifest.json", manifest)
        raise
    print(json.dumps(dict(event="complete", runs=len(rows),
                         queries=sum(r["queries"] for r in rows),
                         returned_records=sum(r["returned_records"] for r in rows))), flush=True)


if __name__ == "__main__":
    main()
