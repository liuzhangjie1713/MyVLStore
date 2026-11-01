# VLStore

VLStore 是面向论文研究的 Go 存储引擎原型。当前代码提供可替换的内存组件接口、分页 BMB+Tree、共用页面与证明核心的磁盘组件，普通 MMR 顶层索引、全局可信查询与一致性证明，以及自动切流和后台 Flush 流程。

数据严格有序追加，正文先写入配对的 `.vlog`。组件写满后，冻结页面原样导出为 `.idx`，再用相同检查点发布磁盘查询入口。组件继续使用同一个独立验证器；引擎以全局检查点组合组件承诺，认证跨组件查询完整性和历史前缀。已支持保存实验数据集并在后续进程中只读重开，未满尾组件从键值日志重建。

## 目录

```text
model/                       全引擎共享数据类型
memtable/
    interface.go             MemTable、Snapshot、Checkpoint、Proof、Verifier 契约
    memory_values.go         共同的内存键值记录存储
    bmbtree/                 BMB 内存组件入口与公开 API 回归测试
    baseline/                后续 baseline 的独立子包
    bench/                   实现目录、共同工作负载、契约测试与端到端基准
disktable/
    value_file.go            完整键值日志、连续记录读取和尾组件重放
    bmb_table.go             只读磁盘组件及内部页缓存
    flush.go                 同步、临时文件发布、打开磁盘视图
internal/bmb/                BMB 构树、页编码、统一读取与证明算法
internal/mmr/                只追加 MMR、连续叶多重证明与规范扩展
engine/                      全局检查点、跨组件查询/验证、一致性证明与后台流水线
cmd/bmbdemo/                  单内存组件演示及原生索引页导出
cmd/flushdemo/                后台 Flush 与前后证明一致性的完整示例
cmd/datasetdemo/              分进程构建、保存与只读重开实验数据集
docs/design/                 原始设计附件
_VLDB_26__VLStore.pdf         论文原文
```

`draw/figs` 保留历史论文图片作为资料，不代表当前实现的实验结果。

## 依赖边界

- `model` 只定义数据，不依赖内存组件或磁盘组件。
- `memtable` 根包只依赖 `model` 和标准库，不导入具体算法。
- `internal/bmb` 提供 BMB 共享算法；`memtable/bmbtree` 保留内存组件入口，`disktable` 通过页面来源接入同一个读取器。
- `disktable.ValueFile` 只依赖 `model` 和标准库，隐式满足 `ValueStore` 与可选 `BatchValueReader`。磁盘 BMB 依赖共享核心。
- 实现选择由 `memtable/bench` 或 `cmd` 完成，避免父包与子包循环引用。

## 固定接口

`MemTable` 提供 `AppendBatch` 和 `Snapshot`。不可变 Snapshot 固定一个已发布版本，提供普通点查/范围查询、可信点查/范围查询和前缀一致性证明。独立 Verifier 只接受可信根、检查点、查询结果和证明，不访问服务器的树或 ValueStore。

公共契约包括：

- 批次非空，输入键严格递增且唯一，允许第一条键为零；整个批次成功后才发布。
- 范围查询为闭区间，输出按键递增，未命中也可以生成证明。
- 写入返回后调用方可修改输入；读取正文归调用方所有。
- 查询与生成证明不修改根；旧 Snapshot 和旧证明不受后续写入影响。
- 各实现保留自己的检查点和证明结构，由匹配的验证器认证。调用方必须独立锚定 Root。
- 真正缺失的证明能力返回 `ErrUnsupported`，共同测试和基准单独标记不支持。

类型和签名见 [memtable/interface.go](memtable/interface.go)。BMB 的协议、页面布局及证明算法见 [实现说明](memtable/bmbtree/README.md)。

## 公共模型与正文存储

`model` 定义 16B 大端 `Key`、变长 `Value`、32B `Digest`、哈希算法标识、`Record`、`RecordRef`、`Entry` 和 `RecordHeader`。实现不得重新定义另一套键和值格式。

`memtable.ValueStore` 接收和返回完整 `Record`。默认内存存储使用 `MemoryValues`；文件存储使用 `disktable.ValueFile`。`RecordRef{Offset,Size}` 指向完整 `[Key(16B)|ValueLength(4B)|Value]`，Size 包含 20B 记录头。文件以 8B `VLSVLG01` 开头，没有 BatchHeader。位置和长度不参与内容承诺，读取时核对日志键与索引键，实际正文由查询证明认证。

BMB 保持检查点 v2 的 163B 编码、根定义、范围证明 v1 和压缩一致性证明 v2 不变。4096B 页与 64B 槽大小不变，叶槽末尾改为两个 uint64：RecordOffset 和 RecordSize；索引文件标识升级为 `BMBPG003`。旧的纯正文日志和 `BMBPG002` 实验文件需要重新生成。原生页导出是可选能力，不强加给其他算法。

