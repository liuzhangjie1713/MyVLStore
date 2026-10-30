# VLStore v2 分页 BMB+Tree 内存原型

本分支从 `main` 建立，仅从 `codex/bmb-native` 迁入原始论文 PDF。这里的 Go 组件按[用户提供的设计附件](../docs/design/bmb-paged-attachment.md)重新实现；旧分支的 BMB 代码、实验和设计修订没有迁入。

目标是验证论文的内存组件设计。实现包括批量追加、快照查询、范围完整性证明、跨快照前缀一致性证明及冻结页面导出；尚未接入 main 中的旧存储引擎。

## 运行

```bash
go test ./bmbtree ./cmd/bmbdemo
go test -race ./bmbtree
go run ./cmd/bmbdemo -records 4096 -batch 32 -hash sha256
go run ./cmd/bmbdemo -records 1024 -batch 17 -hash blake3 \
  -values /tmp/vlstore-v2-values.dat -index /tmp/vlstore-v2-index.dat
go test ./bmbtree -run '^$' -bench . -benchmem -benchtime=1x
```

`-benchtime=1x` 仅检查基准入口。正式性能结论需要重复样本与匹配基线。

## 用法

```go
cfg := bmbtree.DefaultConfig() // SHA-256、2^20 条、值哈希单线程
cfg.MaxRecords = 1024
tree, err := bmbtree.New(1, 0, cfg, nil) // nil 使用内存 ValueStore
if err != nil { panic(err) }
old := tree.State()
err = tree.AppendBatch([]bmbtree.Record{
    {Key: bmbtree.NewKey(100, 1), Value: []byte("a")},
    {Key: bmbtree.NewKey(100, 2), Value: []byte("b")},
})
if err != nil { panic(err) }
view := tree.AcquireView()
lo, hi := bmbtree.NewKey(100, 1), bmbtree.NewKey(100, 2)
rows, proof, err := view.ProveRange(lo, hi)
if err != nil { panic(err) }
err = bmbtree.VerifyRange(view.State(), lo, hi, rows, proof)
if err != nil { panic(err) }
consistency, err := view.ProveConsistency(old)
if err != nil { panic(err) }
err = bmbtree.VerifyConsistency(old, view.State(), consistency)
if err != nil { panic(err) }
```

## 固定协议与研究假设

- 键为 16B 大端无符号数，可表示 `(timestamp,seq)`；严格递增，允许第一条键为零。全局位置由 `StartSeq + 组件内位置` 推导。
- 页面恰为 4096B：64B 页头、32×64B 槽位、62×32B 微型树非根摘要。所有整数使用大端字节编码，没有磁盘指针转换。
- B=F=32，容量是 32 的倍数，最大 2^20 条。`MaxRecords=32^H` 时冻结后所有层均满；其他容量会将最后的部分内部页一并固定。
- Main 覆盖前 `32q` 条，Buffer 覆盖最后 `m` 条。Main 根采用覆盖 q 个叶页所需的最小高度，所有层按从左到右的固定分组填充。
- 哈希公式保持附件不变：Value=`H(value)`，槽位=`H(key || digest)`，二叉父节点=`H(left || right)`，组件根=`H(main || main_max_key || buffer)`。空槽为 32B 零；空 Buffer 为其五层聚合根，空 Main 为 `H(空串)`。
- 验证器的输入 State 必须是调用方已接受的完整检查点，包含组件身份、算法、容量、起始序号、记录数及首末键等。Root 单独不绑定这些外部字段。树形从可信记录数推导；有序唯一不变量由合法初态和追加算法建立。
- 单写者通过锁串行提交；读取通过 `atomic.Pointer` 取得完整旧/新 View。旧 Buffer 和内部右脊柱逐批 COW，封存页只写入 Arena 一次。旧视图优先解析自己的右脊柱，由 Go GC 保留历史页。

## 写入与 Value

每批先验证全部键序和容量，再复制正文、计算 Value 哈希并追加 ValueStore。成功后构建私有索引、合并页内脏路径，自底向上每个受影响内部页只计算一次，最后原子发布。`ValueHashWorkers` 可以调整值哈希并行度，不改变根。

未跨页的批次完全不更新 Main；判断条件为 `m+S<32`。满 Buffer 的叶根直接复用，页面复制到最终 Arena 槽位时不重新哈希。大批次创建多个新页面，但至多复制一个旧 Buffer 和每层一个旧内部页。

`MemoryValues` 与 `FileValues` 提供相同接口。`GetRef` / `RangeRefs` 只返回索引项；`Get` / `Range` / `ProveRange` 会读取正文，后者的实际开销取决于 ValueStore。失败的 Value 写入不会发布新索引，可能留下不可达尾部字节。

## 证明

`VerifyRange` / `VerifyGet` 独立于服务器页面与 ValueStore。范围证明打开连续位置 `[a,b)` 以及相邻前驱/后继；页内多重证明合并边界路径，完整返回子树由结果重建。验证器检查键序、真实查询、连续位置、首尾边界、根及材料完全消费。空结果、未命中和 Main/Buffer 交界使用相同规则。

`ProveConsistency(oldState)` 只需要当前 View 与旧描述符。前缀和新增区间分别分解成对齐的完整页子树与边界叶内二叉子树，传输根与末键，无需正文。同一份前缀材料同时重建旧根与新根，支持旧 Buffer 仍在 Buffer、转为 Main 叶页及 Main 长高。

一致性证明首版采用便于核对的保守 frontier，成本为 `O(F log_F N + log B)`，固定 F=32 时为 O(log N)。内部页的多个相邻子项尚未进一步通过页内微型树聚合；**当前不承诺附件的 <1KB 上界**。该原语验证前缀保留，不证明新增不透明子树内部排序，也不处理不同客户端之间的分叉发现。

证明可通过 JSON 往返后独立验证。`PayloadBytes()` 统计字段负载，不包括 JSON 膨胀、数组长度及外层检查点；论文实验应另行明确传输编码。

## 冻结导出与测量

组件达到 MaxRecords 后自动冻结，Buffer 恰好为空；`Freeze` 只接受此状态。`WriteIndexTo` 顺序写出连续 Arena 与 4KB Footer；Linux 的 `WriteIndexFile` 使用 writev，并处理短写和 EINTR。导出不重新哈希、不重建页面，写入从目标文件当前位置开始。它是冻结交接接口，持久化确认不属于该内存实验。

`View.Stats()` 给出最后一批的槽位哈希、微型树哈希、Main 微型树哈希、组件哈希、旧页复制、新满叶页及预分配页面字节。预计算空树不计入每批哈希；Value 哈希单独属于正文成本。2^20 条的 Arena 为 138,547,200B，约 132.13MiB，不含正文、历史 COW 页和运行时对象。

`BenchmarkAppend` 的一次 Go op 是一个 32768 条记录的完整组件，包含创建、正文哈希、MemoryValues 追加、COW 和索引更新，另外报告 records/s、ns/record。查询基准分别测 Main、Buffer、跨界范围与未命中的 Generate/Verify；一致性证明单独测量。没有把单次 smoke 输出作为性能结论。

正确性测试采用独立的自底向上构树 oracle，对照两种哈希的每个前缀、批次切分及四层树边界；另覆盖旧视图、并发发布、正文与证明篡改、错误原子性、128 位键、精确页面导出和真实 Value/Index 文件。
