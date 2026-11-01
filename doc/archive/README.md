# 历史资料及来源

当前方案以 [VLStore设计方案](../VLStore设计方案.md) 为准。本目录保留历史原文，
其中的协议、包路径、实现安排与实验数字可能已经被后续修订替代。

| 来源 | 当前归宿 |
|---|---|
| [分页 BMB 原始附件](bmb-paged-attachment.md) | 主方案的 BMB、页面布局及一致性章节；三元组根和旧定位字段已修订 |
| [引擎 MMR v1 设计](engine_mmr_v1.md) | 主方案的索引、全局检查点和生命周期章节；索引已抽象为独立模块 |
| 重构前根 README、内存/磁盘/引擎/基准 README | 内容融合至主方案；完整原文可从提交 `825cbb553be2866a3de08174d3d0076555bd564f` 读取 |
| 原论文 | [原始 PDF](../references/_VLDB_26__VLStore.pdf) |
| 原 `draw/figs` | [历史图表](../references/figures/)；不代表当前实现的测量结果 |
| 本地实验报告 | [实验资料索引](experiment-index.md)；原始产物保留在本地 `artifacts/` |

查看重构前某份模块说明，例如：

```bash
git show 825cbb5:memtable/bmbtree/README.md
```
