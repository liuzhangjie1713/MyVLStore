# VLStore端到端实验运行器

Linux 单机实验，调用真实 engine，不改变存储引擎或默认同步策略。
完整设置见 [实验套件方案](../../doc/实验套件方案.md)。

构建：

    go build -trimpath -o artifacts/bin/vlbench ./cmd/vlbench

执行单次建库，再在另一进程以受信结果核验全部正文：

    artifacts/bin/vlbench build -dir /tmp/vlstore-example-db -output /tmp/vlstore-example-write.json -records 100000 -batch 100 -value-size 128 -seed 17 -profile controlled
    artifacts/bin/vlbench verify -input /tmp/vlstore-example-write.json -output /tmp/vlstore-example-verify.json

路径必须是新的，输出文件必须放在数据库目录外。Flush 和最终 Checkpoint 默认同步；
批次默认在成功返回前同步日志，批次响应包括同步耗时。测量非逐批同步模式时，
使用 `build -sync-writes=false`，吞吐仍计入最终 Checkpoint。
记录 Topen/Tbuild/Tcreate/Tcheckpoint/Tclose，Tbuild 包含最后 Checkpoint。
结果 configuration.sync_writes 显式记录确认语义；同步、异步结果使用不同输出目录。
新库使用原子批次日志 VLSVLG02，每个组件内批次分片另占 64B；此前 VLSVLG01 结果是旧协议基线，
不能直接当作新协议或逐批耐久写入性能。旧数据集仍支持只读查询验证。
输入采用可复现的计数器生成器，key(i)=2*(i+1)，Value仅取决于seed和i，与批次无关。
输入流生成在连续 Tbuild 内，原始延迟采集开销保留在实测中。
u64le文件按批次顺序保存纳秒响应，写文件和统计分位数在计时外。
RSS由内核在Checkpoint后取得，包括运行时及延迟数组；Go堆字段是边界采样，不是堆峰值。

## 写入流水线与消融

默认仍为SHA-256。`-value-hash-workers`默认4；`-write-optimizations`默认
`parallel,overlap,reuse,auth`，分别控制记录间并行、哈希/日志重叠、正文借用与临时缓冲复用、slot和完整叶页认证优化。
传入`none`关闭全部；也可省略某项，例如`parallel,reuse,auth`关闭重叠。
配置会保存到write.json，verify按保存的参数重开。旧结果缺少新字段时仍按保存的可信状态校验。

运行分阶段配对消融，输出与数据库目录必须全新：

    python3 scripts/bench/run_write_ablation.py --binary artifacts/bin/vlbench --before parallel,overlap,reuse --after parallel,overlap,reuse,auth --output artifacts/write-ablation-auth --database-root /tmp/vlstore-write-ablation-auth
    python3 scripts/bench/audit_write_ablation.py artifacts/write-ablation-auth

默认10个配置：N=1万/10万/100万、正文32B/128B/1KiB/4KiB/64KiB和批次1/100/1000的规模、正文、批次切片；不是完整笛卡尔积。
每配置两种策略、5个固定种子，共100次独立进程建库；顺序随机化，每库均在独立进程逐条核对正文与证明。
数据库只在核验成功后清理，保留write/verify JSON、命令、日志、全部延迟样本、源码快照、二进制摘要与配对统计。
吞吐包含最终 Checkpoint。两套运行器默认逐批持久化，使用 `--no-sync-writes` 可切换到
非逐批同步模式。复跑此前的非逐批同步实验时显式传入该选项，结果会记录实际模式。
收益区间按5个配对吞吐比计算95% t区间；核验耗时不进入写入吞吐。
已完成的分阶段结果见[写入流水线优化与消融实验](../../doc/写入流水线优化与消融实验-20261103.md)。

用两轮配对实验区分连续区间更新和紧凑尾页。第一轮传 `--tail-workload`，用
`--before-binary` 指定使用脏位图的基线，`--binary` 使用当前版本，两组使用相同的写入优化参数。
第二轮使用同一个当前二进制，并传 `--compact-tail`，将更新组切换到 BMB v3。
两轮均覆盖批次 1、4、8、32、1000。单次建库可用 `build -bmb-version 3`。
核验同格式数据的全局根，以及两个格式的记录内容和组件主树根。

完整写入矩阵：四个规模、四个批次、五个正文大小和一个默认配置参考点。
相同配置去重后12个点，种子17/29/43/71/101，各5个进程，共60次。
运行器检查数据目录底层非旋转设备、容量、固定CPU、源码指纹、每次文件布局及完整重开验证。
输出与数据库根目录均必须不存在；已有数据不会被清理或覆盖。

    python3 scripts/bench/run_write.py --binary artifacts/bin/vlbench --output artifacts/write-ssd-20261102 --database-root /tmp/vlstore-write-20261102 --mode full --cpus 8,10,12,14

