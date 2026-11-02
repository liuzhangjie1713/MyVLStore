#!/usr/bin/env python3
"""Generate publication figures and the E3 report from measured range results."""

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
COLORS = (BLUE, ORANGE, GREEN)


def f(row, key):
    return float(row[key])


def select(summary, group):
    return [r for r in summary if group in r["groups"].split(",")]


def estimate(row, key, digits=2, divisor=1):
    mean = f(row, key+"_mean")/divisor
    half = f(row, key+"_ci95_half")/divisor
    if 0 < half < .5*10**(-digits):
        digits = max(digits, 1-math.floor(math.log10(half)))
    return f"{mean:,.{digits}f} ± {half:,.{digits}f}"


def finish(fig, root, name):
    fig.tight_layout(pad=1.3, w_pad=2)
    for extension in ("pdf", "svg", "png"):
        fig.savefig(root/f"{name}.{extension}", bbox_inches="tight", pad_inches=.14, dpi=180)
    plt.close(fig)


def line(ax, rows, xkey, metric, divisor=1, label=None, color=BLUE, marker="o", linestyle="-"):
    rows = sorted(rows, key=lambda r: int(r[xkey]))
    ax.errorbar([int(r[xkey]) for r in rows], [f(r, metric+"_mean")/divisor for r in rows],
                yerr=[f(r, metric+"_ci95_half")/divisor for r in rows], label=label,
                color=color, marker=marker, linestyle=linestyle, capsize=3,
                markersize=4, linewidth=1.3)


def breakdown(ax, rows, labels):
    x = np.arange(len(rows))
    bottom = np.zeros(len(rows))
    for metric, label, color in zip(("query_mean_us", "codec_mean_us", "verify_mean_us"),
                                    ("Query + proof", "Encode + decode", "Client verify"), COLORS):
        values = np.array([f(r, metric+"_mean")/1000 for r in rows])
        ax.bar(x, values, bottom=bottom, width=.65, color=color, label=label)
        bottom += values
    assert np.allclose(bottom, [f(r, "local_mean_us_mean")/1000 for r in rows], rtol=1e-10)
    ax.errorbar(x, bottom, yerr=[f(r, "local_mean_us_ci95_half")/1000 for r in rows],
                fmt="none", color="black", capsize=3)
    ax.set_xticks(x, labels)
    ax.set_ylim(0, max(bottom)*1.24)
    ax.set_ylabel("Mean local verified latency (ms)")
    ax.legend(frameon=False, fontsize=7, ncol=1, loc="upper left")


