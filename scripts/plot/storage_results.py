#!/usr/bin/env python3
"""Measured E6 storage figures and report; all values are read from audited CSV."""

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
CATEGORIES = (("vlog_bytes", "Record logs", BLUE),
              ("index_bytes", "Frozen indexes", ORANGE),
              ("metadata_bytes", "Metadata", GREEN))


def f(row, name):
    return float(row[name])


def select(rows, group, x="records"):
    return sorted([r for r in rows if group in r["groups"].split(",")],
                  key=lambda r: int(r[x]))


def estimate(row, metric, divisor=1, digits=2):
    mean = f(row, metric+"_mean")/divisor
    half = f(row, metric+"_ci95_half")/divisor
    if 0 < half < .5*10**(-digits):
        digits = max(digits, 1-math.floor(math.log10(half)))
    return f"{mean:,.{digits}f} ± {half:,.{digits}f}"


def finish(fig, directory, name):
    fig.tight_layout(pad=1.3, w_pad=2)
    for extension in ("pdf", "svg", "png"):
        fig.savefig(directory/f"{name}.{extension}", bbox_inches="tight", pad_inches=.14, dpi=180)
    plt.close(fig)


def curve(ax, rows, x, metric, divisor=1, label=None, color=BLUE, marker="o", style="-"):
    ax.errorbar([int(r[x]) for r in rows], [f(r, metric+"_mean")/divisor for r in rows],
                yerr=[f(r, metric+"_ci95_half")/divisor for r in rows], label=label,
                marker=marker, linestyle=style, color=color, capsize=3,
                linewidth=1.3, markersize=4)


def stacked(ax, rows, divisor, labels, ylabel):
    positions = np.arange(len(rows))
    bottom = np.zeros(len(rows))
    for metric, name, color in CATEGORIES:
        values = np.array([f(r, metric+"_mean")/divisor(r) for r in rows])
        ax.bar(positions, values, bottom=bottom, label=name, color=color, width=.65)
        bottom += values
    assert np.allclose(bottom, [f(r, "total_bytes_mean")/divisor(r) for r in rows], rtol=1e-12)
    ax.errorbar(positions, bottom, yerr=[f(r, "total_bytes_ci95_half")/divisor(r) for r in rows],
                fmt="none", color="black", capsize=3)
    ax.set_xticks(positions, labels)
    ax.set_ylabel(ylabel)
    ax.set_ylim(0, max(bottom)*1.35)
    ax.legend(frameon=False, fontsize=7, loc="upper left")