先将mode改为pilot并使用另一组新目录，可核验流程。试跑不进入正式统计。
4个CPU应选当前机器同一NUMA节点的不同物理核；GOMAXPROCS=4、GOGC=100、GOMEMLIMIT=off。
目录名可自行调整；/tmp是否在SSD上由运行器通过sysfs核验，不能假定所有主机都如此。

生成PDF/SVG/PNG与报告（依赖matplotlib、numpy）：

    python3 scripts/plot/write_results.py artifacts/write-ssd-20261102 --report doc/写入实验结果-20261102.md

吞吐置信区间以5次独立run为单位，用df=4的双侧95% t区间。
全部数据、源码快照、二进制摘要、参数、日志和设备映射保存在结果目录。
CLI的verify包含读取与oracle，专用于正确性；不作为E5客户端验证耗时。

## 点查询

point复用受信write.json所记录的数据集、根和资源配置，仅只读打开数据文件。
单次流程验证示例：

    artifacts/bin/vlbench-point point -input artifacts/write-ssd-20261102/runs/r01-controlled-n1000000-b100-v128/write.json -output /tmp/vlstore-point-example.json -class uniform -queries 100000 -warmup 10000 -query-seed 17

正式矩阵先做两次短校准，按N与类别固定请求数，C/D相同N的均匀命中采用相同请求数与轨迹。
50个独立进程覆盖4个规模的均匀命中、千万条下的冻结/活跃命中与3类缺键，以及默认配置参考。
每配置5次，每次至少100000请求，目标窗口至少30秒；固定请求数有20%校准余量。

    python3 scripts/bench/run_point.py --binary artifacts/bin/vlbench-point --write-results artifacts/write-ssd-20261102 --output artifacts/point-ssd-20261102 --cpus 8,10,12,14

VLPQ外层响应v1使用大端整数，包含长度、版本、found、307B全局State、完整记录和带版本的engine.RangeProof。
当前命中使用全局证明v4与单条包含路径，缺键使用全局范围证明v3。冻结组件和目录邻居使用紧凑表示，验证端重建原状态和描述符。
客户验证使用预先保留的根，不能用响应自己的根代替。codec仅是实验适配，不改变承诺或持久文件格式。
Point响应总字节=321+实际proof字节+实际记录字节，存在记录时记录编码为20+V。
缺键不携带记录。

测量分别记录查询与生成、编码、解码、完整验证和直接整体墙钟。
所有请求进入log2直方图，每个2倍区间划分256桶，分位数取桶上界，误差不超过0.390625%。
均值、最大值和计数独立精确累计；不从诊断样本计算分位数。
诊断样本每1024次保留一条，按80B的10个u64le字段：
sequence、numeric_key、query_ns、encode_ns、decode_ns、verify_ns、local_ns、proof_bytes、response_bytes、found。
取时空链控制单独测量，不从原始时延中扣除。CPU使用另一次100000请求的分阶段回放；
验证以256条解码响应为一组，预备响应在计时外完成。

    python3 scripts/bench/audit_point.py artifacts/point-ssd-20261102
    python3 scripts/plot/point_results.py artifacts/point-ssd-20261102 --report doc/点查询实验结果-20261102.md

点查在固定应用缓存与预热规则下运行，不驱逐OS页缓存，不标为冷盘或网络实验。

## 范围查询

range复用已完整核验的SSD写入数据集，仅只读打开；输入根来自受信write.json。
每次实际调用ProveRange读取完整正文，完整响应编码/解码后调用独立VerifyRange。
查询使用闭区间，rows是返回条数，不是数值键跨度。

    go build -trimpath -o artifacts/bin/vlbench-range ./cmd/vlbench
    artifacts/bin/vlbench-range range -input artifacts/write-ssd-20261102/runs/r01-controlled-n10000000-b100-v128/write.json -output /tmp/vlstore-range-example.json -mode frozen -rows 1600 -queries 1000 -warmup 100 -query-seed 17 -cpu-queries 100

模式：uniform在全局合法起点均匀采样，frozen限制在冻结前缀，within在一个冻结组件内，
cross跨一个冻结/冻结边界；aligned和offset要求rows是K的倍数，分别起于组件边界及半组件位置。
latest反复查询固定最新窗口。empty_inside/empty_gap/empty_outside要求rows=0，
查询合法lo=hi缺失键，分别处于组件内、组件间、全局范围外。