def plots(root, summary):
    destination = root/"figures"
    destination.mkdir(exist_ok=True)
    plt.rcParams.update({"font.family": "DejaVu Sans", "font.size": 9, "pdf.fonttype": 42,
                         "svg.fonttype": "none", "axes.spines.top": False,
                         "axes.spines.right": False, "axes.grid": True, "grid.alpha": .18,
                         "grid.linestyle": "--"})
    window = sorted(select(summary, "E3a"), key=lambda r: int(r["rows"]))
    fig, axes = plt.subplots(1, 2, figsize=(8.1, 3.2))
    for metric, label, color, marker in (
            ("local_mean_us", "Mean", BLUE, "o"), ("local_p50_us", "p50", GREEN, "^"),
            ("local_p95_us", "p95", ORANGE, "s")):
        line(axes[0], window, "rows", metric, 1000, label, color, marker)
    axes[0].set_xscale("log", base=2)
    axes[0].set_xticks([int(r["rows"]) for r in window],
                      [str(int(r["rows"])) for r in window], rotation=35, ha="right")
    axes[0].set_ylim(bottom=0)
    axes[0].set_ylabel("Local verified latency (ms)")
    axes[0].set_xlabel("Returned records, R")
    axes[0].legend(frameon=False, fontsize=8)
    breakdown(axes[1], window, [str(int(r["rows"])) for r in window])
    axes[1].tick_params(axis="x", rotation=35)
    axes[1].set_xlabel("Returned records, R")
    finish(fig, destination, "range_window_latency")

    fig, axes = plt.subplots(1, 2, figsize=(7.5, 3))
    line(axes[0], window, "rows", "proof_encoded_bytes", 1024, "Encoded proof")
    line(axes[1], window, "rows", "response_bytes", 1<<20, "Full response")
    line(axes[1], window, "rows", "result_bytes", 1<<20, "Encoded results", GREEN, "^", "--")
    for ax in axes:
        ax.set_xscale("log", base=2)
        ax.set_xticks([int(r["rows"]) for r in window],
                     [str(int(r["rows"])) for r in window], rotation=35, ha="right")
        ax.set_xlabel("Returned records, R")
        ax.set_ylim(bottom=0)
        ax.legend(frameon=False, fontsize=8)
    axes[0].set_ylabel("Proof (KiB)")
    axes[1].set_ylabel("Encoded bytes (MiB)")
    finish(fig, destination, "range_window_bytes")

    scale = sorted(select(summary, "E3b"), key=lambda r: int(r["records"]))
    defaults = select(summary, "D")
    fig, axes = plt.subplots(1, 2, figsize=(7.5, 3.1))
    line(axes[0], scale, "records", "local_mean_us", 1000, "Controlled: local")
    line(axes[0], scale, "records", "verify_mean_us", 1000, "Controlled: verify", GREEN, "^")
    line(axes[0], defaults, "records", "local_mean_us", 1000,
         "Defaults: local", ORANGE, "s", "none")
    line(axes[1], scale, "records", "proof_encoded_bytes", 1024, "Controlled: proof")
    line(axes[1], defaults, "records", "proof_encoded_bytes", 1024,
         "Defaults: proof", ORANGE, "s", "none")
    for ax in axes:
        ax.set_xscale("log")
        ax.set_xlabel("Records, N (R = 1600, V = 128 B)")
        ax.set_ylim(bottom=0)
        ax.legend(frameon=False, fontsize=7)
    axes[0].set_ylabel("Mean latency (ms)")
    axes[1].set_ylabel("Encoded proof (KiB)")
    finish(fig, destination, "range_scale")

    boundary = sorted(select(summary, "E3c"), key=lambda r: r["mode"], reverse=True)
    fig, axes = plt.subplots(1, 2, figsize=(6.6, 3))
    breakdown(axes[0], boundary, ["Within one", "Cross one boundary"])
    axes[1].bar(np.arange(2), [f(r, "proof_encoded_bytes_mean")/1024 for r in boundary],
                yerr=[f(r, "proof_encoded_bytes_ci95_half")/1024 for r in boundary],
                color=BLUE, capsize=3, width=.6)
    axes[1].set_xticks(np.arange(2), ["Within one", "Cross one boundary"])
    axes[1].set_ylabel("Mean encoded proof (KiB)")
    finish(fig, destination, "range_boundary")

    components = select(summary, "E3d")
    fig, axes = plt.subplots(1, 2, figsize=(7.5, 3.1))
    for mode, label, color, marker in (("aligned", "Aligned", BLUE, "o"),
                                      ("offset", "Half-component offset", ORANGE, "s")):
        rows = [dict(r, c=int(r["rows"])//32768) for r in components if r["mode"] == mode]
        line(axes[0], rows, "c", "local_mean_us", 1000, label, color, marker)
        line(axes[1], rows, "c", "proof_encoded_bytes", 1024, label, color, marker)
    for ax in axes:
        ax.set_xscale("log", base=2)
        ax.set_xticks([1, 2, 4, 8], ["1", "2", "4", "8"])
        ax.set_ylim(bottom=0)
        ax.set_xlabel("Range size / K (K = 32768)")
        ax.legend(frameon=False, fontsize=7)
    axes[0].set_ylabel("Mean local verified latency (ms)")
    axes[1].set_ylabel("Mean encoded proof (KiB)")
    queries = {int(r["rows"])//32768: int(r["queries_per_run"]) for r in components}
    fig.suptitle("Requests/run at c = 1/2/4/8: " + "/".join(str(queries[c]) for c in (1, 2, 4, 8)),
                 fontsize=9)
    finish(fig, destination, "range_components")

    values = sorted(select(summary, "E3e"), key=lambda r: int(r["value_size"]))
    fig, axes = plt.subplots(1, 2, figsize=(7.6, 3.1))
    breakdown(axes[0], values, [str(int(r["value_size"])) for r in values])
    axes[0].set_xlabel("Value size (B), R = 1600")
    line(axes[1], values, "value_size", "verified_body_mib_per_second", 1,
         "Verified body throughput")
    axes[1].set_xscale("log", base=2)
    axes[1].set_xticks([int(r["value_size"]) for r in values],
                      [str(int(r["value_size"])) for r in values])
    axes[1].set_ylim(bottom=0)
    axes[1].set_xlabel("Value size (B), N = 1M, R = 1600")
    axes[1].set_ylabel("Verified body throughput (MiB/s)")
    axes[1].legend(frameon=False, fontsize=8)
    finish(fig, destination, "range_value_size")
    (destination/"plot_environment.json").write_text(json.dumps(
        dict(matplotlib=matplotlib.__version__, numpy=np.__version__,
             error_bars="95% t intervals across independent runs; df = repeats - 1",
             quantiles="all-request histogram upper bounds; <=0.390625% relative quantization",
             phases="same-request means; local time measured directly"), indent=2)+"\n")


def report(destination, root, manifest, summary, raw):
    relative = Path(os.path.relpath(root, destination.parent)).as_posix()

    def link(path):
        return relative+"/"+path

    def figure(name):
        return f"[PDF]({link('figures/'+name+'.pdf')}) · [SVG]({link('figures/'+name+'.svg')})"

    def table(headers, rows):
        return ["| "+" | ".join(headers)+" |", "| "+" | ".join("---" for _ in headers)+" |"] + [
            "| "+" | ".join(str(cell) for cell in row)+" |" for row in rows]

    repeats = manifest["repeats"]
    seeds = "/".join(str(seed) for seed in manifest["seeds"])
    total = sum(int(r["queries"]) for r in raw)
    positive = sum(int(r["queries"]) for r in raw if int(r["rows"]) > 0)
    records = sum(int(r["returned_records"]) for r in raw)
    seconds = [float(r["window_s"]) for r in raw]
    window = sorted(select(summary, "E3a"), key=lambda r: int(r["rows"]))
    scale = sorted(select(summary, "E3b"), key=lambda r: int(r["records"]))
    components = sorted(select(summary, "E3d"), key=lambda r: (int(r["rows"]), r["mode"]))
    values = sorted(select(summary, "E3e"), key=lambda r: int(r["value_size"]))
    default = select(summary, "D")[0]
    latest = select(summary, "latest")[0]
    mem = next(float(line.split()[1])/1048576 for line in manifest["meminfo"].splitlines()
               if line.startswith("MemTotal:"))
    lines = [
        "# VLStore SSD 范围查询实验结果", "", "日期：2026-11-02。",
        f"完成30个唯一配置、{len(raw)}次正式独立进程测量，共验证{total:,}次查询，"
        f"返回并完整验证{records:,}条记录。E3b/E3e重合点只执行一次配置的{repeats}次重复。", "",
        f"其中非空查询{positive:,}次，空结果查询{total-positive:,}次，分别汇总。", "",
        "## 环境与口径", "",
        f"- 引擎基线：{manifest['code_commit']}；没有在实验中修改存储引擎。",
        "- 复用已逐条oracle与proof核验的写入数据集，B=100；每次只读打开，根取自受信write.json。"
        "所有请求都用真实ProveRange取回完整正文；完整响应编码/解码后调用独立VerifyRange，包含正文哈希。",
        "- SSD为INTEL SSDSC2KB96，数据位于/tmp的ext4文件；与系统共享物理SSD。"
        "CPU为Xeon Gold 6240C，固定8/10/12/14四个物理核，GOMAXPROCS=4，单请求串行。",
        f"- Go 1.24.0、GOGC=100、GOMEMLIMIT=off；MemTotal约{mem:.2f}GiB。完整环境见manifest.json。",
        "- C：K=32768、单组件写预算4354904B、32MiB共享内部页缓存、CacheNone、队列深度1；"
        "D：K=507584、默认64MiB写缓冲、64MiB缓存、CacheTop、队列深度2。预算不是RSS上限。",
        "- OS页缓存自然保留，应用缓存按固定规则预热；这些是单机预热文件路径测量，不代表冷SSD或远程网络。",
        "- Tlocal直接覆盖查询+proof、编码、解码、完整客户端验证；verified QPS以整个测量窗口为分母，"
        "包含轨迹生成和指标采集。图表同时报告请求吞吐、记录吞吐和正文吞吐，三者不混用。",
        "- VLRQ v1二进制响应：长度/魔数/版本/标志、307B全局State、u64记录数、每条16B键+u32长度+正文、"
        "完整RangeProof。ResultBytes=8+R(20+V)，ResponseBytes=321+ProofBytes+ResultBytes。"
        "ProofBytes不含外层全局State；组件State、邻居、MMR材料和可选局部proof均已编码。",
        "- 每个请求均加入6项log2/256直方图；分位数为桶上界，量化误差≤0.390625%，均值/计数/最大值独立累计。"
        "诊断采样步长ceil(Q/4096)，不用于计算分位数。",
        f"- 每配置{repeats}次独立进程，数据种子{seeds}、查询种子为数据种子异或固定常量；"
        "配置顺序随机化。同N/V/R正结果组固定同一Q，C/D均匀查询共享配对轨迹。",
        f"- 正式测量窗口{min(seconds):.2f}–{max(seconds):.2f}秒；均值±95% t区间以{repeats}个run为单位（df={repeats-1}）。"
        f"表中p50/p95取{repeats}个run对应分位数的中位数；图中分位数曲线显示其run间均值与95% t区间。",
        "- 校准后按最快速率×30秒×1.25固定Q。R≥K且1000次预计超过60秒时，最低请求数从1000改64；"
        "规则在正式运行前写入方案。Q<1000的p95仅为描述，Q<10000不把p99作为稳定主结论。",
        "- 预热正结果约16MiB、至少2次至多2000次，空结果10000次。"
        "校准和试跑数据独立存放，不进入正式统计。",
        "", "## E3a：返回量主曲线", "",
        "固定N=10^7、V=128B；冻结前缀Nf=9994240，从全部合法起点均匀采样。"
        "闭区间[key(s), key(s+R-1)]恰好返回R条；R=100q。"
        "各q共享随机数，分别映射到自己的合法起点域，避免排除小窗口的末端区域。"
        "这是全局日志历史窗口，与COLE的地址历史查询语义不同。", "",
    ]
    if manifest.get("execution_revisions"):
        completed = manifest["execution_revisions"][0]["completed_runs"]
        lines[lines.index("## E3a：返回量主曲线"):lines.index("## E3a：返回量主曲线")] = [
            f"按用户新要求，在第{completed}次正式运行完成后将未完成实验改为每组{repeats}次。保留已完成运行，"
            "归档前后调度源码、manifest和调整说明；测量二进制与Go源码保持一致。", ""]
    primary = next(r for r in window if int(r["rows"]) == 1600)
    first, last = window[0], window[-1]
    aligned = next(r for r in components if int(r["rows"]) == 262144 and r["mode"] == "aligned")
    offset = next(r for r in components if int(r["rows"]) == 262144 and r["mode"] == "offset")
    observed = [
        "## 实测观察", "",
        f"- N=10^7、V=128B的冻结窗口从200增至12800条，Tlocal由"
        f"{f(first,'local_mean_us_mean')/1000:.3f}增至{f(last,'local_mean_us_mean')/1000:.3f}ms；"
        f"proof由{f(first,'proof_encoded_bytes_mean'):.1f}增至"
        f"{f(last,'proof_encoded_bytes_mean'):.1f}B。该范围内正文与结果量的增长远大于proof增长。",
        f"- R=1600时，完整客户端验证占Tlocal均值"
        f"{f(primary,'verify_mean_us_mean')/f(primary,'local_mean_us_mean')*100:.1f}%。"
        "该比例描述当前实现的成本分配，没有以预计算正文哈希替代验证。",
        f"- R=8K时，对齐/偏移两组proof分别为"
        f"{f(aligned,'proof_encoded_bytes_mean'):.0f}/{f(offset,'proof_encoded_bytes_mean'):.0f}B，"
        f"Tlocal分别为{f(aligned,'local_mean_us_mean')/1000:.2f}/"
        f"{f(offset,'local_mean_us_mean')/1000:.2f}ms。"
        "完整覆盖组减少了证明字节，但仍承担全部正文的读取与验证成本。",
        "",
    ]
    position = lines.index("## E3a：返回量主曲线")
    lines[position:position] = observed
    lines += table(["R", "每run Q", "verified QPS", "Tlocal均值(ms)", "p50(ms)", "p95(ms)",
                    "Tverify均值(ms)", "Proof(B)", "响应(MiB)"],
                   [[f"{int(r['rows']):,}", f"{int(r['queries_per_run']):,}", estimate(r, "verified_qps"),
                     estimate(r, "local_mean_us", 3, 1000), f"{f(r,'local_p50_us_median')/1000:.3f}",
                     f"{f(r,'local_p95_us_median')/1000:.3f}", estimate(r, "verify_mean_us", 3, 1000),
                     f"{f(r,'proof_encoded_bytes_mean'):.1f}", f"{f(r,'response_bytes_mean')/(1<<20):.4f}"]
                    for r in window])
    lines += ["", figure("range_window_latency"), "", figure("range_window_bytes"), "",
              "分解图叠加同一请求集合的阶段均值；整体分位数直接来自Tlocal，不由阶段分位数相加。",
              "查询和完整验证随返回量变化需结合正文成本解释；proof与完整响应分别报告。"
              "本实验不据此推导没有对照支持的渐近复杂度结论。", "", "## E3b：全局规模", "",
              "固定R=1600、V=128B，从整个已保存数据集的合法起点均匀抽样，包含真实活跃尾部。"
              "N=10^4没有冻结组件，属于活跃内存路径。", ""]
    lines += table(["N", "每run Q", "Tlocal均值(ms)", "Tquery均值(ms)", "Tcodec均值(ms)",
                    "Tverify均值(ms)", "Proof(B)", "活跃返回条数/请求"],
                   [[f"{int(r['records']):,}", f"{int(r['queries_per_run']):,}",
                     estimate(r, "local_mean_us", 3, 1000), estimate(r, "query_mean_us", 3, 1000),
                     estimate(r, "codec_mean_us", 3, 1000), estimate(r, "verify_mean_us", 3, 1000),
                     f"{f(r,'proof_encoded_bytes_mean'):.1f}", f"{f(r,'active_records_mean'):.2f}"]
                    for r in scale])
    lines += ["", figure("range_scale"), "", "## E3c：组件边界", "",
              "固定N=10^7、R=1600、V=128B。within先均匀选冻结组件，再均匀选组件内合法起点；"
              "cross均匀选冻结/冻结边界，再均匀选左右分割位置。该定位组不含活跃组件。", ""]
    boundary = sorted(select(summary, "E3c"), key=lambda r: r["mode"], reverse=True)
    lines += table(["模式", "每run Q", "Tlocal均值(ms)", "Tquery均值(ms)", "Tverify均值(ms)",
                    "Proof(B)", "相交组件数"],
                   [[r["mode"], f"{int(r['queries_per_run']):,}", estimate(r, "local_mean_us", 3, 1000),
                     estimate(r, "query_mean_us", 3, 1000), estimate(r, "verify_mean_us", 3, 1000),
                     f"{f(r,'proof_encoded_bytes_mean'):.1f}", f"{f(r,'selected_components_mean'):.0f}"]
                    for r in boundary])
    lines += ["", figure("range_boundary"), "", "## E3d：多组件与完整覆盖", "",
              "固定N=10^7、V=128B、R=cK；aligned从组件起点开始，offset从半组件位置开始。"
              "两组均从各自所有合法冻结起点抽样。aligned完整覆盖c个组件；offset相交c+1个，完整覆盖c-1个。"
              "完整覆盖仍读取并验证全部正文，省略的是对应局部proof。", ""]
    lines += table(["R", "模式", "每run Q", "Tlocal均值(ms)", "p50(ms)", "Tverify均值(ms)",
                    "Proof(B)", "相交/完整组件"],
                   [[f"{int(r['rows']):,}", r["mode"], str(int(r["queries_per_run"])),
                     estimate(r, "local_mean_us", 2, 1000), f"{f(r,'local_p50_us_median')/1000:.2f}",
                     estimate(r, "verify_mean_us", 2, 1000), f"{f(r,'proof_encoded_bytes_mean'):.1f}",
                     f"{f(r,'selected_components_mean'):.0f}/{f(r,'full_components_mean'):.0f}"]
                    for r in components])
    lines += ["", figure("range_components"), "",
              "大结果组的Q与分位数限制见表，不能用数十至数百个请求声称稳定p99。"
              "全局proof仍携带各相交组件的State及索引认证材料，不能将完整覆盖解释为任意组件数下的常量通信。"
              "边界两组的正文量相同，可比较其具体路径；该组没有替换内部算法，因此不单独构成机制消融。", "",
              "## E3e：正文大小", "", "固定N=10^6、R=1600，全局合法起点均匀采样。", ""]
    lines += table(["V(B)", "每run Q", "Tlocal均值(ms)", "Tquery均值(ms)", "Tverify均值(ms)",
                    "正文吞吐(MiB/s)", "Proof(B)", "响应(MiB)"],
                   [[str(int(r["value_size"])), f"{int(r['queries_per_run']):,}",
                     estimate(r, "local_mean_us", 3, 1000), estimate(r, "query_mean_us", 3, 1000),
                     estimate(r, "verify_mean_us", 3, 1000), estimate(r, "verified_body_mib_per_second"),
                     f"{f(r,'proof_encoded_bytes_mean'):.1f}", f"{f(r,'response_bytes_mean')/(1<<20):.4f}"]
                    for r in values])
    lines += ["", figure("range_value_size"), "", "## 默认配置与固定最新窗口", "",
              f"D在N=10^7、R=1600、V=128B的全局均匀查询为{estimate(default,'verified_qps')} QPS，"
              f"Tlocal {estimate(default,'local_mean_us',3,1000)}ms，"
              f"Proof {f(default,'proof_encoded_bytes_mean'):.1f}B。"
              "D与C的K、缓存、活跃尾部比例不同，不能据此作同资源算法优劣或单因素因果结论。",
              f"固定最新1600条窗口为{estimate(latest,'verified_qps')} QPS，"
              f"Tlocal {estimate(latest,'local_mean_us',3,1000)}ms，"
              f"Proof {f(latest,'proof_encoded_bytes_mean'):.1f}B；"
              "只读不追加，反复命中同一个活跃尾部窗口，是补充路径，不代替随机历史窗口。",
              "", "## 空结果补充", "",
              "三类均为合法lo=hi缺失键：组件内奇数键、冻结组件间隙、全局范围外。"
              "不使用lo>hi作为快速空查询，不混入正结果均值。", ""]
    empty = {r["mode"]: r for r in select(summary, "empty")}
    lines += table(["模式", "每run Q", "verified QPS", "Tlocal均值(µs)", "p99(µs)", "Proof(B)",
                    "完整响应(B)"],
                   [[mode, f"{int(empty[mode]['queries_per_run']):,}",
                     estimate(empty[mode], "verified_qps", 0),
                     estimate(empty[mode], "local_mean_us"),
                     f"{f(empty[mode],'local_p99_us_median'):.2f}",
                     f"{f(empty[mode],'proof_encoded_bytes_mean'):.1f}",
                     f"{f(empty[mode],'response_bytes_mean'):.1f}"]
                    for mode in ("empty_inside", "empty_gap", "empty_outside")])
    lines += ["", "## CPU回放、资源与审计", "",
              "CPU为额外阶段回放的诊断量，不替代Tlocal墙钟。每组最多1000次且约不超过100万条或64MiB结果记录，"
              "至少2次；空结果10000次。验证响应分约2MiB块预备（至少1个至多256个），"
              "取回/编码/解码的准备阶段不计入验证CPU；CPU计时包括回放循环和同步期间的运行时工作。",
              "", "以下为E3a对应的正文吞吐与CPU诊断。", ""]
    lines += table(["R", "正文吞吐(MiB/s)", "查询CPU(ms/request)", "验证CPU(ms/request)"],
                   [[str(int(r["rows"])), estimate(r, "verified_body_mib_per_second"),
                     estimate(r, "cpu_query_us", 3, 1000), estimate(r, "cpu_verify_us", 3, 1000)]
                    for r in window])
    minimum_rss = min(float(r["peak_rss_mib"]) for r in raw)
    maximum_rss = max(float(r["peak_rss_mib"]) for r in raw)
    read_bytes = sum(int(r["process_read_bytes"]) for r in raw)
    lines += ["", f"正式请求进程内核峰值RSS范围{minimum_rss:.1f}–{maximum_rss:.1f}MiB，"
              "包括只读重开、预热及测量之前的峰值；CPU回放在RSS采集之后。"
              "该值不是仅索引内存，也不是客户端单独RSS。"
              f"测量窗口process read_bytes合计{read_bytes:,}B；"
              "它是内核块I/O记账，不是返回正文量，不能据此声称冷盘吞吐。",
              "", "独立Python审计核对所有run的6项直方图、计数/均值/分位数、阶段恒等式、"
              f"实际编码字节、受信根、固定Q、预算规则、{repeats}种子和run级置信区间。"
              "诊断样本由独立实现重算闭区间、返回量和组件覆盖；每个实际请求本身均经过完整VerifyRange。",
              "", f"[原始逐run CSV]({link('raw.csv')}) · [汇总CSV]({link('summary.csv')}) · "
              f"[审计]({link('audit.json')}) · [执行环境/配置]({link('manifest.json')}) · "
              f"[校准与预算]({link('calibration.json')})",
              "", f"[原始源码快照]({link('source.tar.gz')}) · " +
              (f"[调整后调度快照]({link('source-revision-2.tar.gz')}) · "
               f"[重复次数调整]({link('repetition-amendment.json')}) · "
               if manifest.get("execution_revisions") else "") +
              f"[分析源码快照]({link('analysis-source.tar.gz')}) · "
              f"[全部产物SHA-256]({link('checksums.sha256')})",
              "", "复现命令见cmd/vlbench/README.md。完整JSON、命令、日志和逐请求诊断样本保存在runs目录。"
              "本阶段仅覆盖VLStore单系统端到端测量；竞争系统对照、冷缓存、远程传输和机制消融仍需独立实验。", ""]
    destination.write_text("\n".join(lines))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("results", type=Path)
    parser.add_argument("--report", type=Path)
    args = parser.parse_args()
    root = args.results.resolve()
    manifest = json.loads((root/"manifest.json").read_text())
    if manifest["status"] != "complete":
        raise RuntimeError("formal matrix must be complete")
    with (root/"summary.csv").open() as file:
        summary = list(csv.DictReader(file))
    with (root/"raw.csv").open() as file:
        raw = list(csv.DictReader(file))
    plots(root, summary)
    report(root/"REPORT.md", root, manifest, summary, raw)
    if args.report:
        report(args.report, root, manifest, summary, raw)
    print(json.dumps(dict(figures=6, runs=len(raw), report=str(args.report or root/"REPORT.md"))))


if __name__ == "__main__":
    main()