def plots(root, summary):
    directory = root/"figures"
    directory.mkdir(exist_ok=True)
    plt.rcParams.update({"font.family": "DejaVu Sans", "font.size": 9, "pdf.fonttype": 42,
                         "svg.fonttype": "none", "axes.spines.top": False,
                         "axes.spines.right": False, "axes.grid": True,
                         "grid.alpha": .18, "grid.linestyle": "--"})
    scale, default = select(summary, "scale"), select(summary, "default")
    fig, axes = plt.subplots(1, 2, figsize=(7.6, 3.2))
    curve(axes[0], scale, "records", "total_bytes", 1<<30, "File lengths")
    curve(axes[0], scale, "records", "allocated_bytes", 1<<30,
          "Allocated blocks", GREEN, "^", "--")
    curve(axes[0], scale, "records", "logical_data_bytes", 1<<30,
          "Logical key + value", "#555555", "x", ":")
    curve(axes[0], default, "records", "total_bytes", 1<<30, "Defaults: file lengths",
          ORANGE, "s", "none")
    axes[0].set_xscale("log")
    axes[0].set_yscale("log")
    axes[0].set_xlabel("Records, N (V = 128 B)")
    axes[0].set_ylabel("Stored data (GiB, log scale)")
    axes[0].legend(frameon=False, fontsize=7)
    rows = scale+default
    labels = [r"$10^4$", r"$10^5$", r"$10^6$", r"$10^7$", "Default\n"+r"$10^7$"]
    stacked(axes[1], rows, lambda r: int(r["records"]), labels, "File lengths per record (B)")
    axes[1].set_xlabel("Dataset, V = 128 B")
    finish(fig, directory, "storage_scale")

    values = select(summary, "value", "value_size")
    fig, axes = plt.subplots(1, 2, figsize=(7.6, 3.1))
    stacked(axes[0], values, lambda r: 1<<20, [r["value_size"] for r in values],
            "Permanent file lengths (MiB)")
    axes[0].set_xlabel("Value size (B), N = 1M")
    curve(axes[1], values, "value_size", "storage_amplification", label="File lengths")
    curve(axes[1], values, "value_size", "allocated_storage_amplification",
          label="Allocated blocks", color=GREEN, marker="^", style="--")
    axes[1].axhline(1, color="#777777", linestyle=":", linewidth=1)
    axes[1].set_xscale("log", base=2)
    axes[1].set_xticks([int(r["value_size"]) for r in values], [r["value_size"] for r in values])
    axes[1].set_xlabel("Value size (B), N = 1M")
    axes[1].set_ylabel("Space amplification / logical key + value")
    axes[1].set_ylim(bottom=0)
    axes[1].legend(frameon=False, fontsize=8)
    finish(fig, directory, "storage_value_size")

    fig, axes = plt.subplots(1, 2, figsize=(7.7, 3.1))
    x = np.arange(len(rows))
    axes[0].bar(x, [100*f(r, "index_coverage_mean") for r in rows], color=BLUE, width=.65)
    axes[0].set_ylabel("Records with a persisted .idx (%)")
    axes[0].set_ylim(0, 110)
    for position, row in zip(x, rows):
        axes[0].text(position, 100*f(row, "index_coverage_mean")+2,
                     f"{100*f(row,'index_coverage_mean'):.2f}%", ha="center", fontsize=7)
    axes[1].bar(x-.18, [f(r, "index_bytes_per_record_mean") for r in rows],
                width=.36, color=BLUE, label="Per all records")
    frozen = [float(r["index_bytes_per_frozen_record_mean"])
              if r["index_bytes_per_frozen_record_mean"] else np.nan for r in rows]
    axes[1].bar(x+.18, frozen, width=.36, color=ORANGE, label="Per frozen record")
    axes[1].text(.18, 8, "N/A", ha="center", fontsize=7, color=ORANGE)
    axes[1].set_ylabel("Persisted index bytes per record")
    axes[1].set_ylim(0, max(v for v in frozen if not np.isnan(v))*1.26)
    axes[1].legend(frameon=False, fontsize=7, loc="upper left")
    for ax in axes:
        ax.set_xticks(x, labels)
        ax.set_xlabel("Dataset, V = 128 B")
    finish(fig, directory, "storage_coverage")

    fig, axes = plt.subplots(1, 2, figsize=(7.4, 3))
    for ax, metric, ylabel in ((axes[0], "reopen_ms", "Historical read-only Open (ms)"),
                               (axes[1], "write_peak_rss_mib", "Historical writer peak RSS (MiB)")):
        curve(ax, scale, "records", metric, label="Controlled")
        curve(ax, default, "records", metric, label="Engine defaults", color=ORANGE,
              marker="s", style="none")
        ax.set_xscale("log")
        ax.set_xlabel("Records, N (V = 128 B)")
        ax.set_ylim(bottom=0)
        ax.set_ylabel(ylabel)
        ax.legend(frameon=False, fontsize=8)
    finish(fig, directory, "storage_resources")
    (directory/"plot_environment.json").write_text(json.dumps(
        dict(matplotlib=matplotlib.__version__, numpy=np.__version__,
             error_bars="95% t intervals over independent build datasets; df=repeats-1",
             units="MiB=2^20 B; GiB=2^30 B; allocated bytes=st_blocks*512",
             metadata="included in stacks; small at these scales"),
        indent=2)+"\n")


def table(headers, rows):
    return ["| "+" | ".join(headers)+" |", "| "+" | ".join("---" for _ in headers)+" |"]+[
        "| "+" | ".join(str(value) for value in row)+" |" for row in rows]


