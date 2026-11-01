#!/usr/bin/env python3
# -*- coding: utf-8 -*-

import os
import matplotlib.pyplot as plt
import numpy as np


def plot_bmb_fanout_performance(output_dir: str) -> str:
    """绘制BMB+Tree fanout对写性能的影响"""
    
    # BMB+Tree fanout数据
    fanouts = [2, 4, 8, 16, 32, 64, 128]
    latencies_ms = [10.813, 7.855, 6.982, 6.723, 7.019, 7.959, 9.861]
    
    # 计算吞吐量: qps = 1 / latency_seconds，并转换为10^5 ops单位
    throughputs = [1.0 / (lat / 1000000.0) / 100000.0 for lat in latencies_ms]
    
    os.makedirs(output_dir, exist_ok=True)

    # Matplotlib style
    plt.style.use("default")
    plt.rcParams["font.family"] = "sans-serif"
    plt.rcParams["font.sans-serif"] = ["Arial", "DejaVu Sans", "Liberation Sans", "Bitstream Vera Sans", "sans-serif"]
    plt.rcParams["font.size"] = 45
    plt.rcParams["axes.linewidth"] = 1.5
    plt.rcParams["grid.linewidth"] = 1.0
    plt.rcParams["grid.alpha"] = 0.3

    # Figure and axes
    fig, ax_tput = plt.subplots(figsize=(22.0, 12.0), constrained_layout=True)

    # --- 修改部分：将吞吐量折线图改为柱形图 ---
    # 计算每个柱子的宽度，使其在对数刻度上看起来协调
    bar_widths = [f * 0.5 for f in fanouts]
    bar_tput = ax_tput.bar(
        fanouts,
        throughputs,
        width=bar_widths,
        color="#7fcdbb",      # VLStore绿色
        edgecolor="#4d9270",
        linewidth=2,
        zorder=4,
        label="Throughput"     # 为图例添加标签
    )
    # ------------------- 修改结束 -------------------

    # Primary axis styling
    ax_tput.set_ylabel("Throughput (10$^5$ ops)", fontsize=65, fontweight="normal", labelpad=20)
    ax_tput.set_xlabel("BMB+Tree Fanout", fontsize=65, fontweight="normal", labelpad=20)
    ax_tput.set_xscale("log", base=2)
    ax_tput.set_yscale("linear")
    
    # 设置x轴刻度为2的幂次
    ax_tput.set_xticks(fanouts)
    ax_tput.set_xticklabels([str(f) for f in fanouts], fontsize=65, fontweight="normal")
    
    # 手动设置y轴刻度
    ax_tput.set_yticks([1, 1.2, 1.4, 1.6, 1.8, 2])
    ax_tput.set_yticklabels(['1', '1.2', '1.4', '1.6', '1.8', '2'], fontsize=60)
    ax_tput.set_axisbelow(True)

    # Secondary latency axis
    ax_lat = ax_tput.twinx()
    ax_lat.set_ylabel("Latency (us)", fontsize=65, fontweight="normal", labelpad=20)
    
    # Latency line
    line_lat = ax_lat.plot(
        fanouts,
        latencies_ms,
        color="#555555",
        marker="s",
        markersize=45,
        markerfacecolor="white",
        markeredgewidth=2,
        markeredgecolor="#555555",
        linewidth=8,
        linestyle="--",
        zorder=4,
        label="Latency"  # 为图例添加标签
    )
    
    # 设置合适的y轴范围
    ax_tput.set_ylim(0.9, 2.1)
    ax_lat.set_ylim(6, 12)

    # Background and ticks
    ax_tput.set_facecolor("white")
    ax_lat.set_facecolor("white")
    ax_tput.tick_params(axis="y", which="major", length=10, width=2.0, labelsize=65)
    ax_lat.tick_params(axis="y", which="major", length=10, width=2.0, labelsize=65)
    ax_tput.tick_params(axis="x", which="major", length=10, width=2.0, labelsize=65)
    
    # --- 修改部分：更新图例的创建方式 ---
    # 合并两个坐标轴的图例项
    handles1, labels1 = ax_tput.get_legend_handles_labels()
    handles2, labels2 = ax_lat.get_legend_handles_labels()
    
    legend = ax_tput.legend(
        handles1 + handles2,
        labels1 + labels2,
        ncol=2,
        frameon=False,
        loc="upper center",
        bbox_to_anchor=(0.5, 1.18),
        fontsize=56,
        handlelength=2.0,
        handletextpad=0.5,
        columnspacing=1.0,
    )
    # ------------------- 修改结束 -------------------

    # Save
    out_pdf = os.path.join(output_dir, "bmb_fanout_performance.pdf")
    fig.savefig(out_pdf, dpi=300, bbox_inches="tight", facecolor="white")
    print(f"Saved BMB+Tree fanout performance figure to: {out_pdf}")

    plt.close()
    return out_pdf


if __name__ == "__main__":
    plot_bmb_fanout_performance(output_dir=os.path.join("figs"))