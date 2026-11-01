# 共同工作负载与实验入口

`Implementations()` 将名称、构造器和独立验证器一起注册。当前只有 `bmbtree`；新 baseline 在此接入后，自动参加相同测试和基准。

`OrderedRecords` 生成相同的 16B 偶数键与确定性正文，奇数键用于未命中查询。`AppendInBatches` 统一批次切分，不跨组件自动续写。组件容量和停止边界由实验配置指定。

```bash
go test ./memtable/bench -v
go test ./memtable/bench -run '^$' -bench . -benchmem -benchtime=1x
go test ./memtable/bench -run '^$' -bench . -benchmem -benchtime=1s -count=5 -cpu=1
```

- `BenchmarkAppend`：一个完整 32768 条组件为一次 op，包含创建、共同 MemoryValues、正文复制与哈希、批量发布及索引更新。
- `BenchmarkVerifiedQuery`：历史点查、近期点查、128 条范围、跨页边界和未命中，分别测生成与验证。点查调用 `ProveGet/VerifyGet`，范围调用 `ProveRange/VerifyRange`。生成包含实际结果正文读取，验证计入正文哈希。
- `BenchmarkConsistency`：1055 -> 32800，分别测生成、验证和字段负载。

所有基准通过公共接口调用，具体节点操作保留在算法内部。原生算法微基准可留在具体实现包，用于单独检查接口适配开销。

基础契约测试始终运行。某种证明返回 `ErrUnsupported` 时，只跳过该能力的测试/基准，并显示不支持，不把它记作零耗时或零字节。证明负载与实际序列化大小、预留 Arena 与总内存应分开报告。
