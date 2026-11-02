#!/usr/bin/env python3
"""Plot measured vlbench ingestion results; no embedded benchmark numbers."""

import argparse
import csv
import json
import os
from pathlib import Path

import matplotlib

matplotlib.use("Agg")
import matplotlib.pyplot as plt
from matplotlib.lines import Line2D
import numpy as np


BLUE, ORANGE = "#0072B2", "#D55E00"


def number(row, name):
    return float(row[name])


def select(rows, group):
    return [r for r in rows if group in r["groups"].split(",")]


def measured(ax, rows, x, y, scale=1, label=None, color=BLUE, marker="o", line="-"):
    rows = sorted(rows, key=lambda r: int(r[x]))
    ax.errorbar([int(r[x]) for r in rows],
                [number(r, y + "_mean") / scale for r in rows],
                yerr=[number(r, y + "_ci95_half") / scale for r in rows],
                label=label, color=color, marker=marker, linestyle=line,
                capsize=3, linewidth=1.3, markersize=4)


def finish(fig, output, name):
    fig.tight_layout(pad=1.3, w_pad=3.2)
    for extension in ("pdf", "svg", "png"):
        fig.savefig(output / f"{name}.{extension}", bbox_inches="tight", pad_inches=.14, dpi=180)
    plt.close(fig)


def figures(root, summary, raw):
    output = root / "figures"
    output.mkdir(exist_ok=True)
    plt.rcParams.update({
        "font.family": "DejaVu Sans", "font.size": 9,
        "axes.spines.top": False, "axes.spines.right": False,
        "pdf.fonttype": 42, "svg.fonttype": "none", "axes.grid": True,
        "grid.alpha": .18, "grid.linestyle": "--",
    })
    scale = select(summary, "E1a")
    defaults = select(summary, "D")
    fig, ax = plt.subplots(figsize=(4.5, 3))
    measured(ax, scale, "records", "records_per_second", 1000,
             "Controlled (K=32768)")
    measured(ax, defaults, "records", "records_per_second", 1000,
             "Engine defaults", ORANGE, "s", "none")
    ax.set_xscale("log")
    ax.set_ylim(bottom=0)
    ax.set_xlabel("Records, N")
    ax.set_ylabel("Durable ingestion (k records/s)")
    ax.legend(frameon=False, fontsize=8)
    finish(fig, output, "write_scale")

    batch = select(summary, "E1b")
    fig, axes = plt.subplots(1, 2, figsize=(7, 2.8))
    measured(axes[0], batch, "batch", "records_per_second", 1000)
    measured(axes[1], batch, "batch", "batch_p95_us")
    for ax in axes:
        ax.set_xscale("log")
        ax.set_xticks([1, 10, 100, 1000], ["1", "10", "100", "1000"])
        ax.set_xlabel("Records per batch")
    axes[0].set_ylim(bottom=0)
    axes[0].set_ylabel("Durable ingestion (k records/s)")
    axes[1].set_yscale("log")
    axes[1].set_ylabel("Mean per-run batch p95 (us)")
    finish(fig, output, "write_batch")

    values = select(summary, "E1c")
    fig, axes = plt.subplots(1, 2, figsize=(7, 2.8))
    measured(axes[0], values, "value_size", "records_per_second", 1000)
    measured(axes[1], values, "value_size", "logical_mib_per_second")
    for ax in axes:
        ax.set_xscale("log", base=2)
        ax.set_xticks([32, 128, 512, 1024, 4096], ["32", "128", "512", "1024", "4096"])
        ax.set_xlabel("Value size (bytes)")
        ax.set_ylim(bottom=0)
    axes[0].set_ylabel("Durable ingestion (k records/s)")
    axes[1].set_ylabel("Logical ingestion (MiB/s)")
    finish(fig, output, "write_valuesize")

    fig, ax = plt.subplots(figsize=(6.1, 3))
    positions, samples = [], []
    for group, n in enumerate((1000000, 10000000)):
        selected = sorted([r for r in raw if r["profile"] == "controlled"
                           and int(r["records"]) == n and int(r["batch"]) == 100
                           and int(r["value_size"]) == 128], key=lambda r: int(r["repeat"]))
        for i, run in enumerate(selected):
            path = Path(run["latency_file"])
            if not path.is_file():
                path = root / "runs" / run["run_id"] / "write.json.latencies.u64le"
            data = np.fromfile(path, dtype="<u8").astype(float) / 1000
            if len(data) != int(run["batch_count"]):
                raise ValueError("latency file is incomplete")
            positions.append(group * 6 + i + 1)
            samples.append(data)
    boxes = ax.boxplot(samples, positions=positions, widths=.55, whis=(5, 95),
                       showfliers=False, patch_artist=True,
                       medianprops={"color": "black", "linewidth": 1.2})
    for box in boxes["boxes"]:
        box.set_facecolor(BLUE)
        box.set_alpha(.35)
    ax.scatter(positions, [float(np.max(x)) for x in samples], color=ORANGE,
               marker="^", s=20, zorder=3)
    ax.set_yscale("log")
    ax.set_xticks([3, 9], ["N = 1,000,000", "N = 10,000,000"])
    ax.set_ylabel("AppendBatch response (us)")
    ax.set_xlabel("Five independent runs per scale")
    ax.legend(handles=[Line2D([], [], marker="^", color=ORANGE, linestyle="none",
                              label="Maximum batch response")],
              frameon=False, fontsize=8)
    finish(fig, output, "write_latency")
    (output / "plot_environment.json").write_text(json.dumps({
        "matplotlib": matplotlib.__version__, "numpy": np.__version__,
        "errorbars": "95% Student t interval across five independent run statistics",
        "boxplot": "box=Q1..Q3, line=median, whiskers=p5..p95, triangle=max; no pooled runs",
    }, indent=2) + "\n")


