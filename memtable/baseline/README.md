# 内存组件 baseline

后续具体 baseline 放在本目录的独立子包中，实现 `memtable.MemTable`、`Snapshot` 与独立 `Verifier`。

在 `memtable/bench.Implementations()` 注册构造器与验证器，即可参加共同正确性检查和性能实验。共同数据模型来自 `model`，正文存储使用 `memtable.ValueStore`。

当前先完成接口与目录重构，尚未选定新的 baseline 算法。旧内存树的查询提交缓冲页、活节点证明等行为不满足新契约，已清理，不将其包装为可用 baseline。某实现确实不支持某类证明时应返回 `memtable.ErrUnsupported`，实验应标记不支持。
