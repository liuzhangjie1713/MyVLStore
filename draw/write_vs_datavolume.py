#!/usr/bin/env python3
# -*- coding: utf-8 -*-

import os
from typing import Dict, List

import matplotlib.pyplot as plt
import matplotlib.patches as mpatches
import numpy as np
from matplotlib.ticker import LinearLocator


def microseconds_to_seconds(values_us: List[float]) -> List[float]:
    # return [v / 1_000.0 for v in values_us]
    return [v / 1_000_000_000.0 for v in values_us]


def plot_throughput_latency_vs_datavolume(output_dir: str) -> str:
    # Data volumes (in million records) and labels
    volume_labels = ["100M/100G", "200M/200G", "500M/500G", "1000M/1000G"]

    # Source data: throughput (TPS) and latency (microseconds)
    # Systems: VLStore, LedgerDB, QLDB, SQLLedger
    latency_us: Dict[str, List[float]] = {
        "VLStore": [6.45 * 1000, 6.4 * 1000, 6.445 * 1000, 6.665 * 1000],  # microseconds
        "LedgerDB": [27076.0, 33790.0, 35787.0, 35758],
        "QLDB": [82005.0, 97016.0, 118840.0, 146286.0],
        "SQLLedger": [43764.0, 48100.0, 59434.0, 82263.0],
    }

    # Compute throughput as operations per second: tput = 1 / latency_seconds
    throughput: Dict[str, List[float]] = {
        system: [1_000_000_000.0 / lat for lat in lats]
        for system, lats in latency_us.items()
    }

    # Enhanced visual config with softer, lighter colors
    colors = {
        "VLStore": "#7fcdbb",      # light green
        "LedgerDB": "#2b83ba",     # darker blue
        "SQLLedger": "#e98f5a",    # light orange
        "QLDB": "#ccad24",         # deep yellow
    }

    # 设置不同系统的填充图案
    hatches = {
        "VLStore": None,          # 无图案（实心）
        "LedgerDB": "/",        # 斜杠
        "SQLLedger": "\\",       # 反斜杠
        "QLDB": "x",            # 交叉
    }

    # 设置不同系统的标记样式
    markers = {
        "VLStore": "o",           # 圆圈
        "LedgerDB": "s",          # 正方形
        "SQLLedger": "^",         # 上三角
        "QLDB": "D",              # 菱形
    }

    os.makedirs(output_dir, exist_ok=True)

    # Set matplotlib style for better appearance
    plt.style.use('default')
    plt.rcParams["font.family"] = "sans-serif"
    plt.rcParams["font.sans-serif"] = ["Arial", "DejaVu Sans", "Liberation Sans", "Bitstream Vera Sans", "sans-serif"]
    plt.rcParams['font.size'] = 52  # 显著增大全局字体
    plt.rcParams['axes.linewidth'] = 1.5
    plt.rcParams['grid.linewidth'] = 1.0
    plt.rcParams['grid.alpha'] = 0.3

    # ==============================================================================
    # 【修改 1】为 LedgerDB 准备一个不含第四个点的数据副本
    # ==============================================================================
    # 为了让 LedgerDB 的第四个点不显示，我们创建一个专门用于绘图的数据副本。
    # 这样做的好处是，原始数据 `latency_us` 和 `throughput` 保持不变，
    # 便于后续可能的计算或引用，而我们的修改只影响绘图部分。
    plot_latency_us = latency_us.copy()
    plot_throughput = throughput.copy()
    
    # 从绘图用的数据中移除 LedgerDB 的第四个数据点
    if "LedgerDB" in plot_latency_us:
        plot_latency_us["LedgerDB"] = plot_latency_us["LedgerDB"][:3]
        plot_throughput["LedgerDB"] = plot_throughput["LedgerDB"][:3]

    # x轴坐标，代表4个数据点
    x = np.arange(len(volume_labels), dtype=float)
    
    # Only show systems with data
    # 注意：这里我们使用修改后的 `plot_throughput` 来判断活跃系统
    active_systems = {k: v for k, v in plot_throughput.items() if any(v)}
    num_systems = len(active_systems)

    # Create figure with better proportions
    fig, ax_tput = plt.subplots(figsize=(22.0, 12.0), constrained_layout=True)

    # Bar settings with improved spacing
    group_width = 0.75
    bar_width = group_width / num_systems
    offsets = np.linspace(
        -group_width / 2 + bar_width / 2, group_width / 2 - bar_width / 2, num_systems
    )

    # Plot throughput bars with enhanced styling
    bar_handles = []
    for idx, (system, tputs) in enumerate(active_systems.items()):
        # ========================================================================
        # 【修改 2】在绘制柱状图时，为 LedgerDB 使用不同的x轴坐标
        # ========================================================================
        # 如果是 LedgerDB，它的数据只有3个点，所以x坐标也只需要前3个。
        # 其他系统仍然使用完整的4个x坐标。
        if system == "LedgerDB":
            current_x = x[:len(tputs)]
        else:
            current_x = x

        if hatches[system] is None:
            # 实心柱子，使用颜色填充
            handle = ax_tput.bar(
                current_x + offsets[idx], # 使用调整后的x坐标
                tputs,
                width=bar_width,
                color=colors[system],
                alpha=0.8,
                edgecolor='black',
                linewidth=1.5,
                label=system,
                zorder=3,
            )
        else:
            # 带图案的柱子，白色底色+彩色图案
            handle = ax_tput.bar(
                current_x + offsets[idx], # 使用调整后的x坐标
                tputs,
                width=bar_width,
                facecolor="white",  # 白色底色
                hatch=hatches[system],
                edgecolor=colors[system],  # 使用系统颜色作为图案和边框颜色
                linewidth=1.5,
                label=system,
                zorder=3,
            )
        bar_handles.append(handle)

    # Primary y-axis (Throughput) with enhanced styling
    ax_tput.set_ylabel("Throughput (ops)", fontsize=65, fontweight='normal', labelpad=20)
    ax_tput.set_xticks(x)
    ax_tput.set_xticklabels(volume_labels, fontsize=65)
    ax_tput.set_xlabel("Data Volume / Data Size", fontsize=65, fontweight='normal', labelpad=20)
    ax_tput.set_yscale("log")

    # 设置更密集的y轴刻度
    from matplotlib.ticker import LogLocator
    ax_tput.yaxis.set_major_locator(LogLocator(base=10, numticks=6))

    # Enhanced grid
    #ax_tput.grid(True, which="both", axis="y", linestyle=":", linewidth=1.0, alpha=0.4, zorder=1)
    ax_tput.set_axisbelow(True)

    # Set y-axis limits for better visualization
    all_throughput = [v for values in active_systems.values() for v in values]
    # 吞吐量范围：1000 到 1000000
    ax_tput.set_ylim(1000, 1000000)

    # Secondary y-axis for Latency with enhanced styling
    ax_lat = ax_tput.twinx()
    # ax_lat.set_ylabel("Latency (ms)", fontsize=52, fontweight='normal', labelpad=20)
    # ax_lat.set_yscale("linear")
    ax_lat.set_ylabel("Latency (s)", fontsize=65, fontweight='normal', labelpad=20)
    ax_lat.set_yscale("log")

    # 设置延迟轴的刻度
    
    #ax_lat.yaxis.set_major_locator(LinearLocator(numticks=5))
    #ax_lat.set_yticks([0, 25, 50, 75, 100])  # 手动指定刻度位置

    # Plot latency as lines with enhanced markers
    # ========================================================================
    # 【修改 3】在绘制折线图时，使用修改后的数据 `plot_latency_us`
    # ========================================================================
    # 这里我们遍历 `plot_latency_us`，它已经包含了为 LedgerDB 准备的、
    # 只有3个点的数据。这样，绘图逻辑可以保持简洁，无需在循环内部
    # 添加复杂的 if-else 判断。
    for system, lats_us in plot_latency_us.items():
        if system in active_systems:  # Only plot active systems
            lats_s = microseconds_to_seconds(lats_us)
            # 同样，x坐标也需要与数据点的数量匹配
            current_x = x[:len(lats_s)]
            ax_lat.plot(
                current_x, # 使用调整后的x坐标
                lats_s,
                color=colors[system],
                marker=markers[system],
                markersize=45,
                markerfacecolor="white",
                markeredgewidth=2.0,
                markeredgecolor=colors[system],
                linewidth=8,
                zorder=4,
            )

    # Optimized y-limits for latency
    # 注意：这里也应该使用修改后的 `plot_latency_us`
    active_lat_us = {k: v for k, v in plot_latency_us.items() if k in active_systems}
    all_lat_s = np.array(
        [v for values in active_lat_us.values() for v in microseconds_to_seconds(values)]
    )
    # 延迟范围：0.001 到 1 秒
    #ax_lat.set_ylim(0, 200)
    ax_lat.set_ylim(0.000001, 0.001)

    # Create custom legend handles with hatching patterns in specified order
    systems_order = ["VLStore", "LedgerDB", "SQLLedger", "QLDB"]
    legend_handles = []
    legend_labels = []

    for sys in systems_order:
        if sys in active_systems:
            # 创建柱形图图例项
            if hatches[sys] is None:
                # 实心柱形图
                bar_handle = mpatches.Rectangle((0, 0), 1, 1, 
                                          facecolor=colors[sys], 
                                          edgecolor='black',
                                          alpha=0.8)
            else:
                # 带图案的柱形图
                bar_handle = mpatches.Rectangle((0, 0), 1, 1, 
                                          facecolor="white", 
                                          hatch=hatches[sys],
                                          edgecolor=colors[sys])
            
            # 创建折线图例项
            line_handle = plt.Line2D([0], [0], color=colors[sys], marker=markers[sys], 
                                   markersize=10, markerfacecolor="white", 
                                   markeredgewidth=2.0, markeredgecolor=colors[sys],
                                   linewidth=2.2, linestyle='-')
            
            # 创建复合图例：将柱形和折线垂直组合
            from matplotlib.legend_handler import HandlerTuple
            legend_handles.append((bar_handle, line_handle))
            legend_labels.append(sys)

    # # Legend placed above the plot
    # legend = ax_tput.legend(
    #     legend_handles,
    #     legend_labels,
    #     ncol=4,  # 每行4个系统
    #     frameon=False,  # 无边框
    #     loc="upper center",
    #     bbox_to_anchor=(0.5, 1.14),  # 进一步降低图例位置，更贴近图表
    #     fontsize=44,  # 显著增大图例字体
    #     handlelength=1.8,  # 稍微增加图例标记长度以适配大字体
    #     handletextpad=0.4,  # 适当增加间距
    #     columnspacing=0.5,  # 增加列间距以适配大字体
    #     handler_map={tuple: HandlerTuple(ndivide=None, pad=0)},  # 垂直堆叠图例项
    # )

    # Add subtle background color to distinguish axes
    ax_tput.set_facecolor("white")
    ax_lat.set_facecolor("white")

    # Enhance tick parameters
    ax_tput.tick_params(axis='y', which='major', length=10, width=2.0, labelsize=65)
    ax_lat.tick_params(axis='y', which='major', length=10, width=2.0, labelsize=65)
    ax_tput.tick_params(axis='x', which='major', length=10, width=2.0, labelsize=46)
    ax_lat.tick_params(axis='x', which='major', length=10, width=2.0, labelsize=46)

    # Add minor grid lines for better readability
    #ax_tput.grid(True, which="minor", axis="y", linestyle=":", linewidth=0.5, alpha=0.2)
    #ax_lat.grid(True, which="minor", axis="y", linestyle=":", linewidth=0.5, alpha=0.2)

    # Save figure with high quality
    out_pdf = os.path.join(output_dir, "write_vs_datavolume.pdf")
    fig.savefig(out_pdf, dpi=300, bbox_inches='tight', pad_inches=0.5, facecolor='white')
    print(f"Saved optimized figure to: {out_pdf}")

    return out_pdf


if __name__ == "__main__":
    plot_throughput_latency_vs_datavolume(output_dir=os.path.join("figs"))
