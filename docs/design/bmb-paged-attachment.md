# 面向有序可信日志的分页 BMB+Tree 内存组件完整设计方案

## 1. 核心架构定位与设计概览

本方案定义可信日志存储引擎的核心内存组件——**分页缓冲 Merkle B+ 树（Paged Buffered Merkle B+ Tree，简称 `BMB+Tree`）**。该组件专为**严格按序追加（Strictly Ordered Append-Only）**且已完成**键值分离（Value 先行写入 `Value File`）**的日志流设计，通过**“左侧满叶主树（Main Tree） + 顶层短路挂载缓冲叶页（Buffer Node）”**的双区协同结构，同时实现高频小批次写入下的极低哈希开销、微秒级冷热分流可验证查询、以及满载冻结时的零转换磁盘导出。

### 1.1 `BMB+Tree` 三步核心运转流（对应架构图）

组件顶层由一个轻量级三元组根块 **`Root = [ h_m | t_max | h_b ]`** 统领，其中 `h_m` 为左侧 Main Tree 的根哈希，`t_max` 为当前 Main Tree 中最后一条日志的键（即图中的 $t_{89}$），`h_b` 为右侧 Buffer Node 的页根哈希：

1. **步骤 ① 追加新日志（`append new log`）**：
   * 当新日志 $(t_{99}, v_{99})$ 到达时，其原始负载 $v_{99}$ 先行写入组件配对的 `Value File` 并计算出 `value_hash` 与文件偏移 `value_offset`。
   * 索引项直接追加至右侧挂在顶层的 **Buffer Node**（容量 $B = 32$）。在 Buffer Node 未写满 32 条前，**左侧庞大的 Main Tree（`h_m`）保持 100% 静止，零内部节点更新**；每次批次提交仅需更新 Buffer Node 的页内微型二叉树得到新 `h_b`，并计算一次顶层三元组哈希 $\text{Comp\_Root} = H(h_m \parallel t_{\max} \parallel h_b)$。
2. **步骤 ② 提交缓冲节点（`commit buffer node`）**：
   * 一旦 Buffer Node 写满 32 条日志，该 4KB 页面即刻封存（Sealed）。由于 Buffer Node 与 Main Tree 叶子页采用 **100% 相同的 4KB 页面格式**，该页面直接作为第 $q$ 号完整叶子页挂入左侧 Main Tree 的最右下角，**其已算好的页根哈希 `h_b` 直接复用为 Main Tree 新叶子的 `node_hash`（零叶子重算）**。
   * 随后沿着 Main Tree 最右侧脊柱（Right Spine，最多 $H \le 4$ 层）自底向上更新内部节点哈希得到新的 `h_m`，将顶层分隔键 `t_max` 推进至该满页的末尾键（如 $t_{99}$），并将 Buffer Node 重置为空（$h_b = H_{\text{empty}}$）。
3. **步骤 ③ 满载冻结并刷写磁盘（`freeze & flush`）**：
   * 组件的最大容量阈值 $N_{\max}$ 严格设定为 32 的正整数倍（推荐设为满幂次 $32^H$，如 $32^3 = 32,768$ 或 $32^4 = 1,048,576$）。
   * 当第 $N_{\max}$ 条日志写入时，恰好触发最后一次 `② commit buffer node` 将最后 32 条日志并入 Main Tree，此时 **Buffer Node 自然归空（$m = 0$）**。组件立即进入只读冻结态（Frozen），后台线程直接将完整的 Main Tree 通过 `writev()` 顺序写入磁盘 `Index File`，**磁盘文件完全无需考虑或存储 Buffer Node**。

### 1.2 核心系统参数表

| 参数名称 | 设定取值 | 设计依据与对齐说明 |
| :--- | :--- | :--- |
| **键宽度（`KeyBytes`）** | `16 Bytes`（`uint128` 大端） | 兼容 `[Timestamp (8B), Monotonic_SeqNo (8B)]` 复合单调键，按字节序严格递增 |
| **哈希摘要宽度（`DigestBytes`）** | `32 Bytes` | 支持硬件加速的 `SHA-256` 或 `BLAKE3-256` |
| **逻辑页面大小（`PageBytes`）** | `4096 Bytes (4KB)` | 严格对齐操作系统虚拟内存页与 NVMe SSD 物理扇区，支持零序列化落盘与 `mmap` |
| **叶页容量 $B$ / 内部扇出 $F$** | $B = 32, \quad F = 32$ | $2^5$ 幂次对齐，每个 4KB 页内部恰好内嵌一棵 5 层完全二叉 Merkle 树 |
| **单组件冻结容量（`MaxRecords`）** | $N_{\max} = 32^H$（如 $32^4 = 1,048,576$） | 保证组件满载冻结时 Buffer 恰好归空、Main Tree 每一层页恰好填满，无需磁盘 Buffer |

