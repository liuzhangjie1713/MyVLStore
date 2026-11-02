#!/usr/bin/env python3
"""Measured E2 figures and report from the point-query suite."""

import argparse
import csv
import json
import math
import os
from pathlib import Path

import matplotlib

matplotlib.use("Agg")
import matplotlib.pyplot as plt
import numpy as np

BLUE, ORANGE, GREEN = "#0072B2", "#D55E00", "#009E73"
CLASSES = ["uniform", "frozen", "active", "inside_miss", "gap_miss", "outside_miss"]
CLASS_NAMES = ["Uniform hit", "Frozen hit", "Active hit", "Internal miss", "Component gap", "Outside bounds"]


def f(row, key):
    return float(row[key])


def estimate(row, key, digits=2, divisor=1):
    mean=f(row,key+"_mean")/divisor
    half=f(row,key+"_ci95_half")/divisor
    if 0<half<.5*10**(-digits):
        digits=max(digits,1-math.floor(math.log10(half)))
    return f"{mean:,.{digits}f} ± {half:,.{digits}f}"


def finish(fig, root, name):
    fig.tight_layout(pad=1.3, w_pad=3)
    for extension in ("pdf", "svg", "png"):
        fig.savefig(root / f"{name}.{extension}", bbox_inches="tight", pad_inches=.14, dpi=180)
    plt.close(fig)


def line(ax, rows, metric, divisor=1, color=BLUE, marker="o", label=None, style="-"):
    rows = sorted(rows, key=lambda r: int(r["records"]))
    ax.errorbar([int(r["records"]) for r in rows],
                [f(r, metric + "_mean") / divisor for r in rows],
                yerr=[f(r, metric + "_ci95_half") / divisor for r in rows],
                marker=marker, linestyle=style, color=color, label=label,
                markersize=4, capsize=3, linewidth=1.3)


