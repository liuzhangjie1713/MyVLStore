# 磁盘组件与 Flush

一个满载组件对应两个文件：完整键值日志 `.vlog` 和分页索引 `.idx`。正文在内存组件写入阶段已追加；Flush 只导出索引，不搬运正文、不重建树、不重算页面哈希。页布局和 State v2 根定义与内存一致。

## 格式与共享核心

索引为 `[叶页][第1层内部页]...[根页][4096B Footer]`，每层只保存有效页。使用 `BMBPG003` Footer，保存算法、版本、容量、完整检查点和各层偏移/页数。打开时以检查点推导树形，检查完整文件长度、各层布局、保留字节与根页承诺；不重新哈希全部索引。Footer 没有新增 CRC，内部自洽不等于建立外部信任。

`OpenBMB` 返回只读 `BMBTable`，共享 `internal/bmb.Reader` 的 `Get/Range/ProveGet/ProveRange/ProveConsistency`；`Snapshot()` 满足共同 `memtable.Snapshot` 契约，验证器仍是 `bmbtree.Verifier{}`。`ExpectedRoot` 可在打开时核对已有可信根，验证查询时仍应显式传入独立锚定的根。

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

## 查询执行

每个查询独立缓存边界路径页面。范围端点只定位一次，返回连续记录位置；扫描绕过内部路由，直接连续读取叶页，每次最多 256 页（1MiB）。完全覆盖的子树不提取证明材料，只提取边界需要的微型树摘要，保持原输出顺序。查询中的页面和文件错误返回给调用者，不转化为空结果。

`ValueFile.ReadBatch` 合并相邻完整记录引用；记录头也包含在 Size 内，空 Value 不会破坏连续性。遇到未选择的记录、新跨度超过 1MiB 或单条超大记录时分开读取，单次 `ReadAt` 不超过 1MiB。返回完整 Record，正文归调用方所有，切片容量不会越过对应记录。结果仍整体物化，分块读取不等同于流式输出。引用必须位于实际文件范围内，且 Size 与记录头一致；共享 BMB 读取器还会核对记录键。

`PerRecordValues` 隐藏批量读取能力，用于相同工作负载的逐条读取对照；它不改变结果、Root 或证明。

## 内部页缓存

- `CacheTop`（零值默认）：固定根及其下一内部层；一百万条组件为 33 页、132KiB。
- `CacheAll`：固定全部内部页；同一组件为 1057 页、约 4.13MiB。
- `CacheNone`：不固定内部页，作为对照。

可传入共同的 `NewPageCache(pages)`，在多个组件间对剩余内部页使用同一页数预算的 LRU。叶页扫描不占用它。固定页预算与 LRU 预算分别计算；关闭表会清除该来源的缓存项。缓存不提供额外信任，也不影响证明格式。

## 发布流程

`FlushBMB(ctx, indexPath, frozenView, pairedValues, FlushOptions{})`：

1. 验证满载冻结、目标文件不存在；创建同目录临时索引。
2. 同步正文文件；原样导出各层页面和 Footer。冻结写入已经完成右脊柱归位。
3. 同步临时索引、关闭、同目录改名，再同步目录；正文在另一目录时也同步其目录。
4. 以冻结根作为预期根打开磁盘表，成功后由引擎发布。

失败时不授权释放内存视图，临时文件会清理；改名后的失败可能留下完整最终索引。目标路径由单个引擎拥有，不支持多个写进程争用同一路径。默认同步只保证成功 Flush 的文件发布，不等同于前台每批追加的耐久确认。

`NoSync=true` 是显式实验模式。`.vlog` 以 8B `VLSVLG01` 开头，后续记录为 `[Key(16B)|ValueLength(4B)|Value]`。所有整数使用大端，没有 BatchHeader。叶槽保存指向记录起始位置的 uint64 Offset 和包含头部的 uint64 Size；页和槽大小不变。旧纯正文格式不能直接重开，需重新构建实验数据。

`ValueFile.AppendBatch` 按最多 1MiB 缓冲拼接顺序写入，只在整批成功后发布文件结束位置。失败时截断回批次前偏移；截断失败则拒绝后续追加。`Scan(ctx,end,callback)` 用有界缓冲解析指定前缀，返回完整记录及原始 RecordRef，不追加任何字节。日志自身不承诺崩溃下批次原子恢复。

`engine.SaveDataset` 保存已同步的日志边界；`OpenDataset` 重放未满组件并核对 Root，冻结组件仍直接打开索引。NoSync 在保存时同样跳过同步，仅供实验。恢复读取使用独立的顺序扫描，不计入热查询 IOStats。

## 实验

```bash
go test ./disktable -v
go test ./disktable -run '^$' -bench . -benchmem -benchtime=1x
go test ./disktable -run '^$' -bench '^BenchmarkDiskQuery$' \
  -benchmem -benchtime=1s -count=5 -cpu=1
```

工作负载复用 `memtable/bench.OrderedRecords`。磁盘查询基准用 1KiB 正文，比较点查与一万条范围、两种哈希、三种内部页缓存和逐条/合并正文读取；构建与 Flush 不计入查询时间。Generate 与 Verify 分开，Breakdown 通过 `ProveRangeWithStats` 记录定位、索引扫描、正文读取和证明提取的阶段墙钟耗时，包含计时与对应处理开销。轻量点查优先使用不计时的 Generate 总延迟。

`IOStats` 记录应用层 `ReadAt` 调用和返回字节，不能解释为物理设备 I/O。默认实验已写入并预热文件，不代表冷盘；`-benchtime=1x` 只检查入口。固定缓存字节不是进程总内存。`BenchmarkFlush` 每次使用新写入的正文文件和新冻结组件，比较默认同步与跳过同步。组件构建、摄入和文件删除在计时外；正文同步、索引导出、目录发布及打开磁盘读取器在计时内。
