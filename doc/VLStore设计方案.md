# VLStore 设计方案

本方案统一原始 BMB 附件、引擎设计及各模块开发说明，以当前代码为准。
系统由组件索引、内存组件和磁盘组件组成，engine 负责协同。
历史原文、论文和实验报告的来源见[资料索引](archive/README.md)。

## 1. 目标与范围

VLStore 是面向严格有序可信日志的 Go 存储引擎研究原型，主要验证三个机制：

| 机制 | 要验证的问题 |
|---|---|
| 组件内 Main + Buffer | 小批次写入能否减少主树哈希维护工作 |
| 引擎级 Frozen + Active | 活跃写入能否避开历史组件的认证路径更新 |
| 内存与磁盘复用页面和承诺 | Flush 能否保持根与证明，同时省去索引重建 |

当前支持有序追加、不可变快照、普通及可信点查/范围查询、前缀一致性证明、
自动切换组件、后台 Flush、跨组件原子批次、可选逐批同步、检查点和崩溃尾部恢复。
生产存储组件为 BMB+Tree，默认组件索引为普通 MMR。

当前不提供随机更新、删除、独立 WAL、自动重试和去重、
跨客户端分叉检测、mmap 或冻结Arena的显式回收池。完整性能结论需要独立实验。

## 2. 模块和依赖

| 包 | 职责与边界 |
|---|---|
| model | 基础键值、摘要、记录及编码；仅依赖标准库 |
| component | 内存、磁盘共用的快照、检查点、证明、验证器与正文存储契约 |
| memtable | 有序写入契约、配置和默认内存正文存储；保留旧公共类型别名 |
| memtable/bmbtree | BMB 内存入口与稳定 API，具体共享算法在 internal/bmb |
| disktable | 正文文件、只读索引文件、缓存和冻结文件发布；共享契约来自 component |
| index | 冻结组件描述符和可替换索引契约，不依赖具体算法或引擎 |
| index/mmr | 有序组件目录、MMR、范围及扩展证明、独立验证 |
| engine | 批次切分、生命周期、全局状态、跨组件查询/证明、保存重开 |
| internal/digest | 共享哈希原语，域分离和编码由各协议定义 |
| internal/testutil | 共同确定性工作负载，运行时代码不依赖实验注册表 |
| memtable/bench | 内存实现注册、共同契约测试和基准 |

冻结目录与认证结构属于组件索引，内存树、文件句柄和后台任务属于引擎。
MMR 的默认选择集中在 engine/index.go，操作流程只使用 index 接口。
内存 BMB 和磁盘读取共用 internal/bmb 的页编码、Reader 和证明算法。

当前引擎的局部状态及证明组合仍使用 BMB 强类型；其他存储算法需要匹配的内存、
磁盘与局部验证适配。组件索引已支持通过工厂独立替换，不要求改变存储组件。

### 2.1 引擎资源配置

| 参数 | 默认值 | 统计范围 |
|---|---|---|
| `WriteBufferSize` | 64MiB | 单个内存组件的 Arena、发布预留和组件元数据 |
| `FlushQueueDepth` | 2 | 等待后台 Flush 的任务数，不含正在执行的一个任务 |
| `ReadCacheSize` | 64MiB | 全引擎共享的固定内部页与 LRU 页数据；0 关闭缓存 |
| `ValueHashWorkers` | 4 | 正文/slot任务和完整叶页阶段的最大并行度；实际值还受工作量和GOMAXPROCS约束 |
| `WriteOptimizations` | `AllWriteOptimizations` | 写入执行策略；0关闭四项优化，支持按位消融，不进入认证State |

大小均以字节配置。`engine.DefaultConfig` 提供默认值；算法与正文哈希线程分别由
`Config.Algorithm` 和 `Config.ValueHashWorkers` 设置。单组件测试和微基准仍可在
低层 `memtable.Config` 指定 MaxRecords，引擎入口由预算推导 K。

`bmbtree.MemoryLayoutForSize` 根据实际页布局选择能容纳的最大合法 K：
`ArenaSize(K) + ReserveSize(K) <= WriteBufferSize`，K 是 32 的倍数且不超过格式上限 2^20。
H 为容量对应的页层数，预留为 `2*H*4096 + sizeof(Tree) + 2*sizeof(View)`，
覆盖发布前后两份 View 的 Buffer、私有右脊柱和组件对象；不使用任意比例预留。
小于最小组件预算时返回错误；超过格式上限时通过有效 K 与实际布局报告未使用预算。

该预算不包含批次工作区、正文暂存、长期持有的历史快照、Go 分配器取整和运行时开销。
队列中的组件、正在 Flush 的组件与下一组件预分配各自占用内存，因此 64MiB 不是总写缓冲或 RSS 上限。
`Engine.Stats` 报告三个资源参数、`ComponentMemory` 布局与 `ReadCacheUsed`；演示启动时打印配置和有效 K。