def plots(root, summary):
    figures = root / "figures"
    figures.mkdir(exist_ok=True)
    plt.rcParams.update({
        "font.family": "DejaVu Sans", "font.size": 9, "pdf.fonttype": 42,
        "svg.fonttype": "none", "axes.spines.top": False, "axes.spines.right": False,
        "axes.grid": True, "grid.alpha": .18, "grid.linestyle": "--",
    })
    scale = [r for r in summary if r["group"] == "scale"]
    default = [r for r in summary if r["group"] == "default"]
    fig, axes = plt.subplots(1, 2, figsize=(7.1, 2.9))
    line(axes[0], scale, "verified_qps", 1000, label="Controlled")
    line(axes[0], default, "verified_qps", 1000, color=ORANGE, marker="s",
         label="Engine defaults", style="none")
    line(axes[1], scale, "local_p50_us", label="Controlled p50")
    line(axes[1], scale, "local_p99_us", color=GREEN, marker="^", label="Controlled p99")
    line(axes[1], default, "local_p50_us", color=ORANGE, marker="s",
         label="Default p50", style="none")
    for ax in axes:
        ax.set_xscale("log")
        ax.set_xlabel("Records, N")
        ax.set_ylim(bottom=0)
        ax.legend(frameon=False, fontsize=7)
    axes[0].set_ylabel("Verified throughput (k queries/s)")
    axes[1].set_ylabel("Local verified latency (us)")
    finish(fig, figures, "point_scale")

    ordered = sorted(scale, key=lambda r: int(r["records"])) + default
    x = np.arange(len(ordered))
    bottom = np.zeros(len(ordered))
    fig, ax = plt.subplots(figsize=(5.3, 3.1))
    for metric, label, color in (("query_mean_us", "Query + proof", BLUE),
                                 ("codec_mean_us", "Encode + decode", ORANGE),
                                 ("verify_mean_us", "Client verify", GREEN)):
        values = np.array([f(r, metric + "_mean") for r in ordered])
        ax.bar(x, values, bottom=bottom, label=label, color=color, width=.65)
        bottom += values
    if not np.allclose(bottom, [f(r, "local_mean_us_mean") for r in ordered], rtol=1e-10):
        raise ValueError("stage means disagree with direct local time")
    ax.errorbar(x, bottom, yerr=[f(r, "local_mean_us_ci95_half") for r in ordered],
                fmt="none", color="black", capsize=3)
    ax.set_xticks(x, [r"$10^4$", r"$10^5$", r"$10^6$", r"$10^7$", "Default\n"+r"$10^7$"])
    ax.set_ylabel("Mean local verified latency (us)")
    ax.set_xlabel("Dataset")
    ax.legend(frameon=False, fontsize=8, ncol=3, loc="upper left")
    ax.set_ylim(0, max(bottom) * 1.24)
    finish(fig, figures, "point_breakdown")

    fig, ax = plt.subplots(figsize=(4.6, 3))
    line(ax, scale, "proof_encoded_bytes", 1024, label="Proof")
    line(ax, scale, "response_bytes", 1024, color=GREEN, marker="^", label="Full response")
    line(ax, default, "proof_encoded_bytes", 1024, color=ORANGE, marker="s",
         label="Default proof", style="none")
    ax.set_xscale("log")
    ax.set_ylim(bottom=0)
    ax.set_xlabel("Records, N")
    ax.set_ylabel("Encoded bytes (KiB)")
    ax.legend(frameon=False, fontsize=8)
    finish(fig, figures, "point_proof")

    groups = {r["query_class"]: r for r in summary
              if r["profile"] == "controlled" and int(r["records"]) == 10000000}
    classes = [groups[c] for c in CLASSES]
    fig, axes = plt.subplots(1, 2, figsize=(7.4, 3.3))
    x = np.arange(len(classes))
    axes[0].bar(x, [f(r, "local_mean_us_mean") for r in classes], color=BLUE,
                yerr=[f(r, "local_mean_us_ci95_half") for r in classes], capsize=3)
    axes[0].set_ylabel("Mean local verified latency (us)")
    axes[1].bar(x-.18, [f(r, "proof_encoded_bytes_mean") for r in classes],
                width=.36, color=BLUE, label="Proof")
    axes[1].bar(x+.18, [f(r, "response_bytes_mean") for r in classes],
                width=.36, color=GREEN, label="Full response")
    axes[1].set_yscale("log")
    axes[1].set_ylabel("Encoded bytes (log scale)")
    axes[1].legend(frameon=False, fontsize=8)
    for ax in axes:
        ax.set_xticks(x, CLASS_NAMES, rotation=35, ha="right", fontsize=7)
    finish(fig, figures, "point_classes")
    (figures / "plot_environment.json").write_text(json.dumps({
        "matplotlib": matplotlib.__version__, "numpy": np.__version__,
        "error_bars": "95% t interval across five independent run statistics",
        "histogram": "quantile upper bounds, <=0.390625% relative quantization error",
    }, indent=2) + "\n")