## 运行

```bash
go test ./...
go test -race ./...
go vet ./...

go run ./cmd/bmbdemo -records 98 -batch 70 -capacity 128 -hash sha256
go run ./cmd/bmbdemo -records 1024 -batch 17 -hash blake3 \
  -values /tmp/vlstore-values.dat -index /tmp/vlstore-index.dat

go run ./cmd/flushdemo -records 320 -capacity 96 -batch 70 -hash blake3

go test ./memtable/bench -run '^$' -bench . -benchmem -benchtime=1x
go test ./disktable -run '^$' -bench . -benchmem -benchtime=1x
go test ./engine -run '^$' -bench '^BenchmarkGlobalIndex$' -benchmem -benchtime=1x
go test ./internal/bmb -run '^$' -bench '^BenchmarkConsistencyFormats$' \
  -benchmem -benchtime=200ms -count=5 -cpu=1
VLSTORE_FULL_CAPACITY=1 go test ./internal/bmb -run '^TestCompactFullCapacity$' -v
```

索引页导出要求写满组件。`-benchtime=1x` 只检查基准入口；正式论文测量需要固定条件和重复样本。

## 磁盘组件与 Flush

详见 [磁盘设计和实验入口](disktable/README.md) 与 [引擎生命周期](engine/README.md)。`OpenBMB` 可直接打开导出的冻结索引，提供与内存相同的原生查询/证明方法和 `Snapshot()` 公共接口。`cmd/bmbdemo -index` 仅演示页导出；完整的持久化发布流程使用 `FlushBMB` 或 `engine`。

默认 Flush 同步正文、临时索引并在改名后同步目录；`NoSync` 为显式实验选项。前台 `AppendBatch` 不提供逐批耐久确认。实验引擎要求新目录，关闭前完成读者使用，关闭时仅排空满组件，部分尾组件不导出索引页。关闭前显式调用 `SaveDataset(ctx)` 保存检查点，之后通过 `OpenDataset` 只读重开；Close 本身不自动保存。全局 `engine.Snapshot()` 捕获同一个逻辑版本；`engine.Verifier` 验证全局根、MMR 连续组件覆盖、局部结果与跨冻结前缀。

## 保存与重开实验数据集

```go
saved, err := store.SaveDataset(ctx)
if err != nil { return err }
if err := store.Close(); err != nil { return err }
dataset, err := engine.OpenDataset(directory, engine.DatasetOptions{
    ExpectedRoot: &saved.Root,
})
if err != nil { return err }
defer dataset.Close()
view := dataset.Snapshot() // 同样提供查询、范围证明和一致性证明
```

保存会阻塞写入并排空满组件的 Flush，然后同步活跃日志并发布 `dataset.json`。元数据只保存版本、完整全局 State 和活跃日志结束偏移。冻结组件从原索引打开，MMR 按 Footer 描述符重建；未满组件只重放保存的日志前缀，不重复写正文，也不要求 N 是容量整数倍。之后未再次保存的追加不属于该数据集。

```bash
go run ./cmd/datasetdemo -mode build -dir /tmp/vlstore-dataset -records 320 -capacity 96
go run ./cmd/datasetdemo -mode read -dir /tmp/vlstore-dataset -lo 120 -hi 620
# 独立认证时，在 read 命令传入 -root <构建时保留的64位十六进制根>
```

恢复后必须核对完整 State 与 Root；打开时不扫描历史冻结正文，查询结果仍由独立验证器认证。当前功能是已保存实验数据集的只读重开，不提供崩溃自动恢复或恢复后的续写。

## 接入其他实现

1. 在 `memtable/baseline/<name>` 实现公共契约及独立验证器。
2. 在 `memtable/bench.Implementations()` 注册构造器和对应验证器。
3. 运行共同契约测试，先检查结果、快照、批次发布、正文所有权和证明语义。
4. 运行共同基准。不要按算法另写不同工作负载，也不要求不同算法得到相同 Root。

当前只注册了 BMB+Tree，后续 baseline 算法尚未选定。旧内存树的查询提交缓冲页与活节点证明不满足契约，没有作为 baseline 保留。

共同写入基准的一次 Go op 是完整组件，包括构造、正文复制/哈希、ValueStore 追加与索引维护；可信查询生成包含读取结果正文。`PayloadBytes` 是字段负载，Arena 预留字节不是总内存，不能将这些指标混作纯索引耗时、实际传输长度或进程内存。

## 资料

- [最新顶层研究原型方案](docs/design/engine_mmr_v1.md)：普通 MMR、有序目录、活跃组件及全局证明，已实现。
- [VLStore 原始论文](_VLDB_26__VLStore.pdf)
- [用户提供的设计附件](docs/design/bmb-paged-attachment.md)：保留原文，当前协议的后续修订见 BMB 实现说明。
