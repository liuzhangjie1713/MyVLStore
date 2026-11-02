# VLStore

VLStore 是面向严格有序可信日志的 Go 存储引擎研究原型，包含可替换组件索引、
分页 BMB+Tree 内存组件、复用页面与证明算法的磁盘组件，以及引擎协调层。
支持可验证查询、一致性证明、原子批次、可选同步确认、后台 Flush 和崩溃尾部恢复。

完整架构、协议、文件格式和实验口径见 **[VLStore 设计方案](doc/VLStore设计方案.md)**。
论文实验规划、指标定义及套件建设顺序见 **[实验套件方案](doc/实验套件方案.md)**。

## 目录

| 目录 | 职责 |
|---|---|
| `index/` | 组件索引契约与默认 MMR 实现 |
| `memtable/` | 内存组件及共同测试、基准 |
| `disktable/` | 正文文件、磁盘索引、缓存与发布 |
| `component/` | 内存与磁盘共享的读取、证明和存储契约 |
| `engine/` | 生命周期、全局检查点、跨组件查询与证明、保存重开 |
| `model/`、`internal/` | 基础模型及共享实现 |
| `cmd/` | 单组件、Flush、数据集演示与写入/可信点查/范围实验运行器 |
| `doc/` | 统一设计方案、验证记录、历史资料和论文 |
| `scripts/bench/` | SSD写入/点查/范围矩阵、独立进程重复、核验与统计 |
| `scripts/plot/` | 实测结果绘图与历史图表，输出写入本地 artifacts |
| `data/`、`artifacts/` | 本地输入与实验产物，不提交数据文件 |

## 快速开始

使用 go.mod 指定的 Go 工具链；make check 另需 Python 3。

```bash
make check
go run ./cmd/bmbdemo -records 1024 -batch 17 -hash blake3
go run ./cmd/flushdemo -records 320 -write-buffer-size 32768 -batch 70 -hash sha256
go run ./cmd/datasetdemo -mode build -dir /tmp/vlstore-dataset -records 320 -write-buffer-size 32768
go run ./cmd/datasetdemo -mode append -dir /tmp/vlstore-dataset -records 100
go run ./cmd/datasetdemo -mode read -dir /tmp/vlstore-dataset -lo 120 -hi 620
```

build 使用新的实验目录，append 续写已有库。独立认证时，在 read 传入 `-root <可信写者保留的根>`。
统一使用 `engine.Open(cfg)`：`CreateIfMissing` 控制缺失时创建，`ErrorIfExists` 控制已有库报错，
二者默认 false；`ReadOnly=true` 打开已保存状态。`Checkpoint(ctx)` 显式保存，正常 `Close` 自动保存最新状态。
新库可写打开时，从检查点继续恢复完整批次并舍弃末尾未完成批次；校验损坏报错。
可写目录锁当前使用 Linux flock。旧 dataset v1 / VLSVLG01 数据保留只读支持，续写需重建。

`AppendBatch(rows)` 原子可见，默认不逐批同步；`AppendBatchWithOptions(rows, engine.WriteOptions{Sync: true})`
在成功返回前同步覆盖本批及此前连续历史的日志，无需等待全部磁盘索引导出。
成功返回全部条数，错误返回 0；I/O 或同步错误的结果可能不确定，恢复只接纳整个批次。
整批编码的记录头和正文最多 64MiB。`NoSync=true` 是跳过同步协议的实验模式，不能与同步写入组合。

写入默认启用记录间自适应哈希并行、哈希与日志重叠、有界临时缓冲复用，以及 slot 预计算和完整叶页认证优化。
`ValueHashWorkers` 默认4，实际并行度受批次工作量与GOMAXPROCS约束；`WriteOptimizations` 为执行策略位集合，
设为0可选择串行参考路径，或使用 `&^` 关闭单项。输入在调用期间须保持不变，返回后可立即复用。
默认仍为SHA-256；优化不改变日志/索引格式、可信根或耐久确认语义。
实现和分阶段消融见[写入流水线优化与消融实验](doc/写入流水线优化与消融实验-20261103.md)。

引擎通过 `WriteBufferSize`、`FlushQueueDepth`、`ReadCacheSize` 配置资源，默认分别为
64MiB、2、64MiB。写缓冲预算推导单组件容量 K（32 的倍数），读缓存预算由所有
磁盘组件的固定内部页和 LRU 共享。演示程序对应 `-write-buffer-size`、
`-flush-queue-depth`、`-read-cache-size`，大小以字节计；上例使用较小预算以展示组件切换。

组件索引默认 MMR，可通过 engine.Config.Index 注入其他实现；客户端匹配设置
engine.Verifier.Index，重开时继续通过 engine.Config.Index 匹配实现。
可信根及实现选择由调用方独立确定。

运行 make bench-smoke 检查基准入口；正式实验固定条件并重复取样。
SSD完整写入实验使用 [vlbench](cmd/vlbench/README.md)；已完成的60次试验见
[写入实验结果](doc/写入实验结果-20261102.md)，包含原始数据入口与PDF/SVG图。
可信点查询已完成50次独立进程测量，见[点查询实验结果](doc/点查询实验结果-20261102.md)。
可信范围查询已完成30配置×3次共90次测量，见[范围查询实验结果](doc/范围查询实验结果-20261102.md)。
存储占用已核对9配置×3份历史SSD数据集，见[存储占用实验结果](doc/存储占用实验结果-20261102.md)，包含空间放大、索引覆盖率与资源辅助指标。
[历史资料](doc/archive/README.md) 与旧图表均注明来源及适用范围。
