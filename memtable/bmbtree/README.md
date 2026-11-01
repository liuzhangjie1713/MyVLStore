# VLStore v2 分页 BMB+Tree 内存原型

本分支从 `main` 建立，仅从 `codex/bmb-native` 迁入原始论文 PDF。这里的 Go 组件按[用户提供的设计附件](../../docs/design/bmb-paged-attachment.md)重新实现；旧分支的 BMB 代码、实验和设计修订没有迁入。

目标是验证论文的内存组件设计。实现包括批量追加、快照查询、范围完整性证明、跨快照前缀一致性证明及冻结页面导出；共享算法位于 `internal/bmb`，磁盘读取与后台 Flush 已接入 `disktable` 和实验引擎 `engine`。

## 运行

```bash
go test ./memtable/bmbtree ./cmd/bmbdemo
go test -race ./memtable/bmbtree
go run ./cmd/bmbdemo -records 4096 -batch 32 -hash sha256
go run ./cmd/bmbdemo -records 1024 -batch 17 -hash blake3 \
  -values /tmp/vlstore-v2-values.dat -index /tmp/vlstore-v2-index.dat
go test ./memtable/bench -run '^$' -bench . -benchmem -benchtime=1x
go test ./internal/bmb -run '^$' -bench '^BenchmarkConsistencyFormats$' \
  -benchmem -benchtime=200ms -count=5 -cpu=1
VLSTORE_FULL_CAPACITY=1 go test ./internal/bmb -run '^TestCompactFullCapacity$' -v
```

`-benchtime=1x` 仅检查基准入口。正式性能结论需要重复样本与匹配基线。

## 模块边界

公共数据模型在 `model`，`Config`、`ValueStore`、`MemTable`、`Snapshot` 与独立 `Verifier` 契约在父包 `memtable`。`internal/bmb` 保存页编码、构树、统一读取和证明算法；本包保留稳定入口与类型别名。内存 `Tree.Snapshot()` 与 `Verifier{}` 是通用适配入口；原生 `AcquireView`、强类型证明和页面导出继续用于实现内部测试及微基准。Value File 已移入 `disktable.OpenValueFile`。

公共工作负载、契约测试和端到端基准在 `memtable/bench`，BMB 页布局与证明格式测试留在本包。下文短基准是模块重构前的历史测量，不能用于推断适配层开销。

## 用法

```go
cfg := bmbtree.DefaultConfig() // SHA-256、2^20 条、值哈希单线程
cfg.MaxRecords = 1024
tree, err := bmbtree.New(1, 0, cfg, nil) // nil 使用内存 ValueStore
if err != nil { panic(err) }
old := tree.State()
trustedOldRoot := old.Root // 本地演示中由可信写者取得；客户端应从已接受检查点/上层锚点取得
err = tree.AppendBatch([]bmbtree.Record{
    {Key: bmbtree.NewKey(100, 1), Value: []byte("a")},
    {Key: bmbtree.NewKey(100, 2), Value: []byte("b")},
})
if err != nil { panic(err) }
view := tree.AcquireView()
trustedRoot := view.State().Root // 本地演示的可信根，不应取自未认证的服务器响应
lo, hi := bmbtree.NewKey(100, 1), bmbtree.NewKey(100, 2)
rows, proof, err := view.ProveRange(lo, hi)
if err != nil { panic(err) }
err = bmbtree.VerifyRange(trustedRoot, view.State(), lo, hi, rows, proof)
if err != nil { panic(err) }
consistency, err := view.ProveConsistency(old)
if err != nil { panic(err) }
err = bmbtree.VerifyConsistency(trustedOldRoot, old, trustedRoot, view.State(), consistency)
if err != nil { panic(err) }
```

## 固定协议与研究假设