## 2. 组件逻辑状态与不变量（State & Invariants）

设当前组件已发布的日志总条数为 $n$（$0 \le n \le N_{\max}$），全局起始序列号为 $\text{start\_seq}$：
$$q = \lfloor n / 32 \rfloor \quad (\text{Main Tree 中的完整叶页数}), \qquad m = n \bmod 32 \quad (\text{Buffer Node 中的尾部记录数})$$

### 2.1 状态结构定义

```cpp
// 1. 组件密码学与逻辑状态 (对外发布并参与审计验证)
struct ComponentState {
    uint64_t  component_id;      // 组件全局单调递增 ID
    uint64_t  start_seq;         // 组件首条记录的全局连续序号
    uint64_t  record_count;      // 当前已发布记录总数 n (n = 32 * q + m)
    uint128_t min_key;           // 组件内第一条日志的 Key (n=0 时为 0)
    uint128_t main_max_key;      // Main Tree 最后一条日志的 Key (即图中分隔键 t_89, q=0 时为 0)
    uint128_t max_key;           // 组件内最后一条日志的 Key (m>0 时为 Buffer 末键，m=0 时等于 main_max_key)
    uint8_t   main_root[32];     // 左侧 Main Tree 根哈希 h_m
    uint8_t   buffer_root[32];   // 右侧 Buffer Node 根哈希 h_b
    uint8_t   comp_root[32];     // 组件总根哈希 Comp_Root = H(h_m || main_max_key || h_b)
};

// 2. 不可变并发读取视图 (读者通过 AcquireView() 无锁获取)
struct PublishedView {
    ComponentState state;                // 当前快照的逻辑状态
    uint64_t       view_id;              // 运行时递增视图版本号 (不参与哈希)
    const Page*    main_root_page;       // 指向当前视图的 Main Tree 根页
    const Page*    right_spine[4];       // 当前视图固定的最右路径内部页快照引用
    const Page*    buffer_page;          // 当前视图固定的 Buffer Node 快照引用
};
```

### 2.2 核心结构不变量

1. **Main Tree 满叶不变量**：Main Tree 严格覆盖前 $32q$ 条记录（序号 $\text{start\_seq} \dots \text{start\_seq} + 32q - 1$），其中每一张叶页均 **100% 装满 32 条记录且永久不可变**。Main Tree 内部绝不存在未满的叶页。
2. **Buffer Node 边界不变量**：Buffer Node 严格覆盖最后 $m$ 条记录（$0 \le m < 32$）。“写满 32 条的 Buffer Node”仅作为批次构建内部的瞬态存在，一旦满 32 条必须在当批次内执行 `② commit buffer node` 移交至 Main Tree。
3. **满叶边界冻结不变量**：上层写入聚合器（Aggregator）以 $N_{\max}$ 为硬边界切分输入批次。当且仅当 $n = N_{\max}$（此时必然满足 $m = n \bmod 32 = 0$，Buffer 为空）时触发组件自动冻结（Freeze）。冻结后 $h_b = H_{\text{empty}}$，`main_max_key == max_key`，整个组件的全部记录均完整规整地收纳于 Main Tree 中。

## 3. 4096B 对称三区页面布局（Page Layout）

Main Tree 的**叶页（Leaf Page）**、**Buffer Node 页**以及 **内部页（Internal Page）** 统一采用完全相同的 **4096 Bytes（4KB）三区字节布局**（整数统一使用大端序编码）：

* **Zone 1：公共页头（Page Header，`[0, 64)`，64 Bytes = 1 Cache Line）**
* **Zone 2：定长槽位数组（Slot Array，`[64, 2112)`，32 × 64 Bytes = 2048 Bytes = 32 Cache Lines）**
* **Zone 3：页内微型二叉 Merkle 树（Intra-Page Micro Tree，`[2112, 4096)`，62 × 32 Bytes = 1984 Bytes）**

### 3.1 Zone 1：公共页头布局（64 Bytes）

