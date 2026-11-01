#!/usr/bin/env python3
# -*- coding: utf-8 -*-

import os
from _output import OUTPUT_DIR
import matplotlib.pyplot as plt
import matplotlib.patches as mpatches
from matplotlib.legend_handler import HandlerTuple


def plot_legend_impact(output_dir: str = str(OUTPUT_DIR), filename: str = "legend_impact.pdf"):
    # 配置系统样式（必须与主图完全一致）
    systems = ["VLStore", "LedgerDB", "SQLLedger", "QLDB"]
    colors = {
        "VLStore": "#7fcdbb",
        "LedgerDB": "#2b83ba",
        "SQLLedger": "#e98f5a",
        "QLDB": "#ccad24",
    }
    hatches = {
        "VLStore": None,
        "LedgerDB": "/",
        "SQLLedger": "\\",
        "QLDB": "x",
    }
    markers = {
        "VLStore": "o",
        "LedgerDB": "s",
        "SQLLedger": "^",
        "QLDB": "D",
    }

    # 字体设置（与主图一致）
    plt.rcParams["font.family"] = "sans-serif"
    plt.rcParams["font.sans-serif"] = ["Arial", "DejaVu Sans", "Liberation Sans", "Bitstream Vera Sans", "sans-serif"]
    plt.rcParams["font.size"] = 45  # 与主图 legend 字体一致

    # 创建无坐标轴画布
    fig, ax = plt.subplots(figsize=(20, 3))  # 宽度足够，高度紧凑
    ax.axis("off")

    # 构建复合图例句柄
    legend_handles = []
    legend_labels = []

    for sys in systems:
        # 柱形部分
        if hatches[sys] is None:
            bar_handle = mpatches.Rectangle((0, 0), 1, 1,
                                          facecolor=colors[sys],
                                          edgecolor='black',
                                          alpha=0.8)
        else:
            bar_handle = mpatches.Rectangle((0, 0), 1, 1,
                                          facecolor="white",
                                          hatch=hatches[sys],
                                          edgecolor=colors[sys])

        # 折线+标记部分
        line_handle = plt.Line2D([0], [0],
                                color=colors[sys],
                                marker=markers[sys],
                                markersize=10,
                                markerfacecolor="white",
                                markeredgewidth=2.0,
                                markeredgecolor=colors[sys],
                                linewidth=2.2,
                                linestyle='-')

        # 组合成垂直堆叠的图例项
        legend_handles.append((bar_handle, line_handle))
        legend_labels.append(sys)

    # 创建图例
    legend = ax.legend(
        legend_handles,
        legend_labels,
        ncol=len(systems),
        frameon=False,
        loc='center',
        fontsize=44,
        handlelength=1.8,
        handletextpad=0.4,
        columnspacing=0.8,
        handler_map={tuple: HandlerTuple(ndivide=None, pad=0)},
    )

    # 保存
    os.makedirs(output_dir, exist_ok=True)
    output_path = os.path.join(output_dir, filename)
    fig.savefig(output_path, dpi=300, bbox_inches='tight', pad_inches=0.2, facecolor='white')
    print(f"✅ Impact legend saved to: {output_path}")
    plt.close(fig)


if __name__ == "__main__":
    plot_legend_impact()
