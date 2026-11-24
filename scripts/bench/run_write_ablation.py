#!/usr/bin/env python3
"""Paired SHA-256 write ablations, with isolated processes and full replay checks."""
import argparse
import csv
import datetime
import hashlib
import json
import math
import os
from pathlib import Path
import random
import shutil
import statistics
import subprocess
import tarfile
import time

from run_write import device_info

REPO = Path(__file__).resolve().parents[2]
SEEDS = [17, 29, 43, 71, 101]


def save(path, value):
    path.write_text(json.dumps(value, ensure_ascii=False, indent=2) + "\n")


def fingerprint():
    paths = [p for folder in ("cmd", "component", "disktable", "engine", "index", "internal", "memtable", "model")
             for p in (REPO / folder).rglob("*.go")]
    paths += [REPO / "go.mod", REPO / "go.sum", Path(__file__), Path(__file__).with_name("run_write.py"),
              Path(__file__).with_name("audit_write_ablation.py")]
    return {str(p.relative_to(REPO)): hashlib.sha256(p.read_bytes()).hexdigest() for p in sorted(paths)}


def matrix(pilot, tail_workload=False):
    if tail_workload:
        # Leave a nonempty tail in the saved checkpoint and include a bulk run.
        return [(32768 + 13 if pilot else 131072 + 13, batch, 128)
                for batch in (1, 4, 8, 32, 1000)]
    if pilot:
        return [(10000, 100, 128), (10000, 100, 4096)]
    return [(10000, 100, 128), (100000, 100, 128), (1000000, 100, 128),
            (100000, 100, 32), (100000, 100, 1024), (100000, 100, 4096),
            (10000, 100, 65536), (100000, 1000, 128), (100000, 1000, 4096),
            (100000, 1, 128)]


def csv_file(path, rows):
    with path.open("w", newline="") as output:
        writer = csv.DictWriter(output, fieldnames=list(rows[0]))
        writer.writeheader()
        writer.writerows(rows)


