#!/usr/bin/env python3
# -*- coding: utf-8 -*-

import os
from _output import OUTPUT_DIR
from typing import Dict, List

import matplotlib.pyplot as plt
import numpy as np


def plot_verification_latency_vs_selectivity(output_dir: str) -> str:
    # Query selectivity labels
    selectivity_labels = ["0.01", "0.02", "0.05", "0.1"]
    x = np.arange(len(selectivity_labels), dtype=float)

    # Verification latency data (milliseconds)
    latency_ms: Dict[str, List[float]] = {
        "VLStore": [50.624, 91.936, 246.249, 380.67],
        "LedgerDB": [246.616, 491.058, 1137.88, 2473.76],
        "QLDB": [424.037, 845.817, 2118.39, 4238.34],
        "SQLLedger": [322.159, 620.35, 1425.43, 2944.16],
    }

    # Colors consistent with other plots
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

    # Matplotlib style
    plt.style.use('default')
    plt.rcParams["font.family"] = "sans-serif"
    plt.rcParams["font.sans-serif"] = ["Arial", "DejaVu Sans", "Liberation Sans", "Bitstream Vera Sans", "sans-serif"]
    plt.rcParams['font.size'] = 60  # 显著增大全局字体
    plt.rcParams['axes.linewidth'] = 1.5
    plt.rcParams['grid.linewidth'] = 1.0
    plt.rcParams['grid.alpha'] = 0.3

    # Figure
    fig, ax = plt.subplots(figsize=(20.0, 12.0), constrained_layout=True)

    # Plot latency lines
    for system, lats in latency_ms.items():
        ax.plot(
            x,
            lats,
            color=colors[system],
            marker=markers[system],
            markersize=45,
            markerfacecolor="white",
            markeredgewidth=2.0,
            markeredgecolor=colors[system],
            linewidth=8,
            label=system,
            zorder=4,
        )

    # Axes styling
    ax.set_ylabel("Verification Latency (ms)", fontsize=65, fontweight='normal', labelpad=20)
    ax.set_xticks(x)
    ax.set_xticklabels(selectivity_labels, fontsize=65)
    ax.set_xlabel("Query Selectivity", fontsize=65, fontweight='normal', labelpad=20)
    ax.set_yscale("log")

    # 设置更密集的y轴刻度
    from matplotlib.ticker import LogLocator
    ax.yaxis.set_major_locator(LogLocator(base=10, numticks=6))

    # Optional fixed limits (comment out to auto-scale)
    ax.set_ylim(10, 10000)

    # Grid
    #ax.grid(True, which="both", axis="y", linestyle=":", linewidth=1.0, alpha=0.4, zorder=1)
    ax.set_axisbelow(True)
    #ax.grid(True, which="minor", axis="y", linestyle=":", linewidth=0.5, alpha=0.2)

    # Legend
    legend = ax.legend(
        ncol=4,  # 水平排列所有系统
        frameon=False,  # 无边框
        loc="upper center",
        bbox_to_anchor=(0.5, 1.14),  # 进一步降低图例位置，更贴近图表
        fontsize=45,  # 显著增大图例字体
        handlelength=1.8,  # 稍微增加图例标记长度以适配大字体
        handletextpad=0.4,  # 适当增加间距
        columnspacing=0.5,  # 增加列间距以适配大字体
    )

    # Background and ticks
    ax.set_facecolor('white')
    ax.tick_params(axis='y', which='major', length=10, width=2.0, labelsize=65)
    ax.tick_params(axis='x', which='major', length=10, width=2.0, labelsize=65)

    # Save figure
    out_pdf = os.path.join(output_dir, "verification_vs_select.pdf")
    fig.savefig(out_pdf, dpi=300, bbox_inches='tight', facecolor='white')
    print(f"Saved verification latency vs selectivity figure to: {out_pdf}")

    return out_pdf


if __name__ == "__main__":
    plot_verification_latency_vs_selectivity(output_dir=str(OUTPUT_DIR))