| 页内字节偏移 | 字段名称 | 字节数 | 说明与约束 |
| :--- | :--- | ---: | :--- |
| `0` | `page_type` | `1B` | `1` = 叶页（Main Leaf 或 Buffer Node），`2` = 内部页（Internal Page） |
| `1` | `level` | `1B` | 叶页固定为 `0`；内部页为 `1, 2, 3...` |
| `2..4` | `valid_count` | `2B` | 当前页内有效槽位数（Main 叶页恒为 `32`，Buffer 页为 `0..31`，内部页为 `1..32`） |
| `4..8` | `page_id` | `4B` | 本页在所属层级 `Level_Arena[level]` 中的逻辑页号（`uint32`，不参与哈希计算） |
| `8..16` | `reserved` | `8B` | 保留字段，固定填零 |
| `16..32` | `min_key` | `16B` | 本页（或本子树）覆盖的第一条日志 Key（空 Buffer 时为全零） |
| `32..64` | **`node_hash`** | `32B` | **本页总根哈希**，直接等于页内微型二叉树的根节点 `micro_tree[1]` |

### 3.2 Zone 2：叶子槽位与内部槽位布局（32 × 64 Bytes = 2048 Bytes）

每个槽位严格固定为 `64 Bytes`（恰好对齐 1 条 CPU Cache Line），物理寻址字段（`value_offset`、`child_page_id`）与密码学承诺彻底解耦：

| 槽位类型 | 槽内字节偏移 | 字段名称 | 字节数 | 字段作用与哈希参与规则 |
| :--- | :--- | :--- | ---: | :--- |
| **`LeafSlot` / `BufferSlot` (64B)** | `0..16` | `key` | `16B` | 日志主索引键（严格递增），**参与槽位哈希** |
| | `16..48` | `value_hash` | `32B` | 原始日志正文的哈希 $H(\text{Value})$，**参与槽位哈希** |
| | `48..56` | `value_offset` | `8B` | 该日志在当前组件 `Value File` 中的起始字节偏移（`uint64`），**不参与哈希** |
| | `56..60` | `value_len` | `4B` | 该日志在 `Value File` 中的字节长度（`uint32`），**不参与哈希** |
| | `60..64` | `flags` | `4B` | 状态标记位（默认 `0`），**不参与哈希** |
| **`InternalSlot` (64B)** | `0..16` | `child_max_key` | `16B` | 对应子节点子树的最大 Key（用于二分查找路由与范围边界验证），**参与槽位哈希** |
| | `16..48` | `child_node_hash` | `32B` | 对应子节点页头的 `node_hash`，**参与槽位哈希** |
| | `48..52` | `child_page_id` | `4B` | 子节点在下一层 `Level_Arena[level-1]` 中的逻辑页号（`uint32`，与页头对齐），**不参与哈希** |
| | `52..56` | `reserved_flags` | `4B` | 对齐保留字段（`uint32`，固定为零），**不参与哈希** |
| | `56..64` | `child_rec_count` | `8B` | 该子节点子树包含的记录总数（由规范树形确定），**不参与哈希** |

### 3.3 Zone 3：极简页内微型二叉树与哈希公式（1984 Bytes）