def report(destination, root, manifest, summary, raw):
    rel = Path(os.path.relpath(root, destination.parent)).as_posix()

    def link(name):
        return f"{rel}/{name}"

    scale = sorted([r for r in summary if r["group"] == "scale"], key=lambda r: int(r["records"]))
    default = next(r for r in summary if r["group"] == "default")
    total = sum(int(r["queries"]) for r in raw)
    minimum = min(float(r["window_s"]) for r in raw)
    maximum = max(float(r["window_s"]) for r in raw)
    environment=json.loads((root/"environment.json").read_text()) if (root/"environment.json").exists() else {}
    mem_total=next((float(s.split()[1])/1048576 for s in environment.get("meminfo","").splitlines()
                    if s.startswith("MemTotal:")),None)
    lines = [
        "# VLStore SSD 点查询实验结果", "", "日期：2026-11-02。",
        f"完成50次正式独立进程测量，共验证 {total:,} 次查询；复用上一阶段已完整核验的SSD数据集。",
        "", "## 测量口径", "",
        "- 存储引擎基线：" + manifest["code_commit"] + "；点查运行器、codec和输入轨迹源码见归档。",
        "- SSD：INTEL SSDSC2KB96，/tmp下的ext4文件；固定物理核8/10/12/14、GOMAXPROCS=4、SHA-256、单请求串行。",
        f"- Go 1.24.0；系统MemTotal约{mem_total:.2f}GiB；完整软件、内存及构建信息见environment.json。"
        if mem_total is not None else "- Go与进程环境信息见environment.json。",
        "- 受控配置：K=32768、32MiB共享内部页LRU、CacheNone；默认参考：K=507584、64MiB共享缓存、CacheTop。",
        "- 正文128B；真实ProveGet读取正文并生成proof，响应编码/解码后以预留根调用独立VerifyGet；没有预计算正文哈希替代验证。",
        "- 完整调用链Tlocal覆盖查询、响应编解码和验证；verified QPS以整个测量窗口为分母，包含驱动与指标采集。",
        "- VLPQ v1二进制响应使用大端整数，含307B全局State、实际记录和完整proof；不包含网络传输。",
        "- 先预热10000次，OS页缓存保持自然状态；这是单机预热文件路径结果，不是冷SSD随机读结果。",
        f"- 两轮短试跑后固定请求数，每配置5个独立进程；实际窗口 {minimum:.2f}–{maximum:.2f} 秒。",
        "- 同一N与查询类别的不同配置及各次重复使用相同请求数；C/D均匀命中共享配对轨迹。",
        "- 每个请求记录查询、编码、解码、编解码合计、验证、整体6项耗时的直方图；分位数为桶上界，量化误差不超过0.390625%。均值和计数不做量化。",
        "- 均值±95% t区间以5次run为单位；表中p50/p95/p99为各run对应分位数的中位数。",
        "- 每1024次查询保留一条诊断记录；所有分位数来自覆盖全部请求的直方图，不来自诊断采样。",
        "- CPU时间通过另一轮固定100000请求的回放测量；验证输入按256条预备并解码，预备成本不计入验证CPU。",
        "", "## E2a：全局均匀命中", "",
        "| N | 每run请求数 | verified QPS | Tlocal均值(µs) | p50(µs) | p95(µs) | p99(µs) |",
        "|---:|---:|---:|---:|---:|---:|---:|",
    ]
    for r in scale:
        lines.append(f"| {int(r['records']):,} | {int(r['queries_per_run']):,} | "
                     f"{estimate(r, 'verified_qps', 0)} | {estimate(r, 'local_mean_us')} | "
                     f"{f(r, 'local_p50_us_median'):.2f} | {f(r, 'local_p95_us_median'):.2f} | "
                     f"{f(r, 'local_p99_us_median'):.2f} |")
    lines += ["", f"[规模曲线 PDF]({link('figures/point_scale.pdf')}) · "
              f"[SVG]({link('figures/point_scale.svg')})",
              "", "图中分位数曲线显示5个run对应分位数的均值与95% t区间；表中分位数使用其中位数。",
              "", "N=10^4不足一个满组件，索引全部处于重建的活跃内存组件。"
              "其他规模仍保留真实活跃尾部，不能将这条曲线视为全部命中磁盘索引的扩展性。",
              "", "## 查询、编解码与验证", "",
              "| N | 查询+proof均值(µs) | 编解码均值(µs) | 验证均值(µs) | Proof实际编码(B) | 完整响应(B) |",
              "|---:|---:|---:|---:|---:|---:|"]
    for r in scale:
        lines.append(f"| {int(r['records']):,} | {estimate(r,'query_mean_us')} | "
                     f"{estimate(r,'codec_mean_us')} | {estimate(r,'verify_mean_us')} | "
                     f"{f(r,'proof_encoded_bytes_mean'):.1f} | {f(r,'response_bytes_mean'):.1f} |")
    lines += ["", f"[均值分解 PDF]({link('figures/point_breakdown.pdf')}) · "
              f"[Proof大小 PDF]({link('figures/point_proof.pdf')})",
              "", "分解图叠加同一请求集合的均值；整体分位数从Tlocal直接计算。"
              "Proof字节包含组件State、邻居和MMR材料，外层307B全局State另计入完整响应。",
              f"千万条均匀命中组中，客户端完整验证占Tlocal均值约"
              f"{f(scale[-1],'verify_mean_us_mean')/f(scale[-1],'local_mean_us_mean')*100:.1f}%。"
              "该比例描述当前实现的成本分配，不单独证明具体内部机制的因果影响。",
              "", "## E2b：访问类别", "",
              "固定受控配置N=10^7。", "",
              "| 类别 | verified QPS | Tlocal均值(µs) | p99(µs) | Proof(B) | 完整响应(B) |",
              "|---|---:|---:|---:|---:|---:|"]
    classes = {r["query_class"]: r for r in summary
               if r["profile"] == "controlled" and int(r["records"]) == 10000000}
    cn = ["均匀命中", "冻结组件命中", "活跃尾部命中", "组件内部缺键", "冻结组件之间缺键", "全局范围外缺键"]
    for c, name in zip(CLASSES, cn):
        r = classes[c]
        lines.append(f"| {name} | {estimate(r,'verified_qps',0)} | {estimate(r,'local_mean_us')} | "
                     f"{f(r,'local_p99_us_median'):.2f} | {f(r,'proof_encoded_bytes_mean'):.1f} | "
                     f"{f(r,'response_bytes_mean'):.1f} |")
    lines += ["", f"[类别曲线 PDF]({link('figures/point_classes.pdf')})", "",
              "冻结组件之间的缺键只选择冻结/冻结边界，避免混入冻结/活跃边界的全局State快速路径。"
              "活跃尾部5760条，在该数据集上属于Main；没有把它称为Buffer专用实验。"
              "命中与缺键分别报告，不混合成总体吞吐。",
              "", "## 默认配置参考与CPU回放", "",
              f"N=10^7默认配置：{estimate(default,'verified_qps',0)} QPS；"
              f"Tlocal均值 {estimate(default,'local_mean_us')}µs；"
              f"Proof {f(default,'proof_encoded_bytes_mean'):.1f}B。",
              "默认与受控配置的K、缓存及活跃尾部比例不同，差异不作为同预算或单因素因果结论。",
              "", "| N | 查询CPU(µs/request) | 完整验证CPU(µs/request) |",
              "|---:|---:|---:|"]
    for r in scale:
        lines.append(f"| {int(r['records']):,} | {estimate(r,'cpu_query_us')} | {estimate(r,'cpu_verify_us')} |")
    clock = [float(r["clock_chain_mean_ns"]) for r in raw]
    lines += ["", f"5次取时的空调用链控制均值在各run为 {min(clock):.1f}–{max(clock):.1f}ns；"
              "主测量保留实际取时开销，没有事后扣减。",
              "CPU回放与墙钟测量分别保存；进程CPU可包含GC和内核工作，不能将二者直接等同。",
              "", "## 原始数据与复现", "",
              f"- [每run原始统计]({link('raw.csv')})",
              f"- [聚合统计]({link('summary.csv')})",
              f"- [请求数校准]({link('calibration.json')})",
              f"- [环境与执行清单]({link('manifest.json')})",
              f"- [进程与编译环境]({link('environment.json')})",
              f"- [采样/直方图审计]({link('audit.json')})",
              f"- [源码快照]({link('source.tar.gz')})",
              "",
              "每个run保存point.json、全部阶段的稀疏直方图、命令、日志和80B一条的u64le诊断样本。"
              "记录轨迹版本、种子、长度与SHA-256；测量前后核对数据库文件大小、mtime与manifest摘要，确保只读。",
              "", "## 结论范围", "",
              "结果仅覆盖单机串行可信点查和当前缓存条件。没有外部系统对照，也未测网络、并发负载或冷盘访问。"
              "范围查询另行开展；本次proof和验证结果来自同一批点查请求。",
              ""]
    destination.write_text("\n".join(lines))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("results", type=Path)
    parser.add_argument("--report", type=Path)
    args = parser.parse_args()
    root = args.results.resolve()
    manifest = json.loads((root / "manifest.json").read_text())
    if manifest["status"] != "complete" or manifest["completed_runs"] != 50:
        raise ValueError("point suite is not complete")
    with (root / "summary.csv").open() as file:
        summary = list(csv.DictReader(file))
    with (root / "raw.csv").open() as file:
        raw = list(csv.DictReader(file))
    if len(summary) != 10 or len(raw) != 50 or any(int(r["runs"]) != 5 for r in summary):
        raise ValueError("independent repeats are incomplete")
    plots(root, summary)
    report(root / "REPORT.md", root, manifest, summary, raw)
    if args.report:
        report(args.report.resolve(), root, manifest, summary, raw)
    print(json.dumps({"figures": str(root / "figures"), "runs": len(raw)}))


if __name__ == "__main__":
    main()
