# 顶层索引与实验引擎

引擎采用普通 MMR、有序冻结组件目录和唯一活跃 BMB。`Open(DefaultConfig(freshDirectory))` 创建新的实验数据集。当前实现直接复用 BMB 的具体检查点和证明类型，保留原有 memtable 接口，没有增加通用协议注册框架。

## 写入、冻结与快照

`AppendBatch` 检查全局严格递增键序，按固定组件容量 K 切分，返回 `(written,error)`。各组件子批次分别发布；后续失败时 written 表示已接受前缀。

普通子批次只更新活跃组件和一次全局根。即将填满时先准备下一空组件，准备失败不修改本次子批次。写满后追加冻结描述符与 MMR 叶，处理后台队列背压，再整体发布“新增冻结组件＋下一空活跃组件”。队列阻塞期间，读者继续使用前一个完整全局快照。

`e.Snapshot()` 一次捕获全局检查点、MMR 视图、冻结目录和固定活跃局部快照。旧 MMR 节点只读、峰列表不可变；被冻结组件的物理读取入口可以切换，但逻辑描述符必须相同。`Components()` 保留为诊断接口，可信查询使用全局 Snapshot。

## 检查点与查询 API

```go
snapshot := store.Snapshot()
state := snapshot.State()
rows, proof, err := snapshot.ProveRange(lo, hi)
if err != nil { return err }
return (engine.Verifier{}).VerifyRange(
    trustedRoot, state, lo, hi, rows, proof,
)
```

客户端的 trustedRoot 必须来自受信写入端或已接受的独立锚。State.Root 自洽不能建立信任。验证器不持有文件、引擎、Backend 或活动树节点；State 和证明都是可 JSON 往返的具体数据结构。

Snapshot 提供 `Get/Range/ProveGet/ProveRange/ProveConsistency`；独立 Verifier 提供 `VerifyGet/VerifyRange/VerifyConsistency`。

全局 State 保存 Algorithm、MaxCompRecords、TotalRecords、MinKey/FrozenMaxKey/MaxKey、FrozenRoot、完整 ActiveState 和 Root。冻结数与尾部记录数从 N/K 和 N%K 推导。

全局根哈希输入为 146B：域 `VLStore/Engine/v1`、算法 1B、K/N 两个大端 uint64、三个 16B 键、FrozenRoot 和 ActiveState.Root。活跃检查点需通过现有 BMB 状态承诺验证，并核对容量、算法、ID、StartSeq 和 Count。

### 范围证明

- 目录二分得到连续命中区间 [a,b)。相交组件即使实际返回零行，也需要局部证明。
- MMR 多重证明打开命中组件及必要前后邻居，认证连续叶位置、组件身份和键界。
- 完整覆盖的 BMB 组件省略内部证明，验证器合成常量全范围证明；部分覆盖直接复用组件范围证明。结果按各段 RowCount 切分并完整消费。
- 纯活跃尾部查询没有冻结段证明；组件间空隙仅使用内存描述符和 MMR。组件内部空隙使用实际的局部空结果证明。
- 点查包装 [key,key]。查询、证明生成和验证都不改变 Root。

### 一致性证明

同一活跃组件内增长时检查冻结根不变，并验证局部一致性。跨冻结时提供 OldPeaks、桥接组件最终检查点及局部证明、其余新增区间的二进制块摘要。验证器将认证得到的桥接叶实际加入 MMR 重建，从而把旧 ActiveRoot 与新 FrozenRoot 连起来。

空历史或相同记录数使用空材料；相同记录数必须根相同。所有分支都验证两个独立可信根、完整状态、固定容量/算法和规范材料消费。证明不读取正文，不要求保留历史 Buffer。

## Flush 与生命周期

后台使用既有 `disktable.FlushBMB`。只有成功打开相同 Root 的磁盘表才替换读取入口；全局逻辑 Snapshot、Root、范围证明和一致性证明都保持不变。旧活跃 Snapshot 保留原 COW 页，由 GC 回收，不强制读者释放或复用 Arena。