创建和重开均使用 `engine.Open(cfg)`，配置通过 `engine.DefaultConfig(directory)` 初始化。
`CreateIfMissing`、`ErrorIfExists` 默认 false；首次创建设置前者，需要独占新建时同时设置后者。
`ReadOnly` 默认 false，设为 true 时读取已保存检查点，不启动 Flush worker，也不允许追加或发布检查点。
`ExpectedRoot` 可指定独立保留的可信根；算法默认 SHA256，显式设置 0 时接受已有库的算法，新库选择 SHA256。
已有库保持保存的 K；新写缓冲预算必须容纳该布局，显式哈希算法及索引实现必须匹配。
读缓存和队列等运行时资源可在重开时调整；缓存占用统一由 `Engine.Stats().ReadCacheUsed` 获取。
引擎自行建立共享缓存，不接受通过低层 ReadOptions.Cache 注入另一份缓存。

## 3. 公共数据与接口

Key 为 16B 大端数组，可编码 timestamp 和 sequence 两个 uint64，按字节序比较。
正文为变长字节切片，Digest 为 32B，算法标识 SHA256=1、BLAKE3=2。
首条键允许为零，之后严格递增且唯一；键数值可以不连续。

完整记录为 Key(16B)、ValueLength(4B)、Value，整数均使用大端。
RecordRef 的 Offset 指向记录头，Size 包含 20B 头部；位置不参与内容承诺。
Entry 保存 Key、ValueHash 与 RecordRef，单条正文长度不超过 uint32。

memtable.MemTable 提供 AppendBatch 和 Snapshot；component.Snapshot 提供
Count、Frozen、Checkpoint、Get、Range、ProveGet、ProveRange、ProveConsistency。
公共契约要求：

- 批次非空、键有序唯一，单组件批次成功后一次发布，失败不发布部分索引。
- 范围为闭区间、输出有序，空结果和未命中也可生成证明。
- 写入返回后输入可修改，读取正文归调用方所有。
- 后续追加、查询和证明生成不改变旧快照及旧证明。
- 独立验证器只使用受信根、检查点、查询、结果与证明，不读取服务器树或文件。
- 检查点与证明的具体格式归算法所有；不支持的能力返回 ErrUnsupported。

ValueStore 追加完整记录并返回引用，ValueReader 读取完整记录，
可选 BatchValueReader 合并连续读取，可选 IndexExporter 导出原生索引。
MemoryValues 和 ValueFile 使用同一记录编码。memtable 中的旧接口名是兼容别名。

## 4. 内存组件：分页 BMB+Tree

### 4.1 状态、页面与写入

B=F=32，页面 4096B，容量 K 是 32 的正整数倍，最大 2^20。
设发布记录数 n，q=n/32、m=n%32：Main 覆盖前 32q 条、只含满叶；
Buffer 覆盖最后 m 条，0<=m<32；满 Buffer 在批次内晋升，直接复用叶根。
n=K 时冻结、Buffer 为空、MainMaxKey=MaxKey。
K=32^H 时全部层满，其他合法容量允许最后内部页不满，冻结时同样固定导出。

| 页面区域 | 字节区间 | 内容 |
|---|---|---|
| 页头 | [0,64) | 类型、层级、槽数、页号、保留字段、MinKey、页根 |
| 槽数组 | [64,2112) | 32 个 64B 槽 |
| 微型树 | [2112,4096) | tree[2..63]，tree[1] 在页头 |

叶槽为 Key(16)、ValueHash(32)、RecordOffset(8)、RecordSize(8)。
内部槽为 ChildMaxKey(16)、ChildRoot(32)、ChildPageID(4)、Reserved(4)、ChildCount(8)。
有效槽摘要为 H(Key||Digest)，二叉父摘要为 H(Left||Right)，空槽是全零摘要。
空 Buffer 为五层聚合根，空 Main 为 H(空串)。

单写者锁内先校验容量、键序和长度，复制正文、计算值哈希、追加正文存储，
再构建私有页面并合并脏路径，自底向上更新，最后原子发布。
未跨满叶边界时 Main 不变；每批最多复制一个旧 Buffer 和每层一个旧右脊柱页。
封存 Arena 槽仅写入一次；旧视图优先读取自己的右脊柱，由 GC 保留历史页。
值哈希线程数不影响根。

引擎写入使用四项可独立关闭的执行优化：

- `ParallelRecordHash`：按正文总字节量划分连续记录区间。小于64KiB的工作串行，每工作线程至少约32KiB；准备slot时每条再计64B等效工作量。
- `OverlapLogWrite`：正文总量至少64KiB时，让正文/slot摘要与CRC、编码、日志写入并发，消费摘要前汇合。日志头仍先包含完整CRC，不改变恢复协议。
- `ReuseWriteScratch`：调用期间借用不可变正文，直接消费预计算Entry，避免RestoreBatch的额外正文复制。编码、refs、记录头及Entry由单写者跨组件复用；记录头只编码一次。
- `ParallelAuthentication`：在正文任务中预计算slot摘要；批内完整新叶页直接构建到未发布Arena槽位，至少8个完整页时并行。旧部分Buffer继续复制，上层内部页继续按层合并脏路径。

