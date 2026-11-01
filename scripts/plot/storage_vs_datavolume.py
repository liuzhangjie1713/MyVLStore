#!/usr/bin/env python3
# -*- coding: utf-8 -*-

import os
from _output import OUTPUT_DIR
from typing import Dict, List

import matplotlib.pyplot as plt
import matplotlib.patches as mpatches
import numpy as np


def plot_storage_vs_datavolume(output_dir: str) -> str:
    # Data volume values and labels
    datavolume_labels = ["100M/100G", "200M/200G", "500M/500G", "1000M/1000G"]

    # Source data: storage (MB)
    # Systems: VLStore, LedgerDB, QLDB, SQLLedger
    storage_mb: Dict[str, List[float]] = {
        "VLStore": [110, 218.18, 586.76, 1159.91],
        "LedgerDB": [204, 435.191, 1250.36, 2335.52],
        "QLDB": [320.661, 612.365, 1621.28, 3166.83],
        "SQLLedger": [223.99, 489.663, 1396.15, 2519.76],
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

    os.makedirs(output_dir, exist_ok=True)

    # Set matplotlib style for better appearance
    plt.style.use('default')
    plt.rcParams["font.family"] = "sans-serif"
    plt.rcParams["font.sans-serif"] = ["Arial", "DejaVu Sans", "Liberation Sans", "Bitstream Vera Sans", "sans-serif"]
    plt.rcParams['font.size'] = 60  # 显著增大全局字体
    plt.rcParams['axes.linewidth'] = 1.5
    plt.rcParams['grid.linewidth'] = 1.0
    plt.rcParams['grid.alpha'] = 0.3

    x = np.arange(len(datavolume_labels), dtype=float)
    # Only show systems with data
    active_systems = {k: v for k, v in storage_mb.items() if any(v)}
    num_systems = len(active_systems)

    # Create figure with better proportions
    fig, ax = plt.subplots(figsize=(20.0, 12.0), constrained_layout=True)

    # Bar settings with improved spacing
    group_width = 0.75
    bar_width = group_width / num_systems
    offsets = np.linspace(
        -group_width / 2 + bar_width / 2, group_width / 2 - bar_width / 2, num_systems
    )

    # Plot storage bars with enhanced styling
    bar_handles = []
    for idx, (system, storages) in enumerate(active_systems.items()):
        if hatches[system] is None:
            # 实心柱子，使用颜色填充
            handle = ax.bar(
                x + offsets[idx],
                storages,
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
            handle = ax.bar(
                x + offsets[idx],
                storages,
                width=bar_width,
                facecolor="white",  # 白色底色
                hatch=hatches[system],
                edgecolor=colors[system],  # 使用系统颜色作为图案和边框颜色
                linewidth=1.5,
                label=system,
                zorder=3,
            )
        bar_handles.append(handle)

    # Configure y-axis (Storage) with enhanced styling
    ax.set_ylabel("Storage (GB)", fontsize=65, fontweight='normal', labelpad=20)
    ax.set_xticks(x)
    ax.set_xticklabels(datavolume_labels, fontsize=65)
    ax.set_xlabel("Data Volume / Data Size", fontsize=65, fontweight='normal', labelpad=20)
    ax.set_yscale("log")

    # 设置更密集的y轴刻度
    from matplotlib.ticker import LogLocator
    ax.yaxis.set_major_locator(LogLocator(base=10, numticks=6))

    # Enhanced grid
    ax.set_axisbelow(True)

    # Set y-axis limits for better visualization
    ax.set_ylim(0, 10000)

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

            legend_handles.append(bar_handle)
            legend_labels.append(sys)

    # Legend placed above the plot
    legend = ax.legend(
        legend_handles,
        legend_labels,
        ncol=4,  # 每行4个系统
        frameon=False,  # 无边框
        loc="upper center",
        bbox_to_anchor=(0.5, 1.14),  # 进一步降低图例位置，更贴近图表
        fontsize=46,  # 显著增大图例字体
        handlelength=1.8,  # 稍微增加图例标记长度以适配大字体
        handletextpad=0.4,  # 适当增加间距
        columnspacing=0.5,  # 增加列间距以适配大字体
    )

    # Add subtle background color
    ax.set_facecolor('white')

    # Enhance tick parameters
    ax.tick_params(axis='y', which='major', length=10, width=2.0, labelsize=65)
    ax.tick_params(axis='x', which='major', length=10, width=2.0, labelsize=48)

    # Save figure with high quality
    out_pdf = os.path.join(output_dir, "storage_vs_datavolume.pdf")
    fig.savefig(out_pdf, dpi=300, bbox_inches='tight', facecolor='white')
    print(f"Saved storage vs data volume figure to: {out_pdf}")

    return out_pdf


if __name__ == "__main__":
    plot_storage_vs_datavolume(output_dir=str(OUTPUT_DIR))
