#!/usr/bin/env python3
# -*- coding: utf-8 -*-

import os
from _output import OUTPUT_DIR
import matplotlib.pyplot as plt
import numpy as np

def plot_latency_breakdown(output_dir: str) -> str:
    # Data: range labels
    range_labels = ["10000", "20000", "50000", "100000"]

    # Latency data in milliseconds for each component
    load_key_times = [7.0, 11.795132, 21.9, 40.0]
    read_value_times = [21.267287, 46.463254, 92.150017, 172.7125]
    generate_proof_times = [7.162449, 12.141094, 30.877726, 60.9541]

    # Enhanced visual config with softer colors
    colors = {
        "LoadKey": "#7fcdbb",      # light green
        "ReadValue": "#ccad24",    # deep yellow
        "GenerateProof": "#e98f5a" # light orange
    }

    # 设置不同组件的填充图案
    hatches = {
        "LoadKey": None,          # 无图案（实心）
        "ReadValue": "/",         # 斜杠
        "GenerateProof": "\\",     # 交叉
    }

    # Matplotlib style
    plt.style.use('default')
    plt.rcParams["font.family"] = "sans-serif"
    plt.rcParams["font.sans-serif"] = ["Arial", "DejaVu Sans", "Liberation Sans", "Bitstream Vera Sans", "sans-serif"]
    plt.rcParams['font.size'] = 52
    plt.rcParams['axes.linewidth'] = 1.5
    plt.rcParams['grid.linewidth'] = 1.0
    plt.rcParams['grid.alpha'] = 0.3

    # Create figure
    fig, ax = plt.subplots(figsize=(20.0, 12.0), constrained_layout=True)

    x = np.arange(len(range_labels))
    width = 0.4  # bar width

    # Plot grouped bars
    rects1 = ax.bar(x, load_key_times, width, label='LoadKey',
                    color=colors["LoadKey"], edgecolor='black', linewidth=1.5)

    rects2 = ax.bar(x, read_value_times, width, label='ReadValue',
                    color="white", edgecolor=colors["ReadValue"],
                    hatch=hatches["ReadValue"], linewidth=1.5,
                    bottom=load_key_times)

    rects3 = ax.bar(x, generate_proof_times, width, label='GenerateProof',
                    color="white", edgecolor=colors["GenerateProof"],
                    hatch=hatches["GenerateProof"], linewidth=1.5,
                    bottom=[i+j for i,j in zip(load_key_times, read_value_times)])

    # Customize the plot
    ax.set_ylabel("Latency (ms)", fontsize=65, fontweight='normal', labelpad=20)
    ax.set_xlabel("Query Range", fontsize=65, fontweight='normal', labelpad=20)

    # Set x-axis ticks
    ax.set_xticks(x)
    ax.set_xticklabels(range_labels, fontsize=65)

    y_ticks = np.arange(0, 301, 50)
    plt.yticks(y_ticks, fontsize=65)

    # Enhance tick parameters
    ax.tick_params(axis='y', which='major', length=10, width=2.0, labelsize=65)
    ax.tick_params(axis='x', which='major', length=10, width=2.0, labelsize=65)

    # Add legend
    legend = ax.legend(
        ncol=3,
        frameon=False,
        loc="upper center",
        bbox_to_anchor=(0.5, 1.14),
        fontsize=46,  # 显著增大图例字体
        handlelength=2.0,  # 稍微增加图例标记长度以适配大字体
        handletextpad=0.8,  # 适当增加间距
        columnspacing=1.0,  # 增加列间距以适配大字体
    )

    # Set background color
    ax.set_facecolor('white')
    fig.patch.set_facecolor('white')

    # Create output directory if it doesn't exist
    os.makedirs(output_dir, exist_ok=True)

    # Save figure
    out_pdf = os.path.join(output_dir, "latency_breakdown.pdf")
    fig.savefig(out_pdf, dpi=300, bbox_inches='tight', facecolor='white')
    print(f"Saved latency breakdown figure to: {out_pdf}")

    return out_pdf

if __name__ == "__main__":
    plot_latency_breakdown(output_dir=str(OUTPUT_DIR))