正文任务和叶页任务分阶段执行，不在每层创建相乘的并行度。所有任务在成功、I/O失败或返回前均结束；日志、索引和必要同步全部成功后才发布整批。
公共MemTable追加继续复制输入；引擎专用PreparedBatch只在同步调用内借用，页面不保留正文或scratch引用，旧快照不可变。
可长期保留的编码缓冲、refs、记录头、Entry、slot数组各不超过1MiB，超限批次在结束后释放缓存；Close释放全部scratch。
这些临时内存不属于单组件WriteBufferSize预算。四项策略不改变SHA-256默认值、文件字节编码或认证State；实验见[流水线消融报告](写入流水线优化与消融实验-20261103.md)。

### 4.2 元数据承诺与局部证明

组件根为 `Root = H(Encode(State))`，编码不包含 Root 自身。`Encode` 固定为 163 字节；域标签是原样 ASCII，不带长度或结尾零字节，整数均为无符号大端。所有 State 字段均被绑定，运行时 ViewID、统计值和正文哈希线程数不属于 State。

| 编码区间，左闭右开 | 字段 | 字节数 |
| --- | --- | ---: |
| `[0,17)` | ASCII `VLStore/BMB/State` | 17 |
| `[17,18)` | Version，固定为 2 | 1 |
| `[18,19)` | Algorithm：SHA256=1，BLAKE3=2 | 1 |
| `[19,27)` | MaxRecords | 8 |
| `[27,35)` | ComponentID | 8 |
| `[35,43)` | StartSeq | 8 |
| `[43,51)` | RecordCount | 8 |
| `[51,67)` | MinKey | 16 |
| `[67,83)` | MainMaxKey | 16 |
| `[83,99)` | MaxKey | 16 |
| `[99,131)` | MainRoot | 32 |
| `[131,163)` | BufferRoot | 32 |

验证入口先检查 `State.Root == trustedRoot`，再重算状态承诺并检查结构约束，最后核验查询或一致性证明。即使服务器重算了伪造元数据的 Root，也不能替换调用方的可信根。可信根必须来自已接受检查点或上层认证锚点；直接把服务器响应中的 Root 原样作为 `trustedRoot` 传入，不能建立真实性。

公开验证签名为：

```go
VerifyRange(trustedRoot Digest, state State, lo, hi Key, rows []Record, proof RangeProof) error
VerifyGet(trustedRoot Digest, state State, key Key, row Record, found bool, proof RangeProof) error
VerifyConsistency(oldRoot Digest, old State, nextRoot Digest, next State, proof ConsistencyProof) error
```

新根与原三元组根不兼容，不提供降级验证。State 增加 Version 字段；冻结文件标识为 `BMBPG003`，`Footer[10]` 保存协议版本 2（`Footer[8]` 为算法，`Footer[9]` 为页级层数，偏移从 0 开始）。范围证明格式版本仍为 1，一致性证明采用下述压缩格式版本 2；组件根与证明协议不受物理定位字段变化影响。叶槽为 Key(16B)、ValueHash(32B)、RecordOffset(8B)、RecordSize(8B)，保持 64B 总长。RecordSize 包含日志记录头，旧 BMBPG002 索引不兼容，需重建实验数据。

### 4.3 局部查询证明

`VerifyRange` / `VerifyGet` 独立于服务器页面与 ValueStore。范围证明打开连续位置 `[a,b)` 以及相邻前驱/后继；页内多重证明合并边界路径，完整返回子树由结果重建。验证器检查可信根、状态承诺、键序、真实查询、连续位置、首尾边界及材料完全消费。空结果、未命中和 Main/Buffer 交界使用相同规则。

点查先定位一条记录。命中时，局部证明 v3 只打开命中位置，验证返回键等于请求键并重建主树根或 Buffer 根；严格有序且唯一的键由可信写者保证。未命中沿用空范围证明及其前驱、后继。

`ProveConsistency(oldState)` 只需要当前 View 与旧描述符。生成端除认证旧 State 外，直接读取各层页内已有摘要和必要索引键，不重新哈希树、不读取正文、不需要历史 Buffer 或右脊柱页。验证端仍显式接收独立锚定的 oldRoot、nextRoot。

### 4.4 局部一致性证明 v2：内部页微型树聚合

```go
type ConsistencyProof struct {
    Version uint8    // 2
    Prefix  []Digest // 旧、新重建共同使用的微型树摘要
    Suffix  []Digest // 新版本独有区域的微型树摘要
    Keys    []Key    // 仅展开的内部槽所必需、且检查点未给出的最大键
}
```

两个已认证记录数确定唯一遍历计划，数组不携带服务器选择的层级、页号、节点号或位置。生成与验证使用相同的固定页分组规则，所有数组长度必须精确匹配计划。

