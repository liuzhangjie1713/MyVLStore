#!/usr/bin/env python3
# -*- coding: utf-8 -*-

import os
from typing import Dict, List

import matplotlib.pyplot as plt
import matplotlib.patches as mpatches
import numpy as np


def milliseconds_to_seconds(values_ms: List[float]) -> List[float]:
    return [v / 1000.0 for v in values_ms]


def plot_throughput_latency_vs_selectivity(output_dir: str, dataset: str, latency_data: Dict[str, List[float]]) -> str:
    # Query selectivity values and labels
    selectivity_labels = ["0.01", "0.02", "0.05", "0.1"]

    throughput: Dict[str, List[float]] = {
        system: [1.0 / (lat_ms / 1000.0) for lat_ms in lats_ms]
        for system, lats_ms in latency_data.items()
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
    plt.rcParams['font.family'] = "sans-serif"
    plt.rcParams["font.sans-serif"] = ["Arial", "DejaVu Sans", "Liberation Sans", "Bitstream Vera Sans", "sans-serif"]
    plt.rcParams['font.size'] = 52  # 显著增大全局字体
    plt.rcParams['axes.linewidth'] = 1.5
    plt.rcParams['grid.linewidth'] = 1.0
    plt.rcParams['grid.alpha'] = 0.3

    x = np.arange(len(selectivity_labels), dtype=float)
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
    ax_tput.set_xticklabels(selectivity_labels, fontsize=65)
    ax_tput.set_xlabel("Query Selectivity", fontsize=65, fontweight='normal', labelpad=20)
    ax_tput.set_yscale("log")
    
    # Enhanced grid
    #ax_tput.grid(True, which="both", axis="y", linestyle=":", linewidth=1.0, alpha=0.4, zorder=1)
    ax_tput.set_axisbelow(True)
    
    # Set y-axis limits for better visualization
    ax_tput.set_ylim(0.01, 100)

    # Secondary y-axis for Latency with enhanced styling
    ax_lat = ax_tput.twinx()
    ax_lat.set_ylabel("Latency (s)", fontsize=65, fontweight='normal', labelpad=20)
    ax_lat.set_yscale("log")

    # 设置延迟轴的刻度
    from matplotlib.ticker import LogLocator
    ax_lat.yaxis.set_major_locator(LogLocator(base=10, numticks=6))

    # Plot latency as lines with enhanced markers
    for system, lats_ms in latency_data.items():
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
    #     fontsize=42,  # 显著增大图例字体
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
    out_pdf = os.path.join(output_dir, f"range_vs_select_{dataset}.pdf")
    fig.savefig(out_pdf, dpi=300, bbox_inches='tight', pad_inches=0.5, facecolor='white')
    print(f"Saved range vs select figure to: {out_pdf}")

    plt.close()
    return out_pdf


def generate_all_range_vs_select_plots(output_dir: str):
    """生成所有三个数据集的范围查询vs选择性图"""
    
    # 三个数据集的延迟数据
    datasets_data = {
        "synthetic": {
            "VLStore": [34.419951, 66.228515, 151.71218, 287.863498],
            "LedgerDB": [251.657, 465.587, 1034.16, 2011.09],
            "SQLLedger": [983.837, 1704.11, 4309.71, 8521.48],
            "QLDB": [1853.29, 3360.18, 8281.74, 18768.1],
        },
        "health": {
            "VLStore":   [30.538369, 56.061833, 133.888871, 259.786461],
            "LedgerDB":  [167.988,   308.392,   827.649,    1492.06],
            "SQLLedger": [704.244,   1439.11,   3492.08,    7063.05],
            "QLDB":      [1257.46,   2260.79,   5847.92,    12124.8],
        },
        "zookeeper": {
            "VLStore":   [26.12563, 54.398204, 130.414245, 268.021585],
            "LedgerDB":  [135.829, 282.267, 713.754, 1433.33],
            "SQLLedger": [649.925, 1269.16, 3192.44, 6266.1],
            "QLDB":      [1249.51, 3241.02, 7616.72, 17100.0],
        }
    }
    
    # 为每个数据集生成图片
    for dataset_name, latency_data in datasets_data.items():
        plot_throughput_latency_vs_selectivity(output_dir, dataset_name, latency_data)


if __name__ == "__main__":
    generate_all_range_vs_select_plots(output_dir=os.path.join("figs"))