`WaitFlush(ctx)` 等待此前提交的满组件，不冻结部分尾组件。Flush 失败保留内存读取入口、记录错误并限制后续写入。`Close` 排空任务后关闭文件，调用方应先结束读者；部分尾组件不导出为冻结索引。

`Open` 创建新目录，`OpenDataset` 只读打开已保存的数据集。不提供崩溃自动恢复、恢复后续写、逐批耐久确认、数据删除或跨客户端分叉检测。可信性沿用受信有序写入端、存储/查询端可不可信的组件模型；一致性证明不展开验证隐藏新增记录的全部排序。

## 保存和只读重开

```go
saved, err := store.SaveDataset(ctx)
if err != nil { return err }
if err := store.Close(); err != nil { return err }
dataset, err := engine.OpenDataset(directory, engine.DatasetOptions{
    ExpectedRoot: &saved.Root,
    ReadOptions: disktable.BMBOptions{InternalCache: disktable.CacheTop},
})
if err != nil { return err }
defer dataset.Close()
snapshot := dataset.Snapshot()
// 直接调用原 Snapshot 查询/证明方法和独立 Verifier。
```

`SaveDataset` 持有写锁，等待已有 Flush 成功，同步活跃日志，再通过临时文件、Sync、Rename、目录 Sync 发布 `dataset.json`。NoSync 为显式实验选项，保存时也遵循该策略。元数据包含 Version=1、完整 State 和 ActiveLogEnd，没有 MMR 节点副本或内存树页面。Close 不隐式保存。失败不发布新检查点；改名后目录同步失败可能已留下完整新元数据，调用方仍收到错误。

未满活跃组件可以保存，N 不必是 K 的整数倍。重开按冻结编号检查 Footer 和键界、重建 MMR，再分批解析活跃日志的指定前缀，调用 `RestoreBatch` 重建 Main/Buffer。恢复不重复追加正文，最后重建的完整 State 必须与保存状态相同。保存之后继续写入的内容不自动并入旧数据集，即使当时的活跃组件后来已 Flush，旧检查点仍从其日志前缀恢复。

Dataset 只有 State、Snapshot、Close，不开启后台任务或写入文件；结束所有读者后再关闭。ReadOptions 用于新的缓存策略，ExpectedRoot 是独立接受的全局根，ReadOptions.ExpectedRoot 必须为空。省略全局 ExpectedRoot 仅执行本地元数据及重建自洽检查。打开不逐条认证冻结正文；正文仍在可信查询验证时由已有根认证。

```bash
go run ./cmd/datasetdemo -mode build -dir /tmp/vlstore-dataset -records 320 -capacity 96
go run ./cmd/datasetdemo -mode read -dir /tmp/vlstore-dataset -lo 120 -hi 620
```

## 实验与测试

```bash
go run ./cmd/flushdemo -records 320 -capacity 96 -batch 70 -hash sha256
go run ./cmd/flushdemo -records 10000 -capacity 1024 -batch 70 -hash blake3

go test -race ./engine ./internal/mmr
go test ./engine -run '^$' -bench '^BenchmarkGlobalIndex$' -benchmem -benchtime=1x
```

示例在受信写入端捕获历史全局检查点，验证全局范围和跨冻结一致性，并比较 Flush 前后的状态、结果和证明。

共同工作负载来自 memtable/bench；全局基准单独测生成与验证，覆盖历史点查、近期点查、跨组件范围和组件间空隙。数据构建/Flush 在查询计时之外，默认文件已预热。一次 smoke 结果不作为吞吐量结论。

`Stats` 包括后台 Flush、队列等待，以及累计 MMRLeafHashes/MMRParentHashes/MMRRootHashes/EngineRootHashes；初始化的空 MMR 根和初始引擎根各计一次。普通子批次不增加 MMR 计数，Flush 不增加顶层任何哈希计数。`PayloadBytes` 统计证明字段负载，排除正文、全局检查点和传输数组长度等封装，不能当作网络包大小。

测试用独立递归构树验证 MMR 与全局编码、全量过滤验证查询；覆盖两种哈希、Key=0、全部保存版本、MMR 进位、并发写入和 Flush、JSON 往返、组件遗漏、零行组件遗漏及有效但未连接新根的桥接伪造。