1. 遍历旧 Main 和旧 Buffer，仅选择完全覆盖旧有效记录的最大微型子树，形成共享 Prefix。内部页连续 16、8、4、2、1 个子槽可以各用一个已有摘要表示。包含旧空槽的子树必须展开，避免把随后被填充的空槽当作不变内容。
2. 遍历新版本，遇到同一共享节点就复用相同 Prefix 摘要。完全处于新增区间的节点直接取为 Suffix，允许包含新版本右端的填充空槽；混合节点继续展开。
3. 节点身份包含层级、逻辑页号和微型树编号。子页根与包装该根的内部槽摘要严格区分，遇到树长高或 Buffer 晋升时，按 `H(child_max_key || child_root)` 构造父槽。
4. 父槽最大键优先从已认证的 State 边界推导，其余才通过 Keys 提供，并按对应记录位置检查严格键序。同一位置的键必须一致；每个传输键都实际参与父槽哈希。旧版所有块都携带的冗余 MaxKey 字段已移除。
5. 旧、新版本分别重建根并比较检查点；所有共享摘要必须进入新根，所有 Suffix 和 Keys 必须恰好消费。未知版本、缺失、多余、错序、错误种类或被篡改的材料均拒绝。

可直接使用的已认证根不重复发送：Main 满叶数不变时比较旧、新 MainRoot；完整的旧 Main 根可在新树中复用；完全新增的 Buffer 使用新检查点的 BufferRoot。空旧版本是任意新序列的前缀，相同版本则要求两个 State 完全相同，两种情况均不需要摘要材料。

例如 `992 -> 1024`：旧根有 31 个有效子槽，以 `tree[2]、tree[6]、tree[14]、tree[30]、tree[62]` 五个共享摘要覆盖；新槽由 `tree[63]` 提供。旧根用五个摘要加空槽重建，新根用相同五个摘要加新槽重建，总负载 `1 + 6*32 = 193 B`。

| 记录数变化 | 原格式负载 | v2 负载 | v2 摘要数 / 显式键数 |
| --- | ---: | ---: | ---: |
| 70 -> 98 | 385 B | 193 B | 6 / 0 |
| 992 -> 1024 | 1537 B | 193 B | 6 / 0 |
| 1055 -> 32800 | 3313 B | 561 B | 16 / 3 |
| 32736 -> 32800 | 3073 B | 401 B | 12 / 1 |

两种哈希均验证了这些实际证明。原格式生成和验证仅保留在 `consistency_legacy_test.go`，用于正确性及性能基线，不提供线上兼容入口。`BenchmarkConsistencyFormats` 分别比较新旧生成、验证和内存分配；小证明的遍历规划成本可能使生成更慢，应结合体积与验证耗时评估。

负载口径为 `1 + 32*(len(Prefix)+len(Suffix)) + 16*len(Keys)`。页内二叉聚合去除了逐子页传输的 F 因子，材料数量为 `O(log B + log F * log_F N)`，固定 F=32 时仍为 O(log N)。最大容量边界和固定随机样本进行拓扑大小检查；样本结果不作为所有记录数组合的严格 `<1 KiB` 上界证明。

安全目标是保留旧记录的键与正文承诺前缀，不证明不透明新增子树内部排序，也不发现不同客户端间的分叉。所有显式键被父槽或检查点绑定，仍不能由部分边界有序推出所有隐藏记录有序。例如 `[1,2]` 后增加不透明块 `[0,4]` 保留旧前缀，但不构成合法有序追加。写者负责建立有序唯一不变量，查询完整性依赖该不变量；相应测试保留这一范围区分。

证明可通过 JSON 往返后独立验证。`PayloadBytes()` 统计字段负载，不包括 JSON 膨胀、数组长度及外层检查点；论文实验应另行明确传输编码。

## 5. 可替换组件索引

### 5.1 契约与选择

index.Factory 提供 Kind、New(Algorithm)、Verifier；index.Index 提供 Append(Descriptor)
与 Snapshot。快照提供 State、Descriptor、Bounds、ProveRange、ProveExtension、Stats。
Descriptor(position) 要求 position 小于快照 Count。
追加失败保持索引不变，旧快照必须支持与后续追加并发读取。

Descriptor 保存 Index、ComponentID、StartSeq、RecordCount、MinKey、MaxKey、Root，
编码为四个 uint64、两个 Key、一个 Digest，共 96B。物理文件和读取入口不在描述符中。
范围证明认证连续描述符；扩展证明认证旧前缀，并将 bridge 绑定到新根中 old.Count 位置。

index.Proof 保存 Kind、Version、Data，可直接 JSON 往返。
实现的独立验证器由可信应用配置选择，再检查 Kind 与版本；服务端 Kind 不选择验证器。
内存与磁盘的局部证明继续使用各自强类型。

```go
cfg := engine.DefaultConfig(directory)
cfg.CreateIfMissing = true
cfg.Index = mmr.Factory{} // 省略时同样默认 MMR
store, err := engine.Open(cfg)
// 客户端从可信写者取得根，独立设置匹配实现：
verifier := engine.Verifier{Index: cfg.Index.Verifier()}
readerConfig := cfg
readerConfig.CreateIfMissing, readerConfig.ReadOnly = false, true
readerConfig.ExpectedRoot = &trustedRoot
reader, err := engine.Open(readerConfig)
```

