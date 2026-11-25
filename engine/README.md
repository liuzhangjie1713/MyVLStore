# 引擎协调层

协调组件索引、内存组件和磁盘组件，提供全局快照、跨组件证明及保存重开。Config.Index 注入索引工厂，默认 MMR。

AppendBatch 跨组件也整批一次发布；AppendBatchWithOptions 的 Sync=true 提供逐批日志耐久确认。
前台提交和后台 Flush 共用每个日志文件已同步到的位置，避免对同一文件末端重复调用同步。
新库以带 CRC32C 的批次分片恢复，重开接纳完整批次并截断明确残缺的尾部；CRC 错误报错。
旧 v1 库只读保留。Checkpoint 保存恢复边界和认证状态，不是同步批次的唯一耐久入口。

`Config.BMBVersion` 选择建库时的组件承诺格式。缺省值 0 在新库使用 v2 补空尾页，在已有库沿用已保存的版本。
设置 `bmbtree.CompactTailVersion`（3）可新建紧凑尾页库。v3 每批仍发布可核验根，尾页晋升复用满叶编码。
重开时显式配置必须与检查点一致。一致性证明接受同格式的两个检查点。

Config.WriteOptimizations 默认 AllWriteOptimizations，可按位关闭 ParallelRecordHash、OverlapLogWrite、
ReuseWriteScratch、ParallelAuthentication；0选择参考路径。ValueHashWorkers 默认4，实际工作量较小时串行。
同步调用期间借用只读输入，所有工作（含失败路径）结束后才返回；随后调用者可复用输入。
写入scratch由单写者跨组件复用，Close释放。SHA-256及认证编码保持不变。
在支持 AVX-512F 且没有 SHA-NI 的 amd64 主机上，至少含 512 条记录、平均正文不超过 128 B 的 SHA-256 写入分片和组件验证可批量计算槽摘要和完整叶页的第一层父摘要。写入侧需要启用 `ParallelAuthentication`。其他输入使用原有哈希路径，摘要与证明格式一致。
完整叶页直接写入页头、槽和父摘要。启用日志重叠与并行认证时，足够大的片内批次
会在写日志期间预计算独立满叶的父摘要，日志成功后再填记录引用和发布。
同步批次的最后一个大分片写完即可启动该日志文件的同步，与剩余哈希和 BMB 更新重叠。
引擎等认证、本批及此前日志和必要的目录同步都成功后，再发布批次快照。
Linux 下使用写入 scratch 的大正文分片通过定点向量写直接借用正文，其他分片沿用分块缓冲。

详细协议和运行方式见 [VLStore 设计方案](../doc/VLStore设计方案.md)。