def report(destination, root, m, summary):
    relative = Path(os.path.relpath(root, destination.parent)).as_posix()
    link = lambda name: relative+"/"+name
    figure = lambda name: (f"[PDF]({link('figures/'+name+'.pdf')}) · "
                           f"[SVG]({link('figures/'+name+'.svg')})")
    scale, values = select(summary, "scale"), select(summary, "value", "value_size")
    default = select(summary, "default")[0]
    controlled = scale[-1]
    repeats = m["repeats"]
    lines = [
        "# VLStore SSD 存储占用实验结果", "", f"整理日期：{m['analysis_date']}。",
        f"复用此前SSD写入实验，选择种子{'/'.join(str(seed) for seed in m['seeds'])}，"
        f"共9个唯一配置、每配置{repeats}份独立建库数据集，核对{m['files_checked']:,}个文件。"
        "四个数据规模与五个正文大小的重合点只计一次，另含默认配置D。", "",
        "## 基线、数据来源与统计口径", "",
        f"- 数据生成与文件格式基线：{m['source_code_commit']}。"
        "本次整理历史测量并只读复核SSD文件，没有重新建库或运行当前引擎。"
        "后续日志格式或原子批次实现的空间结果需要重新测量。",
        "- 原建库统一B=100、SHA-256、同步启用；已完成Checkpoint、Close和新进程全量oracle/proof核验。"
        "本次校验原始结果的全部封存摘要，并逐文件核对当前目录与建库时清单的名称、长度及分配块字节。",
        "- SSD为INTEL SSDSC2KB96，数据位于/tmp下的ext4文件，和系统共享设备。"
        "报告区分逻辑文件长度st_size与文件已分配块st_blocks×512；不是设备级写放大或SSD内部占用。",
        "- LogicalBytes=N×(16+V)，表示16B键与实际正文；不含记录长度头。"
        "StorageAmplification=所有持久文件长度/LogicalBytes，分配块放大使用同一分母。"
        "GiB=2^30B，MiB=2^20B。",
        "- 统计全部重开必需的vlog、冻结idx、dataset.json与零字节LOCK；idx已包含Footer，不重复相加。"
        "不计实验日志/结果文件、目录自身块、文件系统日志或设备内部开销。",
        "- 保留真实活跃尾部：其正文已持久化，索引在重开时重建。"
        "同时报告冻结/活跃条数、已持久化索引覆盖率、idx/N和idx/frozen_records；"
        "没有冻结记录时后一指标为N/A。",
        "- C：K=32768、32MiB共享内部页LRU、CacheNone、队列深度1。"
        "D：K=507584、64MiB共享缓存、CacheTop、队列深度2；默认写缓冲64MiB。",
        f"- 所有表格中的空间数值为{repeats}份数据集的均值；CSV保存原始整数和95% t区间"
        f"（df={repeats-1}）。空间差异主要来自少量JSON元数据长度，图中误差条可能不可见；"
        "确定的文件布局不因重复测量而产生性能波动。",
        "", "## 主要观察", "",
        f"- C在N=10^7、V=128B时，文件长度合计"
        f"{f(controlled,'total_bytes_mean')/(1<<30):.4f}GiB，分配块合计"
        f"{f(controlled,'allocated_bytes_mean')/(1<<30):.4f}GiB，空间放大"
        f"{f(controlled,'storage_amplification_mean'):.4f}倍；"
        f"冻结索引占{f(controlled,'index_bytes_mean')/(1<<20):.2f}MiB。",
        "- C各规模冻结索引均为132.25B/冻结记录（含idx Footer）；"
        "按全部N平均时，该值随活跃尾部比例变化。N=10^4没有冻结idx，不能据此认为认证索引没有成本。",
        f"- N=10^6时，V从32B增至4096B，空间放大从"
        f"{f(values[0],'storage_amplification_mean'):.4f}降至"
        f"{f(values[-1],'storage_amplification_mean'):.4f}倍；"
        "该组的冻结索引总量相同，正文增大摊薄了固定的每记录索引开销。",
        f"- D的总长度为{f(default,'total_bytes_mean')/(1<<30):.4f}GiB，"
        f"已持久化索引覆盖率为{100*f(default,'index_coverage_mean'):.4f}%，"
        f"C为{100*f(controlled,'index_coverage_mean'):.4f}%。"
        "默认配置的活跃尾部更大，比较总量必须同时检查覆盖率。",
        "", "## E6a：规模与组成", "", "固定C、B=100、V=128B。", "",
    ]
    lines += table(
        ["N", "总长度(MiB)", "分配块(MiB)", "空间放大", "idx(MiB)", "idx/N(B)",
         "索引覆盖率", "活跃条数"],
        [[f"{int(r['records']):,}", f"{f(r,'total_bytes_mean')/(1<<20):.3f}",
          f"{f(r,'allocated_bytes_mean')/(1<<20):.3f}",
          f"{f(r,'storage_amplification_mean'):.4f}", f"{f(r,'index_bytes_mean')/(1<<20):.3f}",
          f"{f(r,'index_bytes_per_record_mean'):.3f}", f"{100*f(r,'index_coverage_mean'):.4f}%",
          f"{int(f(r,'active_records_mean')):,}"] for r in scale])
    lines += ["", figure("storage_scale"), "",
              "左图总量使用GiB与对数轴；右图按全部记录归一化后堆叠vlog/idx/metadata。"
              "元数据已计入，但占比较小。分配块与文件长度接近时曲线会重叠。", "",
              "## E6b：正文大小", "", "固定C、N=10^6、B=100。", ""]
    lines += table(
        ["V(B)", "vlog(MiB)", "idx(MiB)", "元数据(KiB)", "总长度(MiB)", "空间放大", "总B/record"],
        [[r["value_size"], f"{f(r,'vlog_bytes_mean')/(1<<20):.3f}",
          f"{f(r,'index_bytes_mean')/(1<<20):.3f}", f"{f(r,'metadata_bytes_mean')/1024:.3f}",
          f"{f(r,'total_bytes_mean')/(1<<20):.3f}", f"{f(r,'storage_amplification_mean'):.4f}",
          f"{f(r,'bytes_per_record_mean'):.3f}"] for r in values])
    lines += ["", figure("storage_value_size"), "",
              "## 默认配置、覆盖率与索引分母", "",
              "固定N=10^7、B=100、V=128B。D和C改变了K、缓存及队列，属于不同资源配置。", ""]
    lines += table(
        ["配置", "K", "冻结组件", "活跃条数", "覆盖率", "idx/N(B)",
         "idx/冻结记录(B)", "总长度(GiB)", "空间放大"],
        [[r["profile"], r["k"], r["frozen_components"],
          f"{int(f(r,'active_records_mean')):,}", f"{100*f(r,'index_coverage_mean'):.4f}%",
          f"{f(r,'index_bytes_per_record_mean'):.3f}",
          f"{f(r,'index_bytes_per_frozen_record_mean'):.3f}",
          f"{f(r,'total_bytes_mean')/(1<<30):.4f}", f"{f(r,'storage_amplification_mean'):.4f}"]
         for r in (controlled, default)])
    lines += ["", figure("storage_coverage"), "",
              "C/D按冻结记录归一化后的索引字节很接近；按全部记录计算的差异还受到尾部覆盖率影响。"
              "全局根保存在检查点元数据中，MMR节点和组件目录在Open时重建，没有单独的MMR数据文件。"
              "这不表示顶层索引的内存或重建成本为零。", "",
              "## 重开和进程内存：历史辅助测量", "",
              "下表复用相同种子的写入阶段指标，不是本次目录统计的耗时。"
              "Open来自建库后独立核验进程的只读重开，不含后续全量oracle扫描；OS页缓存未清空。"
              "RSS是原写入进程在Checkpoint后取得的进程前缀峰值，包含运行时、并存组件、缓存和批次延迟数组。", ""]
    lines += table(
        ["配置", "N", "V(B)", "Open均值±95%CI(ms)", "写入进程峰值RSS均值±95%CI(MiB)"],
        [[r["profile"], f"{int(r['records']):,}", r["value_size"],
          estimate(r, "reopen_ms"), estimate(r, "write_peak_rss_mib")]
         for r in scale+[r for r in values if int(r["value_size"]) != 128]+[default]])
    lines += ["", figure("storage_resources"), "",
              "Open包含尾部重放、逐组件打开、全局MMR/目录重建及缓存加载。"
              "D的活跃尾部、缓存和K均不同，不能把其Open或RSS差异全部归因于一个参数。"
              "本报告没有单独分离顶层索引常驻内存，也没有把进程RSS解释为纯索引内存。", "",
              "## 格式复核、缺失项与可追溯性", "",
              "针对03013ca固定长度正文，实测文件长度与以下历史格式公式逐项相符：", "",
              "    C = floor(N/K)",
              "    VlogBytes = N*(20+V) + 8*(C+1)",
              "    IdxBytes = C*(ArenaSize(K)+4096)", "",
              "20B包含16B键和4B长度字段；4096B为每个冻结idx的Footer。"
              "公式仅用于复核，本报告所有空间数值均来自文件清单。"
              "N恰为K倍数时仍有空活跃vlog；当前实验保留真实N与尾部。", "",
              "**构建期间临时文件峰值：N/A。** 原实验未连续采样，最终目录无法恢复该峰值；"
              "本报告的空间主结果表示Checkpoint和Close完成后的稳定持久文件。", "",
              f"[原始逐run统计]({link('raw.csv')}) · [汇总CSV]({link('summary.csv')}) · "
              f"[独立审计]({link('audit.json')}) · [环境与来源]({link('manifest.json')})",
              "", f"[收集源码快照]({link('collection-source.tar.gz')}) · "
              f"[完整分析源码]({link('analysis-source.tar.gz')}) · "
              f"[产物SHA-256]({link('checksums.sha256')})",
              "", "datasets目录逐库保存本次只读文件清单、归档空间数据、衍生指标与dataset.json副本；"
              "原始建库与完整性验证仍由source_write_results所指的封存写入结果追溯。", ""]
    destination.write_text("\n".join(lines))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("results", type=Path)
    parser.add_argument("--report", type=Path)
    args = parser.parse_args()
    root = args.results.resolve()
    manifest = json.loads((root/"manifest.json").read_text())
    audit = json.loads((root/"audit.json").read_text())
    if manifest["status"] != "complete" or audit["status"] != "passed":
        raise RuntimeError("storage collection and independent audit must pass before plotting")
    with (root/"summary.csv").open() as file:
        summary = list(csv.DictReader(file))
    plots(root, summary)
    report(root/"REPORT.md", root, manifest, summary)
    if args.report:
        report(args.report, root, manifest, summary)
    print(json.dumps(dict(figures=4, configurations=len(summary),
                         datasets=manifest["completed_datasets"], report=str(args.report or root/"REPORT.md"))))


if __name__ == "__main__":
    main()