默认 engine.Verifier{} 使用 MMR。新增实现放在 index/<name>，通过配置注入，
不修改引擎的查询、Flush 或保存重开流程。
测试用认证列表采用不同根及全目录证明，验证这一替换路径。

### 5.2 默认 MMR

index/mmr 维护常驻内存的有序目录：
a=首个 MaxKey>=lo 的位置，b=首个 MinKey>hi 的位置，命中区间为 [a,b)。
组件间空隙可以 a=b；组件内部空隙仍需要局部空结果证明。

摘要域 DM 为 ASCII VLStore/MMR/v1：

```text
Leaf       = H(DM || 0x00 || Encode(Descriptor))
Parent     = H(DM || 0x01 || FirstIndex(u64) || Height(u8) || Left || Right)
FrozenRoot = H(DM || 0x02 || Count(u64) || Peak0 || Peak1 || ...)
```

峰从左到右排列，树形由 Count 的二进制分解确定。节点按后序只追加，
叶 i 的下标为 2*i-popcount(i)，节点数为 2*c-popcount(c)。
快照共享不可变节点和目录前缀，峰列表独立。普通活跃批次不更新 MMR。

范围证明发送未打开子树的摘要；扩展载荷依次为旧峰和 bridge 后规范二进制块摘要，
旧峰数由 popcount(old.Count) 推导。桥接叶重新计算并实际加入新根重建。
峰列表、块分解和材料消费均封装在 MMR 实现内。

## 6. 全局状态与生命周期

固定容量 K、总记录数 N，冻结数 c=N/K，尾部 r=N%K。
位置 i 的组件满足 ID=i+1、StartSeq=i*K，活跃组件位于 c 且 0<=r<K。
全局 State 包含算法、K、N、MinKey、FrozenMaxKey、MaxKey、FrozenRoot、完整 ActiveState 和 Root。

默认全局根保持原 146B 输入：

```text
EngineRoot = H("VLStore/Engine/v1" || Algorithm(u8) || K(u64) || N(u64) ||
               MinKey || FrozenMaxKey || MaxKey || FrozenRoot || ActiveState.Root)
```

验证匹配独立可信 Root，重算全局承诺，核查活跃身份、容量、算法、计数及跨组件键界。
c=0 时冻结根为所选索引的规范空根；r=0 时 MaxKey=FrozenMaxKey。
State 当前不包含 Scheme，受信客户端必须固定匹配工厂与验证器。
更换算法需重建数据集，不支持运行中切换或跨算法一致性证明。
未来若引入自动协商，应升级为绑定 Scheme 与版本的全局承诺协议。

普通写入更新活跃组件和一次全局根。即将填满时先准备下一空组件，完成当前组件分片，
追加冻结描述符并排入后台队列；所有分片完成后，仅发布一次全局快照。
队列满时写入背压，读者继续使用旧完整快照。

引擎 AppendBatch 默认异步，AppendBatchWithOptions(rows, WriteOptions{Sync:true}) 提供逐批同步确认。
written 成功为 len(rows)，错误为 0，跨组件也不接受批次前缀。整批记录头与正文最多 64MiB。
所有公开读取使用已发布快照。写入或同步失败后停止后续追加及检查点，保留旧快照可读；
恢复可能接纳完整的失败批次，因此返回错误不等于该批次必定不存在。开始写日志前的参数或准备失败可以重试。
Sync=true 同步此前尚未同步的相关日志及必要目录，不等待全部索引导出；NoSync=true 与之冲突。

Flush 成功仅替换相同描述符的物理读取入口，不改变根、逻辑版本及证明语义。
失败保留内存读取入口、记录错误并限制写入。
WaitFlush 等待已提交的满组件，Close 排空后台任务并关闭资源；
读者须先结束，部分尾组件不导出冻结索引；正常 Close 自动保存检查点，尾部索引在重开时重放恢复。

## 7. 跨组件查询与证明

### 7.1 全局范围证明 v3 与命中点查证明 v4

引擎捕获一次全局 Snapshot，通过索引定位相交冻结组件，附带必要的前后邻居，认证连续目录范围。邻居只传 `MinKey`、`MaxKey` 和组件根，共 64 B；验证器根据位置和 `K` 重建原有的 96 B MMR 叶描述符。

完整覆盖的冻结组件只传 32 B 主树根和一个覆盖标记。验证器用 `K` 切分结果，用首尾记录键和已认证配置重建组件状态。部分覆盖的组件额外携带键界、返回条数和局部范围证明。验证器先用重建的组件状态认证目录，随后完整验证返回正文，并精确消费全部材料和记录。

纯活跃查询无需冻结证明。组件间空隙认证相邻描述符，组件内空隙使用局部范围证明。点查未命中使用 `[key,key]` 的空范围证明。点查命中只传一个局部包含路径；命中冻结组件时使用一个目录成员证明，命中活跃组件时使用全局快照已经认证的活跃状态。活跃组件只有一条记录时，包含路径为空。

