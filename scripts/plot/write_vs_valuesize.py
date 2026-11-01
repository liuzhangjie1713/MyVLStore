#!/usr/bin/env python3
# -*- coding: utf-8 -*-

import os
from _output import OUTPUT_DIR
from typing import Dict, List

import matplotlib.pyplot as plt
import numpy as np
import matplotlib.patches as mpatches


def microseconds_to_seconds(values_us: List[float]) -> List[float]:
    return [v / 1_000_000_000.0 for v in values_us]


def plot_write_performance_vs_valuesize(output_dir: str) -> str:
    # Data sizes and labels
    size_labels = ["512B", "1KB", "5KB", "10KB"]

    # Source data: throughput (TPS) and latency (microseconds)
    # Systems: VLStore, LedgerDB, QLDB, SQLLedger
    throughput: Dict[str, List[float]] = {
        "VLStore": [139979.65, 123829.72, 89604.52, 20491.33],
        "LedgerDB": [40675.68, 40733.03, 15966.80, 7137.14],
        "QLDB": [13532.98, 10907.08, 7904.65, 3631.55],
        "SQLLedger": [29609.08, 20452.99, 13800.20, 6165.83],
    }

    latency_us: Dict[str, List[float]] = {
        "VLStore": [6.475 * 1000, 6.576 * 1000, 11.102 * 1000, 40.826 * 1000],  # nanoseconds
        "LedgerDB": [24242.0, 24681.0, 59078.0, 188045.0],
        "QLDB": [73585.0, 90642.0, 123421.0, 330697.0],
        "SQLLedger": [34069.0, 45596.0, 71223.0, 227236.0],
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

    x = np.arange(len(size_labels), dtype=float)
    num_systems = len(throughput)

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
    for idx, (system, tputs) in enumerate(throughput.items()):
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
    ax_tput.set_ylabel("Throughput (ops)", fontsize=65, fontweight='normal', labelpad=20)
    ax_tput.set_xticks(x)
    ax_tput.set_xticklabels(size_labels, fontsize=65)
    ax_tput.set_xlabel("Value size", fontsize=65, fontweight='normal', labelpad=20)
    ax_tput.set_yscale("log")

    # 设置更密集的y轴刻度
    from matplotlib.ticker import LogLocator
    ax_tput.yaxis.set_major_locator(LogLocator(base=10, numticks=6))

    # Enhanced grid
    #ax_tput.grid(True, which="both", axis="y", linestyle=":", linewidth=1.0, alpha=0.4, zorder=1)
    ax_tput.set_axisbelow(True)

    # Set y-axis limits for better visualization
    ax_tput.set_ylim(1000, 1000000)

    # Secondary y-axis for Latency with enhanced styling
    ax_lat = ax_tput.twinx()
    ax_lat.set_ylabel("Latency (s)", fontsize=65, fontweight='normal', labelpad=20)
    ax_lat.set_yscale("log")

    # 设置延迟轴的刻度
    ax_lat.yaxis.set_major_locator(LogLocator(base=10, numticks=4))

    # Plot latency as lines with enhanced markers
    for system, lats_us in latency_us.items():
        lats_s = microseconds_to_seconds(lats_us)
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
    ax_lat.set_ylim(0.000001, 0.001)

    # Enhanced legend with better positioning and styling
    # Create custom legend handles with hatching patterns
    systems_order = ["VLStore", "LedgerDB", "SQLLedger", "QLDB"]
    legend_handles = []
    legend_labels = []

    for sys in systems_order:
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

    # Legend placed above the plot
    legend = ax_tput.legend(
        legend_handles,
        legend_labels,
        ncol=4,  # 每行4个系统
        frameon=False,  # 无边框
        loc="upper center",
        bbox_to_anchor=(0.5, 1.14),  # 进一步降低图例位置，更贴近图表
        fontsize=44,  # 显著增大图例字体
        handlelength=1.8,  # 稍微增加图例标记长度以适配大字体
        handletextpad=0.4,  # 适当增加间距
        columnspacing=0.5,  # 增加列间距以适配大字体
        handler_map={tuple: HandlerTuple(ndivide=None, pad=0)},  # 垂直堆叠图例项
    )

    # Add subtle background color to distinguish axes
    #ax_tput.set_facecolor('#f8f9fa')
    #ax_lat.set_facecolor('#f8f9fa')
    ax_tput.set_facecolor("white")
    ax_lat.set_facecolor("white")

    # Enhance tick parameters
    ax_tput.tick_params(axis='y', which='major', length=10, width=2.0, labelsize=65)
    ax_lat.tick_params(axis='y', which='major', length=10, width=2.0, labelsize=65)
    ax_tput.tick_params(axis='x', which='major', length=10, width=2.0, labelsize=60)
    ax_lat.tick_params(axis='x', which='major', length=10, width=2.0, labelsize=60)

    # Add minor grid lines for better readability
    #ax_tput.grid(True, which="minor", axis="y", linestyle=":", linewidth=0.5, alpha=0.2)
    #ax_lat.grid(True, which="minor", axis="y", linestyle=":", linewidth=0.5, alpha=0.2)

    # Save figure with high quality
    out_pdf = os.path.join(output_dir, "write_vs_valuesize.pdf")
    fig.savefig(out_pdf, dpi=300, bbox_inches='tight', pad_inches=0.5, facecolor='white')
    print(f"Saved write performance vs valuesize figure to: {out_pdf}")

    return out_pdf


if __name__ == "__main__":
    plot_write_performance_vs_valuesize(output_dir=str(OUTPUT_DIR))