def estimate(row, metric, digits=0, divisor=1):
    mean = number(row, metric + "_mean") / divisor
    half = number(row, metric + "_ci95_half") / divisor
    return f"{mean:,.{digits}f} ± {half:,.{digits}f}"


def report(path, root, manifest, summary, raw):
    rel = Path(os.path.relpath(root, path.parent)).as_posix()

    def link(file):
        return f"{rel}/{file}"

    lines = [
        "# VLStore SSD 写入实验结果",
        "",
        "日期：2026-11-02。存储引擎基线：" + manifest["code_commit"] + "。",
        "所有结果来自真实engine的完整建库调用链；运行器、输入生成器、未提交修改和编译信息已归档。",
        "",
        f"共完成 {manifest['completed_runs']} 次正式独立进程试验，"
        f"写入并在新进程逐条核验 {sum(int(r['verified_records']) for r in raw):,} 条记录。"
        "试跑数据单独存放，不进入以下统计。",
        "",
        "## 环境与测量",
        "",
        "- CPU：Intel Xeon Gold 6240C；固定物理核 " + manifest["cpus"] + "，GOMAXPROCS=4。",
        "- SSD：INTEL SSDSC2KB96，ext4；数据库位于 " + manifest["database_root"] +
        "，sysfs 已确认 dm-0 → sda3 → sda、rotational=0。该 SSD 同时承载操作系统。",
        "- Go 1.24.0；SHA-256；单写者；ValueHashWorkers=1；NoSync=false。",
        "- 受控配置 C：K=32768、32MiB 内部页共享 LRU、无固定页、Flush 队列深度1。",
        "- 默认配置 D：64MiB 写缓冲、64MiB 读缓存、CacheTop、队列深度2；实际 K=507584。",
        "- 固定种子17/29/43/71/101，每轮随机化配置顺序；同一输入跨批次/配置核对内容摘要。",
        "- 吞吐分母为第一批写入开始到最终 Checkpoint 成功，包含输入供给、轮换、Flush、等待和同步。",
        "- Open、完整创建和 Close 另记。批次延迟表示 AppendBatch 响应，不是逐批耐久确认。",
        "- 吞吐显示均值 ± 95% t 区间（n=5、df=4）；下表批次分位数为各 run 分位数的中位数。",
        "- 峰值 RSS 是 getrusage 在 Checkpoint 后取得的进程前缀峰值，包括运行时与测量缓冲；不含独立核验进程。",
        "",
        "## E1a：规模",
        "",
        "| N | 完成写入 records/s | Tbuild 均值(s) | 批次p95(µs) | 批次p99(µs) | Checkpoint均值(ms) | 峰值RSS均值(MiB) |",
        "|---:|---:|---:|---:|---:|---:|---:|",
    ]
    scale = sorted(select(summary, "E1a"), key=lambda r: int(r["records"]))
    for r in scale:
        p99 = f"{number(r, 'batch_p99_us_median'):,.1f}" if r["p99_reliable"] == "True" else "样本不足"
        lines.append(
            f"| {int(r['records']):,} | {estimate(r, 'records_per_second')} | "
            f"{number(r, 'build_s_mean'):.4f} | {number(r, 'batch_p95_us_median'):,.1f} | "
            f"{p99} | {number(r, 'checkpoint_s_mean') * 1000:.2f} | "
            f"{number(r, 'peak_rss_mib_mean'):.1f} |")
    lines += ["", f"[规模曲线 PDF]({link('figures/write_scale.pdf')}) · "
              f"[SVG]({link('figures/write_scale.svg')})",
              "", "包含初始化的完整创建成本单列如下；Tcreate从Open开始到最终Checkpoint成功。",
              "", "| N | Topen均值(ms) | 完整创建 records/s |",
              "|---:|---:|---:|"]
    for r in scale:
        lines.append(f"| {int(r['records']):,} | {number(r, 'open_s_mean') * 1000:.2f} | "
                     f"{estimate(r, 'create_records_per_second')} |")
    lines += ["", "## E1b：批次", "",
              "固定 N=10^6、Value=128B。", "",
              "| 批次 | 每run批次数 | 完成写入 records/s | 批次p50(µs) | 批次p95(µs) |",
              "|---:|---:|---:|---:|---:|"]
    for r in sorted(select(summary, "E1b"), key=lambda r: int(r["batch"])):
        b = int(r["batch"])
        lines.append(
            f"| {b} | {(1000000 + b - 1) // b:,} | {estimate(r, 'records_per_second')} | "
            f"{number(r, 'batch_p50_us_median'):,.1f} | {number(r, 'batch_p95_us_median'):,.1f} |")
    lines += ["", f"[批次曲线 PDF]({link('figures/write_batch.pdf')})", "",
              "## E1c：正文", "", "固定 N=10^6、批次100。", "",
              "| Value(B) | 完成写入 records/s | Logical MiB/s | Checkpoint均值(ms) |",
              "|---:|---:|---:|---:|"]
    for r in sorted(select(summary, "E1c"), key=lambda r: int(r["value_size"])):
        lines.append(
            f"| {r['value_size']} | {estimate(r, 'records_per_second')} | "
            f"{estimate(r, 'logical_mib_per_second', 2)} | "
            f"{number(r, 'checkpoint_s_mean') * 1000:.2f} |")
    default = select(summary, "D")[0]
    controlled = next(r for r in scale if int(r["records"]) == 10000000)
    lines += ["", f"[正文曲线 PDF]({link('figures/write_valuesize.pdf')})", "",
              "## 默认配置参考", "",
              "N=10^7、批次100、Value=128B：", "",
              f"- 受控配置：{estimate(controlled, 'records_per_second')} records/s。",
              f"- 默认配置：{estimate(default, 'records_per_second')} records/s；"
              f"Checkpoint均值 {number(default, 'checkpoint_s_mean') * 1000:.2f}ms；"
              f"峰值RSS均值 {number(default, 'peak_rss_mib_mean'):.1f}MiB。",
              "",
              "两者改变了组件容量、缓存和队列，不是同预算算法对比；不能将差异归因于单一内部机制。",
              "", "## 分布、完整性与数据", "",
              f"[批次分布 PDF]({link('figures/write_latency.pdf')})。每个规模独立显示5个run；"
              "箱体为Q1–Q3，线为中位数，须为p5–p95，三角为最大响应。",
              "最大值与样本数一起保存，不将其当作p99。",
              "",
              "每次正式建库均显式 Checkpoint、成功 Close，再由新进程以预留根只读重开，"
              "分4096条块验证全局proof，并逐条核对键与确定性正文。文件长度同时按格式公式核对。"
              "核验耗时包含取数和oracle，仅用于正确性，不能作为客户端验证性能结果。",
              "",
              f"- [原始run统计 CSV]({link('raw.csv')})",
              f"- [聚合统计 CSV]({link('summary.csv')})",
              f"- [原始样本与聚合数值审计]({link('audit.json')})",
              f"- [环境与执行清单]({link('manifest.json')})",
              f"- [源码快照]({link('source.tar.gz')})",
              "",
              "每个run目录保留 write.json、verify.json、命令、退出日志及全部批次响应的u64 little-endian纳秒样本。"
              "数据库仍保存在上述SSD目录，供后续查询实验复用；/tmp为临时目录，应在清理或重启前迁移需要长期保留的数据。",
              "", "## 结论范围", "",
              "这批结果衡量单机同步持久化写入，未进行外部认证系统对照。"
              "没有将现有机器测量值与COLE论文的绝对数值直接比较。",
              "未修改CPU governor或驱逐OS页缓存；SSD承载操作系统，5次重复的误差区间用于呈现观测波动。"
              "归因于CPU、GC或设备瓶颈需要进一步诊断，不能仅凭吞吐曲线判断。",
              ""]
    path.write_text("\n".join(lines))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("results", type=Path)
    parser.add_argument("--report", type=Path)
    args = parser.parse_args()
    root = args.results.resolve()
    manifest = json.loads((root / "manifest.json").read_text())
    if manifest["status"] != "complete" or manifest["mode"] != "full":
        raise ValueError("only a completed formal suite can produce the paper report")
    with (root / "summary.csv").open() as f:
        summary = list(csv.DictReader(f))
    with (root / "raw.csv").open() as f:
        raw = list(csv.DictReader(f))
    if any(int(r["runs"]) != 5 for r in summary) or len(raw) != manifest["planned_runs"]:
        raise ValueError("formal samples are incomplete")
    figures(root, summary, raw)
    report(root / "REPORT.md", root, manifest, summary, raw)
    if args.report:
        report(args.report.resolve(), root, manifest, summary, raw)
    print(json.dumps({"figures": str(root / "figures"), "runs": len(raw)}))


if __name__ == "__main__":
    main()