验证依次检查全局状态、目录位置/身份/有序性/完整覆盖、索引承诺及各局部结果。
索引载荷位于 FrozenRangeProof.Index，引擎不接触 MMR 摘要细节。
全局查询证明 v2 需重新生成；数据库格式、根承诺及一致性证明版本保持原样。

### 7.2 全局一致性证明 v2

同一活跃组件内增长要求冻结根及键界不变，仅验证局部一致性。
跨冻结时 BridgeWitness 给出旧活跃组件扩展后的最终检查点与局部证明，
索引扩展证明必须认证这个描述符位于新根的 old.FrozenCount 位置。
空历史、同记录数、无新增冻结分别检查规范空材料，缺失和多余段均拒绝。

受信写者负责有序唯一序列，存储和查询端可以不可信。
证明认证结果真实性、范围完整性和历史前缀，不展开证明隐藏新增子树的全部内部排序，
也不自动检测跨客户端分叉。服务器返回的自洽根不能单独建立信任。

## 8. 磁盘组件与持久化发布

一个满载组件对应两个文件：完整键值日志 `.vlog` 和分页索引 `.idx`。正文在内存组件写入阶段已追加；Flush 只导出索引，不搬运正文、不重建树、不重算页面哈希。页布局和 State v2 根定义与内存一致。

### 8.1 格式与共享核心

索引为 `[叶页][第1层内部页]...[根页][4096B Footer]`，每层只保存有效页。使用 `BMBPG003` Footer，保存算法、版本、容量、完整检查点和各层偏移/页数。打开时以检查点推导树形，检查完整文件长度、各层布局、保留字节与根页承诺；不重新哈希全部索引。Footer 没有新增 CRC，内部自洽不等于建立外部信任。

`OpenBMB` 返回只读 `BMBTable`，共享 `internal/bmb.Reader` 的 `Get/Range/ProveGet/ProveRange/ProveConsistency`；`Snapshot()` 满足共同 `component.Snapshot` 契约，验证器仍是 `bmbtree.Verifier{}`。`ExpectedRoot` 可在打开时核对已有可信根，验证查询时仍应显式传入独立锚定的根。

```go
values, err := disktable.OpenReadOnlyValueFile("000001.vlog")
if err != nil { return err }
defer values.Close()
table, err := disktable.OpenBMB("000001.idx", values, disktable.BMBOptions{})
if err != nil { return err }
defer table.Close()
view := table.Snapshot()
rows, proof, err := view.ProveRange(lo, hi)
if err != nil { return err }
return (bmbtree.Verifier{}).VerifyRange(trustedRoot, view.Checkpoint(), lo, hi, rows, proof)
```

`OpenBMB` 不拥有传入的正文读取器；表的 `Close` 关闭索引。调用方在所有查询和 Snapshot 使用结束后再关闭对应文件。

### 8.2 查询执行

每个查询独立缓存边界路径页面。范围端点只定位一次，返回连续记录位置；扫描绕过内部路由，直接连续读取叶页，每次最多 256 页（1MiB）。完全覆盖的子树不提取证明材料，只提取边界需要的微型树摘要，保持原输出顺序。查询中的页面和文件错误返回给调用者，不转化为空结果。

`ValueFile.ReadBatch` 合并相邻完整记录引用；记录头也包含在 Size 内，空 Value 不会破坏连续性。遇到未选择的记录、新跨度超过 1MiB 或单条超大记录时分开读取，单次 `ReadAt` 不超过 1MiB。返回完整 Record，正文归调用方所有，切片容量不会越过对应记录。结果仍整体物化，分块读取不等同于流式输出。引用必须位于实际文件范围内，且 Size 与记录头一致；共享 BMB 读取器还会核对记录键。

`PerRecordValues` 隐藏批量读取能力，用于相同工作负载的逐条读取对照；它不改变结果、Root 或证明。

### 8.3 缓存

- `CacheTop`（零值默认）：固定根及其下一内部层；一百万条组件为 33 页、132KiB。
- `CacheAll`：固定全部内部页；同一组件为 1057 页、约 4.13MiB。
- `CacheNone`：不固定内部页，作为对照。

可传入共同的 `NewPageCache(pages)`，让多个组件的固定内部页与 LRU 共用一个页数预算。
优先为根保留固定页；预算不足以固定整层时，回退到按需读取和剩余 LRU，不额外分配固定缓存。
`PageCache.Bytes()` 合计固定与 LRU 页数据；关闭表会释放该来源的固定额度及缓存项。
引擎按 `ReadCacheSize/4096` 向下取整建立共享缓存。缓存元数据、查询临时页、叶页扫描及 OS 页缓存单独统计。
低层未传共享缓存时仍按指定 InternalCache 策略固定页面。缓存不提供额外信任，也不影响证明格式。

### 8.4 发布流程

`FlushBMB(ctx, indexPath, frozenView, pairedValues, FlushOptions{})`：

