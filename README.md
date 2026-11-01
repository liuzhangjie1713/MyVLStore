# VLStore

VLStore 是面向严格有序可信日志的 Go 存储引擎研究原型，包含可替换组件索引、
分页 BMB+Tree 内存组件、复用页面与证明算法的磁盘组件，以及引擎协调层。
支持可验证查询、一致性证明、后台 Flush 和保存数据集后只读重开。

完整架构、协议、文件格式和实验口径见 **[VLStore 设计方案](doc/VLStore设计方案.md)**。

## 目录

| 目录 | 职责 |
|---|---|
| `index/` | 组件索引契约与默认 MMR 实现 |
| `memtable/` | 内存组件及共同测试、基准 |
| `disktable/` | 正文文件、磁盘索引、缓存与发布 |
| `component/` | 内存与磁盘共享的读取、证明和存储契约 |
| `engine/` | 生命周期、全局检查点、跨组件查询与证明、保存重开 |
| `model/`、`internal/` | 基础模型及共享实现 |
| `cmd/` | 单组件、Flush、数据集三个演示 |
| `doc/` | 统一设计方案、验证记录、历史资料和论文 |
| `scripts/plot/` | 历史图表脚本，新输出写入本地 artifacts |
| `data/`、`artifacts/` | 本地输入与实验产物，不提交数据文件 |

## 快速开始

使用 go.mod 指定的 Go 工具链；make check 另需 Python 3。

```bash
make check
go run ./cmd/bmbdemo -records 1024 -batch 17 -hash blake3
go run ./cmd/flushdemo -records 320 -capacity 96 -batch 70 -hash sha256
go run ./cmd/datasetdemo -mode build -dir /tmp/vlstore-dataset -records 320 -capacity 96
go run ./cmd/datasetdemo -mode read -dir /tmp/vlstore-dataset -lo 120 -hi 620
```

目录应为新的实验目录。独立认证时，在 read 传入 `-root <可信写者保留的根>`。
SaveDataset 显式保存，Close 不自动保存；重开后只读，不提供崩溃自动恢复或续写。

组件索引默认 MMR，可通过 engine.Config.Index 注入其他实现；客户端匹配设置
engine.Verifier.Index，数据集重开匹配设置 engine.DatasetOptions.Index。
可信根及实现选择由调用方独立确定。

运行 make bench-smoke 检查基准入口；正式实验固定条件并重复取样。
[历史资料](doc/archive/README.md) 与旧图表均注明来源及适用范围。
