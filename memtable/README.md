# 可替换内存组件

根包只保存共享契约、配置、错误值及内存键值记录存储；它不导入具体算法。数据类型统一来自 `VLStore/model`。

- `MemTable`：批量追加、取得不可变 `Snapshot`。
- `Snapshot`：记录数、满载状态、检查点、普通点查/范围查询、可信点查/范围查询、一致性证明生成。
- `Checkpoint`：实现标识、格式版本、可信根对应的描述符、记录数和键界。具体内容由实现保存。
- `Proof`：具体结构由算法管理，共同层只访问格式版本和字段负载大小。
- `Verifier`：独立验证可信查询和前缀一致性，不持有树或正文存储。
- `ValueStore`：并发可读的追加完整记录存储，`AppendBatch([]Record)` 返回 `[]RecordRef`，`Read/ReadBatch` 返回完整记录；文件实现位于 `disktable`。
- `IndexExporter`：实现可选的原生页导出能力。

当前 BMB+Tree 入口在 `bmbtree`，共享算法在 `internal/bmb`，通过 `Tree.Snapshot()` 与 `Verifier{}` 接入。替代实现位于 `baseline`，由 `bench.Implementations()` 组装。原生类型返回值和公共接口返回值通过适配层转换，避免要求所有实现使用同一份证明数据结构。

内存与磁盘共用读取和证明算法，BMB 写入规则与承诺协议保持不变。快照稳定性、闭区间有序结果、批次原子发布、输入/输出所有权及独立锚定根是共同测试的约束。证明能力不支持时明确返回 `ErrUnsupported`，对应证明测试/基准单独跳过，基础读写测试继续执行。
