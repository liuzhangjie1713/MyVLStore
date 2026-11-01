# 历史论文绘图脚本

这些脚本从原 `draw/` 迁入，使用脚本内的历史数据，不读取当前 Go 基准结果。
数值、单位换算及论文结论尚未按新实现重新核验；生成图只能用于复现历史资料。
原有 PDF 保留在 [历史图表](../../doc/references/figures/)。

在仓库根目录运行：

```bash
python3 -m venv .venv
.venv/bin/pip install -r scripts/plot/requirements.txt
.venv/bin/python scripts/plot/bmb.py
```

新输出统一写入被忽略的 `artifacts/plots/`，不会覆盖归档 PDF。
`make plots-check` 只检查语法，无需安装绘图库。