- 键为 16B 大端无符号数，可表示 `(timestamp,seq)`；严格递增，允许第一条键为零。全局位置由 `StartSeq + 组件内位置` 推导。
- 页面恰为 4096B：64B 页头、32×64B 槽位、62×32B 微型树非根摘要。所有整数使用大端字节编码，没有磁盘指针转换。
- B=F=32，容量是 32 的倍数，最大 2^20 条。`MaxRecords=32^H` 时冻结后所有层均满；其他容量会将最后的部分内部页一并固定。
- Main 覆盖前 `32q` 条，Buffer 覆盖最后 `m` 条。Main 根采用覆盖 q 个叶页所需的最小高度，所有层按从左到右的固定分组填充。
- Value=`H(value)`，槽位=`H(key || digest)`，二叉父节点=`H(left || right)`。空槽为 32B 零；空 Buffer 为其五层聚合根，空 Main 为 `H(空串)`。页内摘要保持附件定义；叶槽的定位字段已改为完整键值记录的 Offset/Size；组件根采用下述 v2 元数据承诺，替代附件的三元组根。
- 验证器显式接收调用方独立锚定的 32B Root，并认证服务器提供的完整 State。记录数、身份、配置及首末键均被根绑定，树形从已认证记录数推导。有序唯一不变量由合法初态和追加算法建立；绑定元数据不等同于证明不透明子树的内部排序。
- 单写者通过锁串行提交；读取通过 `atomic.Pointer` 取得完整旧/新 View。旧 Buffer 和内部右脊柱逐批 COW，封存页只写入 Arena 一次。旧视图优先解析自己的右脊柱，由 Go GC 保留历史页。

## 检查点承诺（协议 v2）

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

## 写入与 Value

每批先验证全部键序和容量，再复制正文、计算 Value 哈希并追加 ValueStore。成功后构建私有索引、合并页内脏路径，自底向上每个受影响内部页只计算一次，最后原子发布。`ValueHashWorkers` 可以调整值哈希并行度，不改变根。

未跨页的批次完全不更新 Main；判断条件为 `m+S<32`。满 Buffer 的叶根直接复用，页面复制到最终 Arena 槽位时不重新哈希。大批次创建多个新页面，但至多复制一个旧 Buffer 和每层一个旧内部页。

`memtable.MemoryValues` 与 `disktable.ValueFile` 实现相同的 `memtable.ValueStore` 接口。`GetRef` / `RangeRefs` 只返回索引项；`Get` / `Range` / `ProveRange` 会读取正文，后者的实际开销取决于 ValueStore。失败的 Value 写入不会发布新索引，可能留下不可达尾部字节。

## 证明

`VerifyRange` / `VerifyGet` 独立于服务器页面与 ValueStore。范围证明打开连续位置 `[a,b)` 以及相邻前驱/后继；页内多重证明合并边界路径，完整返回子树由结果重建。验证器检查可信根、状态承诺、键序、真实查询、连续位置、首尾边界及材料完全消费。空结果、未命中和 Main/Buffer 交界使用相同规则。

`ProveConsistency(oldState)` 只需要当前 View 与旧描述符。生成端除认证旧 State 外，直接读取各层页内已有摘要和必要索引键，不重新哈希树、不读取正文、不需要历史 Buffer 或右脊柱页。验证端仍显式接收独立锚定的 oldRoot、nextRoot。

## 一致性证明 v2：内部页微型树聚合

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

本机短基准（Go 1.24.0、Xeon Gold 6240C、SHA-256、单个 Go 执行线程、每样本 200ms、5 次中位数，单位微秒）如下；原始输出保存在工作区 `artifacts/consistency-formats.txt`，可用上述命令复测。这些数据用于核查实现，不作为正式论文性能结论。

| 记录数变化 | 原生成 | v2 生成 | 原验证 | v2 验证 |
| --- | ---: | ---: | ---: | ---: |
| 70 -> 98 | 2.075 | 3.834 | 37.952 | 15.194 |
| 992 -> 1024 | 4.271 | 3.454 | 49.761 | 10.643 |
| 1055 -> 32800 | 7.590 | 6.725 | 100.039 | 24.032 |
| 32736 -> 32800 | 6.702 | 6.218 | 139.312 | 22.379 |

最大容量实树核验包括 `1 -> 1048575`（721 B）、`1 -> 1048576`（721 B）、`1048544 -> 1048576`（513 B）及 `1048575 -> 1048576`（673 B）。用 `VLSTORE_FULL_CAPACITY=1` 显式运行该测试，默认跳过整棵百万记录树的分配与构建。

