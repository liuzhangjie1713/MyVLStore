#!/usr/bin/env python3
# -*- coding: utf-8 -*-

import os
from _output import OUTPUT_DIR
import matplotlib.pyplot as plt
import matplotlib.patches as mpatches

def plot_legend_only(output_dir: str = str(OUTPUT_DIR), filename: str = "legend_systems.pdf"):
    # 系统名称、颜色和填充图案（与主图严格一致）
    systems = ["VLStore", "LedgerDB", "SQLLedger", "QLDB"]
    colors = {
        "VLStore": "#7fcdbb",
        "LedgerDB": "#2b83ba",
        "SQLLedger": "#e98f5a",
        "QLDB": "#ccad24",
    }
    hatches = {
        "VLStore": None,      # 实心
        "LedgerDB": "/",      # 斜线
        "SQLLedger": "\\",    # 反斜线
        "QLDB": "x",          # 交叉线
    }

    # 设置字体和样式
    plt.rcParams["font.family"] = "sans-serif"
    plt.rcParams["font.sans-serif"] = ["Arial", "DejaVu Sans", "Liberation Sans", "Bitstream Vera Sans", "sans-serif"]
    plt.rcParams["font.size"] = 45  # 与主图一致

    # 创建无坐标轴的画布
    fig, ax = plt.subplots(figsize=(20, 3))  # 宽度足够容纳4项，高度紧凑
    ax.axis("off")

    # 构建图例句柄
    legend_handles = []
    for sys in systems:
        if hatches[sys] is None:
            handle = mpatches.Rectangle((0, 0), 1, 1,
                                      facecolor=colors[sys],
                                      edgecolor='black',
                                      alpha=0.8)
        else:
            handle = mpatches.Rectangle((0, 0), 1, 1,
                                      facecolor="white",
                                      hatch=hatches[sys],
                                      edgecolor=colors[sys],
                                      linewidth=1.5)
        legend_handles.append(handle)

    # 添加图例（水平排列）
    ax.legend(
        legend_handles,
        systems,
        ncol=len(systems),
        frameon=False,
        loc='center',
        fontsize=44,
        handlelength=1.8,
        handletextpad=0.4,
        columnspacing=0.8,
    )

    # 保存
    os.makedirs(output_dir, exist_ok=True)
    output_path = os.path.join(output_dir, filename)
    fig.savefig(output_path, dpi=300, bbox_inches="tight", facecolor="white")
    print(f"✅ Legend saved to: {output_path}")
    plt.close(fig)


if __name__ == "__main__":
    plot_legend_only()