对齐 [COLE (FAST '24)](https://www.google.com/search?q=https://www.usenix.org/system/files/fast24-zhang_ce.pdf) 等存储系统顶会设计，剔除冗余的多重外层包装，采用**定长 64B 单压缩块哈希**（刚好匹配 SHA-256 / BLAKE3 的 64B 块大小，硬件 SIMD 吞吐最高）：

1. **槽位叶子承诺（`tree[32 + i]`，$0 \le i < 32$）**：
   * 若槽位有效（$i < \text{valid\_count}$）：
     * 叶页 / Buffer 页：$\text{tree}[32 + i] = H(\text{key}_i \parallel \text{value\_hash}_i)$（输入恰好 $16\text{B} + 32\text{B} = 48\text{B}$）。
     * 内部页：$\text{tree}[32 + i] = H(\text{child\_max\_key}_i \parallel \text{child\_node\_hash}_i)$（输入恰好 $16\text{B} + 32\text{B} = 48\text{B}$）。
   * 若槽位为空（$i \ge \text{valid\_count}$，仅出现在未满 Buffer 页或 Main 最右路径内部页）：物理槽位置零，且 $\text{tree}[32 + i] = \mathbf{0}_{32}$（32 字节全零常量，无需调用哈希函数）。
2. **页内完全二叉树向上聚合（`tree[j]`，$j = 31 \dots 1$）**：
   $$\text{tree}[j] = H(\text{tree}[2j] \parallel \text{tree}[2j + 1]) \quad (\text{输入恰好 } 32\text{B} + 32\text{B} = 64\text{B})$$
   * **存储映射**：`Zone 3` 按顺序存放 `tree[2] .. tree[63]`（共 $62 \times 32\text{B} = 1984\text{B}$）；算出的根节点 `tree[1]` 直接写入 `Zone 1` 页头的 `node_hash` 字段！
   * **Buffer 零重算转正性质**：当 Buffer Node 写满 32 条时，其 `Zone 1 ~ Zone 3` 的全部 4096 字节与 Main Tree 标准叶页 100% 一致，直接移交至 Main Tree 即可，$h_b$ 原地成为该叶页的 `node_hash`。
3. **顶层三元组根哈希（`Comp_Root`）**：
   $$\text{Comp\_Root} = H(h_m \parallel t_{\max} \parallel h_b) \quad (\text{其中 } t_{\max} \text{ 为 } \text{main\_max\_key})$$

## 4. 内存组织、写入算法与零拷贝冻结导出

### 4.1 按层连续 Arena 与极轻量右脊柱写时复制（Right-Spine COW）

为同时实现**无锁并发快照读（`PublishedView`）**与**冻结时零内存大块拷贝直接 `writev()` 落盘**，内存管理采用**“封存页直写连续 Arena + 活跃右脊柱微池 COW”**策略：

* **已封存页连续池（`Level_Arena[0..H-1]`）**：
  * `Level_Arena[0]` 预分配 $N_{\max} / 32$ 个连续的 4KB 页槽（例如 $N_{\max} = 2^{20}$ 时为 $32,768$ 页 = 128 MB）。
  * 因为每个 Buffer Node 只有在**写满 32 条并彻底封存（不可变）后**才会通过 `② commit buffer node` 进入 Main Tree，所以放入 `Level_Arena[0]` 的所有叶页从写入那一刻起就是 **100% 永久只读的**，绝不会在后续批次中被修改或发生 COW！
  * 同理，当任何一层的内部页写满 32 个已封存孩子后，也直接封存归入连续的 `Level_Arena[l]`。
* **活跃右脊柱与 Buffer 微型 COW 池（仅 $\le 4$ 页 = 16 KB）**：
  * 在任意时刻，整棵 `BMB+Tree` 中处于未封存状态、可能被新批次修改的页面，**最多只有 Main Tree 最右侧路径上的 $H-1$ 张内部页（$\le 3$ 页）+ 1 张 Buffer Node 页 = 总计不超过 4 张 4KB 页面（仅 16 KB）**！
  * 批次更新时，仅对这 $\le 4$ 张活跃页执行写时复制（COW），旧视图继续安全引用旧的右脊柱页，而占 99.9% 体积的 `Level_Arena` 连续页池完全零拷贝共享。

### 4.2 批次写入与自底向上哈希算法（Batch Append Algorithm）

当上层提交一个有序日志批次 `Batch[0 .. S-1]`（已切分保证 $n + S \le N_{\max}$）时：

```text
算法 1: AppendBatch(old_view, Batch[0..S-1])
---------------------------------------------------------------------------------
1. 准备与并行值哈希:
   - 验证 Batch[0].key > old_view.state.max_key 且批次内 key 严格递增;
   - 多线程 SIMD 并行计算每条记录的 value_hash = H(Value)，并顺序追加写入 Value File，
     获取每条记录的 (value_offset, value_len);
   - COW 复制 old_view 的 Buffer Node 页作为当前构建器的 working_buffer。

2. 填充 Buffer Node 与触发 ② Commit Buffer Node:
   - complete_leaves = []
   - For each record (key, value_hash, value_offset, value_len) in Batch:
       将槽位写入 working_buffer 的下一个空闲位置，并计算 tree[32 + idx] = H(key || value_hash);
       If working_buffer.valid_count == 32:
           计算 working_buffer 的 Zone 3 内部节点 tree[31..1]，写入页头 node_hash;
           将 working_buffer 直接追加写入连续池 Level_Arena[0][q]，页号设为 q (q++);
           complete_leaves.append(working_buffer);
           开辟一张全新的空 working_buffer;

3. 批量更新 Main Tree 最右脊柱 (仅当 complete_leaves 非空时执行!):
   - If complete_leaves is EMPTY:
       // 常见小批次情况 (Sub-32 Batch): 完全不触碰 Main Tree!
       h_m 保持 old_view.state.main_root 不变;
       t_max 保持 old_view.state.main_max_key 不变;
   - Else (有 1 个或多个满叶页并入 Main Tree):
       COW 复制 Main Tree 最右路径上受影响的内部页 (最多 3 页);
       将 complete_leaves 的 (max_key, node_hash, page_id) 批量挂入 L1 -> L2 -> L3;
       按层级从低到高 (l = 1 .. H-1) 一次性重算受影响内部页的 Zone 3 微型树与 node_hash;
       若某个内部页满 32 个已封存孩子，将其固定入连续池 Level_Arena[l];
       更新 h_m = Root_Internal_Page.node_hash，更新 t_max = 最新并入满叶页的末键;

4. 更新尾部 Buffer 与发布新视图:
   - 若 working_buffer 非空 (m > 0):
       更新 working_buffer 的 Zone 3 微型树，得到 h_b = working_buffer.node_hash;
   - 否则 (m == 0):
       h_b = H_empty;
   - 计算新组件根 Comp_Root = H(h_m || t_max || h_b);
   - 原子安装并返回新 PublishedView。
```

### 4.3 满载冻结与 `writev()` 零转换刷盘（Step ③ Flush）

当 `record_count == N_{\max}` 时：
1. 此时算法 1 的第 2 步刚刚把最后一张满 32 条的 `working_buffer` 并入 `Level_Arena[0]`，且 `Level_Arena[0..H-1]` 中的每一张页面均已 100% 填满封存，`Buffer Node` 为空（$m = 0, h_b = H_{\text{empty}}$）。
2. 组件状态原子标记为 `FROZEN`，此时 `main_max_key == max_key`。
3. 后台刷盘线程构造 1 个 4KB 的 `Index File Footer`（内含 `comp_id`、`start_seq`、`record_count`、`min_key`、`max_key`、`h_m`、`h_b = H_empty`、`Comp_Root` 以及各层起始偏移 `level_start_offset[0..H-1]`）。
4. 调用一次 `writev(index_fd, iov, H + 1)`，将内存中本来就连续的 `Level_Arena[0]`、`Level_Arena[1]`……和 `Footer` **一次性顺序刷入磁盘生成 `Index File`**！全程 **0 次哈希重算、0 次指针转换、0 次 132MB 内存搬移**。

## 5. 可验证查询与客户端协同审计协议

系统对外仅暴露两个极简密码学验证原语：**可验证范围查询（`ProveRange`，单点查询即为 $[Q, Q]$ 的特例）** 与 **跨快照一致性证明（`ProveConsistency`）**。

### 5.1 基于分隔键 `t_max` 的冷热分流范围查询（`ProveRange(view, [L, R])`）

利用顶层三元组 `[h_m | t_max | h_b]` 中的分隔键 `t_max`（即图中 $t_{89}$），查询自动分流为三种情况：

| 查询区间 $[L, R]$ 与 $t_{\max}$ 的关系 | 查询与证明生成路径 | 性能与证明收益 |
| :--- | :--- | :--- |
| **1. 纯热尾查询（$L > t_{\max}$）** | **短路直达 Buffer Node**：完全跳过左侧 4 层高的 Main Tree！直接在右侧单张 `Buffer Node` 页内二分定位 $[L, R]$，返回顶层 `(h_m, t_max)` + `Buffer Node` 页内微型树边界证明 | **树遍历深度降为 1**，证明体积仅需 $\le 5$ 个页内兄弟哈希（$< 256\text{ Bytes}$） |
| **2. 纯历史查询（$R \le t_{\max}$）** | **仅查左侧 Main Tree**：完全跳过右侧 Buffer Node！从 Main Tree 根页向下定位前驱记录 $a-1$（$< L$）和后继记录 $b$（$> R$），沿首尾两条边界路径从各层 Zone 3 提取 5 个兄弟哈希，并附上顶层 `(t_max, h_b)` | 中间完全覆盖的叶页与内部子树由客户端根据返回日志自底向上重建，**零中间证明传输** |
| **3. 跨界查询（$L \le t_{\max} < R$）** | 左边界 $L$ 在 Main Tree 中定位前驱 $a-1$ 并提取左边界路径证明；右边界 $R$ 在 Buffer Node 中定位后继 $b$ 并提取 Buffer 页内证明；拼接 `[a, b)` 连续记录返回 | 由于 Main Tree 最末一条记录（序号 $32q-1$）与 Buffer Node 第一条记录（序号 $32q$）序号严格连续，天然保证跨界处无任何记录遗漏 |

### 5.2 客户端“搭便车”协同审计：跨快照一致性证明（`ProveConsistency`）

为使普通查询客户端在查询的同时自动充当防篡改/防回滚审计员（无需传输新增日志原文），系统提供从历史快照 $S_1(n_1, \text{Root}_1)$ 到当前快照 $S_2(n_2, \text{Root}_2)$（$n_1 < n_2$）的 $\mathcal{O}(\log N)$ 一致性证明：

1. **证明构造内容（服务端生成）**：
   * 若 $S_1$ 时存在非空旧 Buffer（$m_1 = n_1 \bmod 32 > 0$）：服务端无需重传这 $m_1$ 条记录的正文，只需提供第 $q_1 = \lfloor n_1 / 32 \rfloor$ 号叶页中后 $32 - m_1$ 个新槽位在页内微型二叉树（Zone 3）中的聚合兄弟节点（最多 5 个 32B 哈希），以及该叶页在 $S_2$ 的 Main Tree 中的路径证明。
   * 提供 $S_1$ 时 Main Tree 最右侧未满内部路径在 $S_2$ 中新增兄弟子树的根哈希（每层最多 5 个 32B 哈希，共 $\le 4 \times 5 = 20$ 个哈希）。
   * 附上 $S_2$ 当前的 `(t_max_2, h_b_2)`。
2. **客户端轻量级验证（耗时 $< 10\ \mu\text{s}$，证明体积 $< 1\text{ KB}$）**：
   * 客户端利用本地保存的旧状态 $S_1$ 及证明中的少量兄弟哈希，一方面验证旧哈希节点确实能还原出 $\text{Root}_1$，另一方面将其与新增右侧兄弟子树哈希向上聚合，验证能否严格推导出新根 $\text{Root}_2$。
   * 验证通过即数学证明：**从 $n_1$ 到 $n_2$ 期间，所有已发布的 $n_1$ 条历史日志在内存组件及后续刷盘的 `Index File` 中未发生任何篡改、回滚或分叉**。

## 6. 核心复杂度与内存开销汇总

以单组件满载容量 $N_{\max} = 2^{20} = 1,048,576$ 条日志（$B = F = 32$，Main Tree 高度 $H = 4$）为例：

| 评估维度 | 数值与复杂度表现 | 核心设计支撑 |
| :--- | :--- | :--- |
| **小批次写入（Sub-32）哈希开销** | **0 次 Main Tree 内部页哈希**；仅更新 1 张 `Buffer Node` 页内树 + 1 次顶层三元组哈希 | 顶层 `[h_m \| t_max \| h_b]` 将 `Buffer Node` 短路挂载，隔离 96.8% 的主树更新 |
| **满 32 条 Commit Buffer 开销** | **0 次叶页重算**（$h_b$ 直接复用为新叶页 `node_hash`）；仅更新 Main 右脊柱 $\le 3$ 张内部页 | `Buffer Node` 与 `Main Leaf` 采用 100% 同构的 4096B 三区布局 |
| **组件内存总体积（104 万条）** | 精确为 $(32768 + 1024 + 32 + 1) \times 4\text{KB} = \mathbf{135.3\text{ MB}}$（平均每条记录 $135.3\text{ Bytes}$） | 键值分离（正文存于 `Value File`）+ 定长 64B 槽位零碎片 |
| **并发快照 COW 内存开销** | 每批次最多复制 **$\le 4$ 张页面（$\le 16\text{ KB}$）** | 占 97% 体积的已封存满叶页直写连续 `Level_Arena[0]`，永不修改 |
| **满载冻结刷盘开销（Flush）** | **0 次哈希计算、0 次内存大块搬移**，1 次 `writev()` 系统调用直写 `Index File` | $N_{\max}$ 为 32 整数倍保证冻结时 Buffer 为空，且层内页号内存/磁盘完全同构 |
| **单点 / 范围边界证明体积** | 热尾查询 **$< 256\text{ B}$**；Main Tree 查询每条边界路径仅 **$4 \times 5 \times 32\text{B} = 640\text{ B}$** | 页头 `t_max` 冷热分流 + 页内 Zone 3 微型完全二叉树压缩 |
| **跨快照一致性证明体积** | **$< 1\text{ KB}$**（$\mathcal{O}(\log_2 N)$ 个 32B 哈希，无需传输任何新增日志正文） | 基于右脊柱峰值复用的 `ProveConsistency` 协议，支持查询客户端兼任审计员 |