VLRQ外层响应v1使用大端整数，包含307B全局State、u64记录数、每条16B键/u32长度/实际正文及全局范围证明v3。
ResultBytes=8+rows*(20+V)，ResponseBytes=321+ProofBytes+ResultBytes。
整覆盖冻结组件在证明中只有32B主树根和一个标记；客户端仍完整哈希和验证所有返回正文。
新解码器要求当前证明版本，历史响应应使用生成它的实验二进制。持久化文件和根承诺沿用原格式。

正式矩阵：窗口200–12800条、四个全局规模、同组件/跨边界、1/2/4/8K整覆盖/半组件偏移、
五个正文大小、默认配置参考、最新1600条及三类空结果。重合点去重后30配置×3=90个独立进程（用户在15次完成后调整次数，保留已完成结果）。
每组两轮校准后固定Q=max(最低次数,ceil(最快校准QPS*30*1.25))。
正结果同N/V/R、空结果同N/V/模式固定相同Q；配置顺序随机化。
默认最低1000次；R>=K且组内任一配置1000次预计超过60秒时，最低改64。
Q<1000主报均值/中位数，p95仅描述；Q<10000不把p99作为稳定尾部结论。
规则在正式运行前固定，校准数据不进入正式汇总。

    python3 scripts/bench/run_range.py --binary artifacts/bin/vlbench-range --write-results artifacts/write-ssd-20261102 --output artifacts/range-ssd-20261102 --cpus 8,10,12,14
    python3 scripts/bench/audit_range.py artifacts/range-ssd-20261102
    python3 scripts/plot/range_results.py artifacts/range-ssd-20261102 --report doc/范围查询实验结果-20261102.md

预热约16MiB正结果（2–2000次），空结果10000次，全部正式请求进入6项直方图。
诊断样本步长max(1,ceil(Q/4096))，每条128B，按以下16个u64le字段顺序：
sequence、start、numeric_lo、numeric_hi、rows、query_ns、encode_ns、decode_ns、verify_ns、
local_ns、proof_bytes、response_bytes、result_bytes、selected_components、full_components、body_bytes。
CPU另行回放：最多1000次且约不超过100万条或64MiB结果记录，至少2次；空结果10000次。
验证响应分约2MiB块预备，至少1个至多256个响应；准备不计入验证CPU。
所有分位数来自全量直方图；QPS包含驱动与指标采集，Tlocal直接计整个调用链。

范围矩阵默认3次重复（种子17/29/43），95% t区间df=2；也可显式设置--repeats 5。
按用户要求调整重复次数时，用--resume --repeats 3继续未完成矩阵；保留校准Q、原始数据和前后源码/manifest。
恢复要求测量二进制和所有Go源码不变；只允许调度脚本修订，不会丢弃已完成的重复。

## 存储占用

E6使用Python整理历史写入结果，不调用当前Go引擎。选择B=100的四个N、五个正文大小及默认配置，
去重后9个配置；按用户要求默认选择种子17/29/43，每配置3份独立建库数据集。
先校验原始写入产物的封存摘要，再只读核对SSD目录与原清单的文件名、长度和分配块字节。
输出目录必须是新的，数据库文件保持只读。

    python3 scripts/bench/run_storage.py --write-results artifacts/write-ssd-20261102 --output artifacts/storage-ssd-20261102 --repeats 3
    python3 scripts/bench/audit_storage.py artifacts/storage-ssd-20261102 --check-live
    python3 scripts/plot/storage_results.py artifacts/storage-ssd-20261102 --report doc/存储占用实验结果-20261102.md

收集源码自动保存为collection-source.tar.gz，审计按该快照验证来源，不要求当前引擎仍是建库时版本。
audit省略--check-live可仅核对归档；启用时还逐文件核对当前SSD目录。
图表依赖matplotlib、numpy，输出PDF/SVG/PNG、原始CSV、汇总CSV和报告。
所有run保存原始整数，均值与95% t区间按独立建库数据集计算，默认df=2。

LogicalBytes=N*(16+V)，空间放大=全部持久文件长度/LogicalBytes；
文件分配块使用st_blocks*512另报。逐项列出vlog、idx（含Footer）、dataset.json和LOCK。
活跃尾部未持久化idx，必须报告覆盖率、idx/N及idx/frozen_records；无冻结记录时后者为N/A。
重开时间、写入峰值RSS复用相同种子的历史指标，不是本次目录统计耗时。
构建期间临时文件峰值没有采样，报告N/A。旧03013ca文件格式结果与后续格式分别报告。