负载口径为 `1 + 32*(len(Prefix)+len(Suffix)) + 16*len(Keys)`。页内二叉聚合去除了逐子页传输的 F 因子，材料数量为 `O(log B + log F * log_F N)`，固定 F=32 时仍为 O(log N)。最大容量边界和固定随机样本进行拓扑大小检查；样本结果不作为所有记录数组合的严格 `<1 KiB` 上界证明。

安全目标是保留旧记录的键与正文承诺前缀，不证明不透明新增子树内部排序，也不发现不同客户端间的分叉。所有显式键被父槽或检查点绑定，仍不能由部分边界有序推出所有隐藏记录有序。例如 `[1,2]` 后增加不透明块 `[0,4]` 保留旧前缀，但不构成合法有序追加。写者负责建立有序唯一不变量，查询完整性依赖该不变量；相应测试保留这一范围区分。

证明可通过 JSON 往返后独立验证。`PayloadBytes()` 统计字段负载，不包括 JSON 膨胀、数组长度及外层检查点；论文实验应另行明确传输编码。

## 冻结导出与测量

组件达到 MaxRecords 后自动冻结，Buffer 恰好为空；`Freeze` 只接受此状态。`WriteIndexTo` 顺序写出连续 Arena 与 4KB Footer；Linux 的 `WriteIndexFile` 使用 writev，并处理短写和 EINTR。导出不重新哈希、不重建页面，写入从目标文件当前位置开始。它是冻结交接接口，持久化确认不属于该内存实验。

`View.Stats()` 给出最后一批的槽位哈希、微型树哈希、Main 微型树哈希、组件哈希、旧页复制、新满叶页及预分配页面字节。预计算空树不计入每批哈希；Value 哈希单独属于正文成本。2^20 条的 Arena 为 138,547,200B，约 132.13MiB，不含正文、历史 COW 页和运行时对象。

`memtable/bench.BenchmarkAppend` 的一次 Go op 是一个 32768 条记录的完整组件，包含创建、正文哈希、MemoryValues 追加、COW 和索引更新，另外报告 records/s、ns/record。查询基准分别测 Main、Buffer、跨界范围与未命中的 Generate/Verify；一致性证明单独测量。没有把单次 smoke 输出作为性能结论。

正确性测试采用独立的自底向上构树 oracle，对照两种哈希的每个前缀、批次切分及四层树边界；另覆盖旧视图、并发发布、正文与证明篡改、错误原子性、128 位键、精确页面导出和真实 Value/Index 文件。


## 与磁盘共用读取路径

内存 `View` 与磁盘 `BMBTable` 委托同一个 `internal/bmb.Reader`。每次查询有独立的页面复用表；只定位一次范围端点，按最多 256 页扫描主树叶页，并调用可选 `BatchValueReader` 合并正文读取。完整覆盖的子树不读取页内证明材料，边界路径仍按原规范顺序输出，因此 Root、范围证明 v1 和一致性证明 v2 不变。

`ProveRangeWithStats` 可记录端点定位、索引扫描、正文读取及证明提取的阶段耗时。此入口包含计时开销，用于诊断；正常查询不读取时钟。旧 Snapshot、Buffer 与私有右脊柱仍遵循原 COW 隔离规则。

## 完整记录存储与尾组件重建

`ValueStore.AppendBatch` 接收完整 Record，读接口返回完整 Record。叶槽的 RecordRef 指向 `[Key(16B)|ValueLength(4B)|Value]`；读取器检查记录键与索引键及总长度一致，完整查询认证仍依赖 ValueHash 和可信 Root。MemoryValues 与 ValueFile 使用相同记录编码。

`Tree.RestoreBatch(records, refs)` 复用正常追加的校验、正文哈希及 Main/Buffer/COW 更新逻辑，只跳过 ValueStore 追加。加载器从日志得到原始位置后分批调用，最后核对完整 State 才发布 Snapshot。不同重放批次不影响最终 Root、范围证明或一致性证明；恢复不要求保存旧 Buffer，也不重新追加正文。
