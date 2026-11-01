#!/usr/bin/env python3
# -*- coding: utf-8 -*-

import os
from typing import Dict, List

import matplotlib.pyplot as plt
import matplotlib.patches as mpatches
import numpy as np


def milliseconds_to_seconds(values_ms: List[float]) -> List[float]:
    return [v / 1000.0 for v in values_ms]


def plot_throughput_latency_vs_range(output_dir: str) -> str:
    # Query range values and labels
    range_labels = ["10000", "20000", "50000", "100000"]

    # Source data: throughput (ops/sec) and latency (milliseconds)
    # Systems: VLStore, LedgerDB, QLDB, SQLLedger
    latency_ms: Dict[str, List[float]] = {
        "VLStore": [28.507706, 56.779258, 150.638978, 300.757073],
        "LedgerDB": [266.577, 477.894, 1012.57, 2869.58],
        "QLDB": [2871.9, 10360.4, 25433.8, 44391.4],
        "SQLLedger": [1225.58, 2005.87, 5196.34, 9402.26],
    }

    # Compute throughput as queries per second (QPS): tput = 1 / latency_seconds
    throughput: Dict[str, List[float]] = {
        system: [1.0 / (lat_ms / 1000.0) for lat_ms in lats_ms]
        for system, lats_ms in latency_ms.items()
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

    x = np.arange(len(range_labels), dtype=float)
    # Only show systems with data
    active_systems = {k: v for k, v in throughput.items() if any(v)}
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
        if hatches[system] is None:
            # 实心柱子，使用颜色填充
            handle = ax_tput.bar(
                x + offsets[idx],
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
                x + offsets[idx],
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
    ax_tput.set_ylabel("Throughput (qps)", fontsize=65, fontweight='normal', labelpad=20)
    ax_tput.set_xticks(x)
    ax_tput.set_xticklabels(range_labels, fontsize=65)
    ax_tput.set_xlabel("Query Range", fontsize=65, fontweight='normal', labelpad=20)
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
    ax_tput.set_ylim(0.01, 100)

    # Secondary y-axis for Latency with enhanced styling
    ax_lat = ax_tput.twinx()
    ax_lat.set_ylabel("Latency (s)", fontsize=65, fontweight='normal', labelpad=20)
    ax_lat.set_yscale("log")

    # 设置延迟轴的刻度
    ax_lat.yaxis.set_major_locator(LogLocator(base=10, numticks=6))

    # Plot latency as lines with enhanced markers
    for system, lats_ms in latency_ms.items():
        if system in active_systems:  # Only plot active systems
            lats_s = milliseconds_to_seconds(lats_ms)
            ax_lat.plot(
                x,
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
    active_lat_ms = {k: v for k, v in latency_ms.items() if k in active_systems}
    all_lat_s = np.array(
        [v for values in active_lat_ms.values() for v in milliseconds_to_seconds(values)]
    )
    # 设置统一的y轴范围

    # 延迟范围：0.01 到 100 秒
    ax_lat.set_ylim(0.01, 100)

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
    #     fontsize=43,  # 显著增大图例字体
    #     handlelength=1.8,  # 稍微增加图例标记长度以适配大字体
    #     handletextpad=0.4,  # 适当增加间距
    #     columnspacing=0.5,  # 增加列间距以适配大字体
    #     handler_map={tuple: HandlerTuple(ndivide=None, pad=0)},  # 垂直堆叠图例项
    # )

    # Add subtle background color to distinguish axes
    ax_tput.set_facecolor('white')
    ax_lat.set_facecolor('white')

    # Enhance tick parameters
    ax_tput.tick_params(axis='y', which='major', length=10, width=2.0, labelsize=65)
    ax_lat.tick_params(axis='y', which='major', length=10, width=2.0, labelsize=65)
    ax_tput.tick_params(axis='x', which='major', length=10, width=2.0, labelsize=60)
    ax_lat.tick_params(axis='x', which='major', length=10, width=2.0, labelsize=60)

    # Add minor grid lines for better readability
    #ax_tput.grid(True, which="minor", axis="y", linestyle=":", linewidth=0.5, alpha=0.2)
    #ax_lat.grid(True, which="minor", axis="y", linestyle=":", linewidth=0.5, alpha=0.2)

    # Save figure with high quality
    out_pdf = os.path.join(output_dir, "range_vs_range.pdf")
    fig.savefig(out_pdf, dpi=300, bbox_inches='tight', pad_inches=0.5, facecolor='white')
    print(f"Saved optimized figure to: {out_pdf}")

    return out_pdf


if __name__ == "__main__":
    plot_throughput_latency_vs_range(output_dir=os.path.join("figs"))