1. 验证满载冻结、目标文件不存在；创建同目录临时索引。
2. 同步正文文件；原样导出各层页面和 Footer。冻结写入已经完成右脊柱归位。
3. 同步临时索引、关闭、同目录改名，再同步目录；正文在另一目录时也同步其目录。
4. 以冻结根作为预期根打开磁盘表，成功后由引擎发布。

失败时不授权释放内存视图，临时文件会清理；改名后的失败可能留下完整最终索引。目标路径由单个引擎拥有，不支持多个写进程争用同一路径。默认同步只保证成功 Flush 的文件发布，不等同于前台每批追加的耐久确认。

`NoSync=true` 是显式实验模式。引擎新建 `.vlog` 使用 8B `VLSVLG02`，后续为批次分片。
每个分片由 64B 头和连续 `[Key(16B)|ValueLength(4B)|Value]` 记录组成，整数使用大端。
分片头含 `VLB2`、头 CRC32C、批次起始序号、批次总记录数、分片首记录在批内的偏移、
分片记录数、正文编码字节数、正文 CRC32C 和保留字段。头 CRC 覆盖其后字段，正文 CRC 覆盖完整记录编码。
首偏移为 0 表示 FIRST，首偏移加记录数等于总数表示 LAST，同时满足则为 FULL。
一个分片只覆盖一个组件；只有连续分片覆盖整个批次才可恢复。CRC 用于正常故障下的完整性检测，不替代可信根。
叶槽仍指向记录本身，Size=20+V；页、根和证明格式不变。ReadBatch 合并跨分片头的有界读取，避免范围查询每批一次 I/O。

`ValueFile.AppendFragment` 使用最多 1MiB 写缓冲，只在完整分片成功后更新文件结束位置；失败尝试截回分片起点。
引擎通过 RestoreBatch 从已经存储的 RecordRef 建树，不重复追加正文。ReadFragment 先验证头和正文 CRC，再返回完整分片。
恢复一次逻辑批次最多读取 64MiB 编码正文，并额外保存记录及引用数组；这部分不计入单组件写缓冲预算。
Scan(ctx,end,callback) 解析指定的完整分片前缀；恢复读取不计入查询 IOStats。
独立组件的旧 ValueFile.AppendBatch 仍生成 VLSVLG01 原始记录，不能据此宣称引擎级原子恢复。

`Engine.Checkpoint` 保存完整批次边界上的已同步状态；Open 先核对该状态，再为写者恢复后续完整批次。
正常故障模型假设成功的文件和目录 Sync 不丢失已确认数据；末尾短读可修整，CRC 不匹配等无法判定为尾部残缺的损坏报错。

## 9. 检查点与统一打开

Checkpoint 持有写锁、排空已有 Flush，同步相关日志，再发布 dataset.json；只能保存完整批次边界。
新库元数据版本为 2，保存完整 State、ActiveLogEnd、可选 IndexKind 与构建时的 WriteBufferSize。
预算是实验配置记录，经过承诺的有效 K 已包含在 State.MaxCompRecords 中；重开直接使用保存的 K，不按新预算重新推导。
发布使用临时文件、Sync、Rename、目录 Sync；NoSync 遵循同一实验策略。
改名后的目录同步失败可能已留下完整新元数据，调用方仍收到错误。

Open 使用调用方指定的工厂，元数据 Kind 只做匹配检查；
缺少 IndexKind 的旧清单按原 MMR 处理。
冻结组件优先打开 Footer；写者发现缺失或损坏的索引时从日志重建，核对完整保存状态后修复派生文件。
未满组件先重放已保存日志前缀，
调用 RestoreBatch 重建 Main/Buffer，不重复追加正文。
最终完整 State 必须等于保存状态。N 不必是 K 的整数倍。
ReadOnly 打开只读取最后一次保存的前缀，允许已有写者在该前缀之后继续追加。
v2 可写打开从 ActiveLogEnd 继续按逻辑批次校验序号、分片覆盖、CRC 和组件边界，再重放完整批次。
末尾 EOF/短读舍弃该批次全部分片，截断回最后完整批次边界，并清理其后组件及已识别临时索引和元数据。
CRC 不匹配、序号不连续和无法恢复已保存认证根均报错，不跳过损坏接纳后续批次。
缺失或未完成的派生索引根据重放结果重新导出，只有根匹配才可复用原索引。
恢复同步日志和修整后的目录，再开放写入；恢复可重复，成功同步批次不依赖后续 Checkpoint。
旧 v1 数据集保留只读打开，写者返回 ErrLegacyReadOnly，需在新目录重建。

