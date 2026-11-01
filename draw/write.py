#!/usr/bin/env python3
# -*- coding: utf-8 -*-

import os
from typing import Dict, List

import matplotlib.pyplot as plt
import matplotlib.patches as mpatches
import numpy as np


def milliseconds_to_seconds(values_ms: List[float]) -> List[float]:
    return [v / 1000.0 for v in values_ms]


def plot_single_point_performance(output_dir: str, dataset: str, latency_data: Dict[str, float]) -> str:
    # Systems and labels
    #systems = ["VLStore", "VLStore-MB", "LedgerDB", "SQLLedger", "QLDB"]
    systems = ["VLStore", "LedgerDB", "SQLLedger", "QLDB"]

    # Compute throughput: qps = 1 / latency_seconds
    throughput: Dict[str, float] = {
        sys: 1.0 / (latency_data[sys] / 1000000.0) for sys in systems
    }

    # Colors consistent with other plots
    colors = {
        "VLStore": "#7fcdbb",      # light green
        #"VLStore-MB": "#4d9270",   # darker green for VLStore-MB
        "LedgerDB": "#2b83ba",     # darker blue
        "SQLLedger": "#e98f5a",    # light orange
        "QLDB": "#ccad24",         # deep yellow
    }

    # 设置不同系统的填充图案
    hatches = {
        "VLStore": None,          # 无图案（实心）
        #"VLStore-MB": ".",        # 点状图案
        "LedgerDB": "/",        # 斜杠
        "SQLLedger": "\\",       # 反斜杠
        "QLDB": "x",            # 交叉
    }

    os.makedirs(output_dir, exist_ok=True)

    # Matplotlib style
    plt.style.use("default")
    plt.rcParams["font.family"] = "sans-serif"
    plt.rcParams["font.sans-serif"] = ["Arial", "DejaVu Sans", "Liberation Sans", "Bitstream Vera Sans", "sans-serif"]
    plt.rcParams["font.size"] = 45  # 显著增大全局字体
    plt.rcParams["axes.linewidth"] = 1.5
    plt.rcParams["grid.linewidth"] = 1.0
    plt.rcParams["grid.alpha"] = 0.3

    # X positions
    x = np.arange(len(systems), dtype=float)

    # Figure and axes
    fig, ax_tput = plt.subplots(figsize=(22.0, 12.0), constrained_layout=True)

    # Throughput bars - 为每个系统单独创建柱子以支持不同的填充图案
    bars = []
    for i, sys in enumerate(systems):
        if hatches[sys] is None:
            # 实心柱子，使用颜色填充
            bar = ax_tput.bar(
                x[i],
                throughput[sys],
                width=0.45,
                color=colors[sys],
                alpha=0.8,
                edgecolor="black",
                linewidth=1.5,
                zorder=3,
            )
        else:
            # 带图案的柱子，白色底色+彩色图案
            bar = ax_tput.bar(
                x[i],
                throughput[sys],
                width=0.45,
                facecolor="white",  # 白色底色
                hatch=hatches[sys],
                edgecolor=colors[sys],  # 使用系统颜色作为图案和边框颜色
                linewidth=1.5,
                zorder=3,
            )
        bars.extend(bar)

    # Primary axis styling
    ax_tput.set_ylabel("Throughput (ops)", fontsize=65, fontweight="normal", labelpad=20)
    ax_tput.set_xticks(x)
    ax_tput.set_xticklabels(systems, fontsize=60, fontweight="normal")
    ax_tput.set_xlabel("Systems", fontsize=65, fontweight="normal", labelpad=20)
    ax_tput.set_yscale("log")
    
    # 设置更密集的y轴刻度
    from matplotlib.ticker import LogLocator
    ax_tput.yaxis.set_major_locator(LogLocator(base=10, numticks=6))
    #ax_tput.grid(True, which="both", axis="y", linestyle=":", linewidth=1.0, alpha=0.4, zorder=1)
    ax_tput.set_axisbelow(True)

    # Secondary latency axis
    ax_lat = ax_tput.twinx()
    ax_lat.set_ylabel("Latency (s)", fontsize=65, fontweight="normal", labelpad=20)
    ax_lat.set_yscale("log")
    
    # 设置延迟轴的刻度
    ax_lat.yaxis.set_major_locator(LogLocator(base=10, numticks=4))

    # Latency line (seconds)
    lats_s = [latency_data[sys] / 1000000.0 for sys in systems]
    ax_lat.plot(
        x,
        lats_s,
        color="#555555",
        marker="o",
        markersize=45,
        markerfacecolor="white",
        markeredgewidth=1.8,
        markeredgecolor="#555555",
        linewidth=8,
        zorder=4,
    )
    ax_lat.set_ylim(0.000001, 0.0001)
    ax_tput.set_ylim(1000, 1000000)
    
    # # Create custom legend handles with hatching patterns
    # legend_handles = []
    # for sys in systems:
    #     if hatches[sys] is None:
    #         # 实心图例项
    #         handle = mpatches.Rectangle((0, 0), 1, 1, 
    #                                   facecolor=colors[sys], 
    #                                   edgecolor='black',
    #                                   alpha=0.8)
    #     else:
    #         # 带图案的图例项，白色底色+彩色图案
    #         handle = mpatches.Rectangle((0, 0), 1, 1, 
    #                                   facecolor="white", 
    #                                   hatch=hatches[sys],
    #                                   edgecolor=colors[sys])
    #     legend_handles.append(handle)
    
    # # Legend placed above the plot
    # legend = ax_tput.legend(
    #     legend_handles,
    #     systems,
    #     ncol=5,  # 水平排列所有系统（现在有5个系统）
    #     frameon=False,  # 无边框
    #     loc="upper center",
    #     bbox_to_anchor=(0.5, 1.14),  # 进一步降低图例位置，更贴近图表
    #     fontsize=44,  # 显著增大图例字体
    #     handlelength=1.8,  # 稍微增加图例标记长度以适配大字体
    #     handletextpad=0.4,  # 适当增加间距
    #     columnspacing=0.5,  # 增加列间距以适配大字体
    # )

    # Background and ticks
    ax_tput.set_facecolor("white")
    ax_lat.set_facecolor("white")

    ax_tput.tick_params(axis="y", which="major", length=10, width=2.0, labelsize=65)
    ax_lat.tick_params(axis="y", which="major", length=10, width=2.0, labelsize=65)
    ax_tput.tick_params(axis="x", which="major", length=10, width=2.0, labelsize=60)
    ax_lat.tick_params(axis="x", which="major", length=10, width=2.0, labelsize=60)
    #ax_tput.grid(True, which="minor", axis="y", linestyle=":", linewidth=0.5, alpha=0.2)
    #ax_lat.grid(True, which="minor", axis="y", linestyle=":", linewidth=0.5, alpha=0.2)

    # Save
    out_pdf = os.path.join(output_dir, f"wtite_performance_{dataset}.pdf")
    fig.savefig(out_pdf, dpi=300, bbox_inches="tight", pad_inches=0.5,facecolor="white")
    print(f"Saved write performance figure to: {out_pdf}")

    plt.close()
    return out_pdf


def generate_all_write_performance_plots(output_dir: str):
    """生成所有三个数据集的写入性能图"""
    
    # 三个数据集的延迟数据
    datasets_data = {
        "synthetic": {
            "VLStore": 7.121,
            #"VLStore-MB": 15.521,
            "LedgerDB": 23.891,
            "SQLLedger": 35.128,
            "QLDB": 61.393,
        },
        "health": {
            "VLStore": 6.821,
            #"VLStore-MB": 13.821,
            "LedgerDB": 19,
            "SQLLedger": 31.051,
            "QLDB": 59.235,
        },
        "zookeeper": {
            "VLStore": 6.98,
            #"VLStore-MB": 13.98,
            "LedgerDB": 21.14,
            "SQLLedger": 32.345,
            "QLDB": 60.058,
        }
    }
    
    # 为每个数据集生成图片
    for dataset_name, latency_data in datasets_data.items():
        plot_single_point_performance(output_dir, dataset_name, latency_data)
        

if __name__ == "__main__":
    generate_all_write_performance_plots(output_dir=os.path.join("figs")) 