def summarize(output, rows, before, after):
    settings = json.loads((output / "manifest.json").read_text())
    results = []
    keys = sorted({(r["records"], r["batch"], r["value_size"]) for r in rows})
    for n, b, v in keys:
        groups = {variant: {r["seed"]: r for r in rows if
                  (r["records"], r["batch"], r["value_size"], r["variant"]) == (n, b, v, variant)}
                  for variant in ("before", "after")}
        common = sorted(groups["before"].keys() & groups["after"].keys())
        if not common:
            continue
        ratios = [groups["after"][s]["records_per_second"] / groups["before"][s]["records_per_second"] for s in common]
        mean = lambda variant, metric: statistics.mean(groups[variant][s][metric] for s in common)
        result = dict(records=n, batch=b, value_size=v, paired_runs=len(common),
                      before_rps=mean("before", "records_per_second"), after_rps=mean("after", "records_per_second"),
                      gain_pct=(statistics.mean(ratios) - 1) * 100,
                      gain_ci95_half_pct=(2.7764451051977987 * statistics.stdev(ratios) / math.sqrt(5) * 100
                                          if len(common) == 5 else None))
        for metric in ("allocated_bytes_per_record", "cpu_us_per_record", "peak_rss_mib", "batch_p95_us", "checkpoint_ms"):
            result["before_" + metric] = mean("before", metric)
            result["after_" + metric] = mean("after", metric)
        results.append(result)
    if not results:
        return
    csv_file(output / "summary.csv", results)
    lines = [f"# SHA-256 写入消融：{before} → {after}", "",
             "5个固定种子、独立进程、配对比较；每个库均在独立进程完成全部正文与可信根证明核验。",
             f"BMB 承诺版本 v{settings['bmb_versions']['before']} → v{settings['bmb_versions']['after']}。",
             f"吞吐包含最终Checkpoint；NoSync=false，逐批Sync={settings['sync_writes']}。CPU固定{settings['cpus']}，GOMAXPROCS=4。",
             "收益为各配对吞吐比的均值；区间为5个比值的95% t区间，不将批次样本当独立重复。", "",
             "| N | B | Value(B) | 配对数 | 前(条/s) | 后(条/s) | 收益±95%CI | 分配B/条(前→后) | CPU µs/条(前→后) |",
             "|---:|---:|---:|---:|---:|---:|---:|---:|---:|"]
    for r in results:
        ci = f" ± {r['gain_ci95_half_pct']:.2f}%" if r["gain_ci95_half_pct"] is not None else "（未满5对）"
        lines.append(f"| {r['records']:,} | {r['batch']} | {r['value_size']} | {r['paired_runs']} | "
                     f"{r['before_rps']:,.0f} | {r['after_rps']:,.0f} | {r['gain_pct']:+.2f}%{ci} | "
                     f"{r['before_allocated_bytes_per_record']:.1f}→{r['after_allocated_bytes_per_record']:.1f} | "
                     f"{r['before_cpu_us_per_record']:.2f}→{r['after_cpu_us_per_record']:.2f} |")
    lines += ["", "原始数据见raw.csv；各run保留write.json、verify.json、命令、日志及全部延迟样本。",
              "数据库仅在核验成功后由运行器清理；文件布局、内容摘要和根已在清理前比对。",
              "固定K=32768；不清除OS页缓存；SSD与操作系统共享。p99仅在批次数≥10000时可信。"]
    (output / "REPORT.md").write_text("\n".join(lines) + "\n")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--before-binary", type=Path)
    parser.add_argument("--before-source-archive", type=Path)
    parser.add_argument("--before", required=True, help="comma-separated optimization names, or none")
    parser.add_argument("--after", required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--database-root", type=Path, required=True)
    parser.add_argument("--cpus", default="8,10,12,14")
    parser.add_argument("--pilot", action="store_true")
    parser.add_argument("--tail-workload", action="store_true", help="compare frequent publication and complete-leaf writes")
    parser.add_argument("--compact-tail", action="store_true", help="build the after group with BMB v3")
    parser.add_argument("--sync-writes", action=argparse.BooleanOptionalAction, default=True,
                        help="wait for durable logs on each atomic batch")
    args = parser.parse_args()
    output, database = args.output.resolve(), args.database_root.resolve()
    if output.exists() or database.exists():
        raise RuntimeError("output and database root must be fresh paths")
    device = device_info(database.parent)
    if shutil.disk_usage(database.parent).free < (8 << 30):
        raise RuntimeError("less than 8GiB available")
    output.mkdir(parents=True)
    database.mkdir(parents=True)
    marker = database / ".write-ablation"
    marker.write_text(str(output) + "\n")
    binaries = {"before": (args.before_binary or args.binary).resolve(), "after": args.binary.resolve()}
    binary_hashes = {k: hashlib.sha256(v.read_bytes()).hexdigest() for k, v in binaries.items()}
    flags = {"before": args.before, "after": args.after}
    sources = fingerprint()
    seeds = SEEDS[:1] if args.pilot else SEEDS
    configs = matrix(args.pilot, args.tail_workload or args.compact_tail)
    versions = {"before": 2, "after": 3 if args.compact_tail else 2}
    manifest = dict(status="running", schema=1, started_utc=datetime.datetime.now(datetime.timezone.utc).isoformat(),
                    commit=subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=REPO, text=True).strip(),
                    binary_sha256=binary_hashes, binaries={k: str(v) for k, v in binaries.items()}, flags=flags,
                    source_sha256=sources, cpus=args.cpus, gomaxprocs=4, seeds=seeds, configs=configs,
                    sync_writes=args.sync_writes, bmb_versions=versions, device=device,
                    completed_runs=0, planned_runs=len(configs)*len(seeds)*2,
                    confidence_interval="paired throughput ratios; t(df=4) 95% CI with five seeds",
                    database_policy="remove only this run's created database after successful full verification")
    save(output / "manifest.json", manifest)
    go = shutil.which("go") or "/usr/local/go/bin/go"
    manifest["build_info"] = {name: subprocess.check_output([go, "version", "-m", str(path)], text=True)
                              for name, path in binaries.items()}
    manifest["child_environment"] = dict(GOMAXPROCS="4", GOGC="100", GOMEMLIMIT="off", GODEBUG=os.environ.get("GODEBUG"))
    if args.before_source_archive:
        source = args.before_source_archive.resolve()
        manifest["before_source_archive_sha256"] = hashlib.sha256(source.read_bytes()).hexdigest()
        shutil.copy2(source, output / "before-source.tar.gz")
    save(output / "manifest.json", manifest)
    with tarfile.open(output / "source.tar.gz", "w:gz") as archive:
        for relative in sources:
            archive.add(REPO / relative, arcname=relative)
    (output / "tracked.diff").write_text(subprocess.check_output(["git", "diff", "HEAD"], cwd=REPO, text=True))
    environment = dict(os.environ, GOMAXPROCS="4", GOGC="100", GOMEMLIMIT="off")
    rows, content, roots, main_roots = [], {}, {}, {}
    rng = random.Random(20261103)
    try:
        for seed in seeds:
            order = [(n, b, v, variant) for n, b, v in configs for variant in ("before", "after")]
            rng.shuffle(order)
            for n, batch, value, variant in order:
                if fingerprint() != sources:
                    raise RuntimeError("measurement sources changed during ablation")
                if hashlib.sha256(binaries[variant].read_bytes()).hexdigest() != binary_hashes[variant]:
                    raise RuntimeError("measurement binary changed")
                ident = f"s{seed}-{variant}-n{n}-b{batch}-v{value}"
                run = output / "runs" / ident
                run.mkdir(parents=True)
                db = database / ident
                commands = []
                build = ["taskset", "-c", args.cpus, str(binaries[variant]), "build", "-profile", "controlled",
                         "-records", str(n), "-batch", str(batch), "-value-size", str(value), "-seed", str(seed),
                         "-value-hash-workers", "4", "-write-optimizations", flags[variant],
                         "-dir", str(db), "-output", str(run / "write.json"),
                         f"-sync-writes={str(args.sync_writes).lower()}"]
                if versions[variant] == 3:
                    build += ["-bmb-version", "3"]
                verifier = binaries["after"] if args.compact_tail else binaries[variant]
                verify = ["taskset", "-c", args.cpus, str(verifier), "verify", "-input", str(run / "write.json"),
                          "-output", str(run / "verify.json")]
                print(json.dumps(dict(event="start", run=ident, completed=len(rows), total=manifest["planned_runs"])), flush=True)
                for phase, command in (("build", build), ("verify", verify)):
                    commands.append(command)
                    save(run / "commands.json", commands)
                    with (run / f"{phase}.log").open("w") as log:
                        subprocess.run(command, cwd=REPO, env=environment, stdout=log, stderr=subprocess.STDOUT,
                                       timeout=1800, check=True)
                result, check = [json.loads((run / fn).read_text()) for fn in ("write.json", "verify.json")]
                assert result["status"] == check["status"] == "success"
                assert result["state"]["Algorithm"] == 1
                version = result["state"]["ActiveState"]["Version"]
                assert version == versions[variant]
                assert result["accepted_records"] == check["verified_records"] == n
                assert result["root_hex"] == check["root_hex"]
                assert result["configuration"]["no_sync"] is False
                assert result["configuration"]["sync_writes"] == args.sync_writes
                expected_flags = sum({{"parallel": 1, "overlap": 2, "reuse": 4, "auth": 8}[name]
                                      for name in flags[variant].split(",") if name != "none"})
                if "write_optimizations" in result["configuration"]:
                    assert result["configuration"]["write_optimizations"] == expected_flags
                else:
                    assert variant == "before" and args.before_binary and flags[variant] == "none"
                    assert result["configuration"]["value_hash_workers"] == 1
                identity = (n, value, seed)
                assert content.setdefault(identity, check["content_sha256"]) == check["content_sha256"]
                assert roots.setdefault((*identity, version), result["root_hex"]) == result["root_hex"]
                if args.compact_tail:
                    component_roots = check["component_main_roots"]
                    assert len(component_roots) == n // 32768 + 1
                    assert main_roots.setdefault(identity, component_roots) == component_roots
                latency = result["batch_latency_ns"]
                assert Path(result["latency_file"]).stat().st_size == latency["count"] * 8
                resource, memory = result["resources_at_checkpoint"], result["go_memory"]
                row = dict(run_id=ident, variant=variant, seed=seed, records=n, batch=batch, value_size=value,
                           bmb_version=version,
                           optimizations=flags[variant], records_per_second=result["records_per_second"],
                           build_s=result["timing"]["build_ns"] / 1e9, checkpoint_ms=result["timing"]["checkpoint_ns"] / 1e6,
                           batch_p95_us=latency["p95"] / 1000, batch_p99_us=latency["p99"] / 1000,
                           p99_reliable=latency["p99_reliable"], allocated_bytes_per_record=memory["total_allocated_bytes"] / n,
                           cpu_us_per_record=(resource["user_cpu_ns"] + resource["system_cpu_ns"]) / n / 1000,
                           peak_rss_mib=resource["process_peak_rss_kib"] / 1024, gc_cycles=memory["gc_cycles"],
                           queue_wait_ms=result["after_stats"]["QueueWait"] / 1e6,
                           verified_records=n, root_hex=result["root_hex"], content_sha256=check["content_sha256"])
                rows.append(row)
                csv_file(output / "raw.csv", rows)
                summarize(output, rows, args.before, args.after)
                manifest["completed_runs"] = len(rows)
                save(output / "manifest.json", manifest)
                assert db.parent == database and marker.read_text().strip() == str(output)
                shutil.rmtree(db)
                print(json.dumps(dict(event="verified", run=ident, rps=row["records_per_second"])), flush=True)
                time.sleep(.1)
        assert len(rows) == manifest["planned_runs"]
        manifest["status"] = "complete"
        manifest["verified_records"] = sum(r["verified_records"] for r in rows)
    except BaseException as error:
        manifest["status"], manifest["error"] = "failed", repr(error)
        raise
    finally:
        manifest["finished_utc"] = datetime.datetime.now(datetime.timezone.utc).isoformat()
        save(output / "manifest.json", manifest)


if __name__ == "__main__":
    main()