首次创建即保存空库检查点。可写实例在 Linux 上持有 LOCK 文件的独占 flock，关闭或进程退出时释放；同目录只允许一个写者。
恢复时打开历史组件、重放活跃树，恢复 lastKey、组件编号、全局序号及后台 Flush worker。
正常 Close 停止追加、排空 Flush，并保存尚未发布的新状态；只读 Close 只释放资源。
Checkpoint 已成功且无后续写入时，Close 不重复发布相同检查点。所有查询和快照应在 Close 前结束使用。
打开不逐条认证历史冻结正文，正文仍在查询验证时由已有根认证。
省略 ExpectedRoot 只检查本地自洽，独立认证需调用方保留可信根。
ExpectedRoot 核对保存的检查点；写者随后可能恢复其后的完整扩展，不能将未独立接受的新根直接作为外部信任来源。
当前只保存最新 dataset.json，不提供检查点归档、签名分发或跨客户端无分叉协议。

## 10. 版本和迁移

| 格式 | 本次状态 |
|---|---|
| BMB 根 v2、163B 编码，局部范围 v1、一致性 v2 | 不变 |
| 默认 MMR 叶/父/峰编码及 Engine/v1 根 | 不变 |
| VLSVLG02 值日志、BMBPG003 页面和 Footer | 日志增加批次分片，页面和 Footer 不变；VLSVLG01 保留只读数据集支持 |
| 全局查询/一致性证明外层 | 升为 v2，使用通用 index.Proof，旧 v1 外层需重新生成 |
| dataset.json v2 | 新库支持原子批次恢复；旧 v1 清单只读，旧程序拒绝新版本 |

原附件三元组根已被元数据承诺替代，纯正文日志与 BMBPG002 需要重建。
历史文档保留来源与版本，不覆盖当前规范。默认 MMR 的整理前数据集应可直接重开。

## 11. 开发、验证与实验

代码按职责组织，包契约单向依赖，公共错误支持 errors.Is，文件错误保留上下文。
修改发布逻辑覆盖旧快照与并发读取，修改证明覆盖缺失、篡改、多余材料和桥接断开。

```bash
make check
make bench-smoke

go run ./cmd/bmbdemo -records 1024 -batch 17 -hash blake3
go run ./cmd/flushdemo -records 320 -write-buffer-size 32768 -batch 70 -hash sha256
go run ./cmd/datasetdemo -mode build -dir /tmp/vlstore-dataset -records 320 -write-buffer-size 32768
go run ./cmd/datasetdemo -mode read -dir /tmp/vlstore-dataset -lo 120 -hi 620
# 独立认证时，在 read 传入 -root <可信写者保留的64位十六进制根>

go test ./engine -run '^$' -bench '^BenchmarkGlobalIndex$' -benchmem -benchtime=1s -count=5 -cpu=1
go test ./disktable -run '^$' -bench '^BenchmarkDiskQuery$' -benchmem -benchtime=1s -count=5 -cpu=1
go test ./internal/bmb -run '^$' -bench '^BenchmarkConsistencyFormats$' -benchmem -benchtime=200ms -count=5 -cpu=1
VLSTORE_FULL_CAPACITY=1 go test ./internal/bmb -run '^TestCompactFullCapacity$' -v
```

正确性覆盖两种哈希、128 位键、Key=0、批次边界、独立构树 oracle、全部保存版本、
JSON 往返、损坏文件、错误原子性、并发写入和 Flush、组件遗漏及桥接伪造。
原子批次测试包括跨组件单次发布、后段失败、同步失败、跳过 Close 的子进程退出、分片缺失/截断、
索引重建、整组件边界恢复、物理批次不改变根及旧数据只读兼容。进程退出不等同于真实掉电，截断实验只模拟明确的尾部丢失。
index 共同契约测试支持注册新实现，测试用替代索引覆盖完整保存重开流程。

内存写入基准的一次 op 是完整 32768 条组件，含构造、正文复制/哈希、存储追加和索引维护。
查询 Generate 包括正文读取，Verify 包括正文哈希；磁盘和全局查询的构建/Flush 不计时。
默认文件已预热。ReadAt 是应用调用次数，Breakdown 含诊断计时开销。
PayloadBytes 是字段负载，排除正文、外部检查点、JSON 膨胀和数组长度等封装。
index.Proof 计入 Kind、Version、Data，因此全局负载与旧外层格式不同。

比较时固定输入、容量、批次、算法、缓存、同步策略、线程数和环境，重复取样；
报告耗时、B/op、allocs/op、证明负载、读取量和后台积压。
Arena 预留、缓存字节与进程总内存分开统计；单次 smoke 不作为性能结论。
历史图表脚本含固定数据，单位和来源需单独核验。
本次结果见[调整验证记录](validation.md)，历史结果见[实验索引](archive/experiment-index.md)。

## 12. 扩展方式

新增组件索引实现 Factory、Index、Snapshot、Verifier，通过共同契约测试后注入 Config.Index；
客户端和 Open 显式匹配配置。默认仅提供生产 MMR 实现。
新增内存算法实现 memtable.MemTable 及 component 读取/验证契约，
在 memtable/bench.Implementations 注册相同工作负载；磁盘匹配其检查点、证明和导出格式。
引擎接入非 BMB 存储时再提取成对适配器，避免提前引入通用协议注册系统。

区间增强 MMR、独立 WAL、合并同步、自动重试去重、删除和内存回收策略按后续研究目标另行设计。
