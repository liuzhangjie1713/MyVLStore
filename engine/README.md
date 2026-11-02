# 引擎协调层

协调组件索引、内存组件和磁盘组件，提供全局快照、跨组件证明及保存重开。Config.Index 注入索引工厂，默认 MMR。

AppendBatch 跨组件也整批一次发布；AppendBatchWithOptions 的 Sync=true 提供逐批日志耐久确认。
新库以带 CRC32C 的批次分片恢复，重开接纳完整批次并截断明确残缺的尾部；CRC 错误报错。
旧 v1 库只读保留。Checkpoint 保存恢复边界和认证状态，不是同步批次的唯一耐久入口。

Config.WriteOptimizations 默认 AllWriteOptimizations，可按位关闭 ParallelRecordHash、OverlapLogWrite、
ReuseWriteScratch、ParallelAuthentication；0选择参考路径。ValueHashWorkers 默认4，实际工作量较小时串行。
同步调用期间借用只读输入，所有工作（含失败路径）结束后才返回；随后调用者可复用输入。
写入scratch由单写者跨组件复用，Close释放。SHA-256及认证编码保持不变。

详细协议和运行方式见 [VLStore 设计方案](../doc/VLStore设计方案.md)。
