package memtable

import (
	"VLStore/util"
	"fmt"
	"testing"
	"time"
)

// 测试不同fanout对优化B+树顺序插入性能的影响
func TestOptimizedBTreeFanoutPerformance(t *testing.T) {
	const numInserts = 100000
	fanouts := []int{2, 4, 8, 16, 32, 64, 128}

	t.Logf("优化B+树(MBTree)顺序插入性能测试 - %d条记录", numInserts)
	t.Logf("%-8s %-12s %-15s %-12s %-8s", "Fanout", "耗时(ms)", "吞吐量(ops/s)", "每次操作", "树高")
	t.Log("----------------------------------------------------------------")

	for _, fanout := range fanouts {
		tree := NewBPlusTree(0, fanout)

		// 先写入100000条数据
		baseNum := 100000
		for i := 0; i < baseNum; i++ {
			tree.Insert(util.Key(i), util.Value(fmt.Sprintf("v%d", i)))
		}
		

		start := time.Now()
		for i := baseNum; i < baseNum + numInserts; i++ {
			tree.Insert(util.Key(i), util.Value(fmt.Sprintf("v%d", i)))
		}
		elapsed := time.Since(start)


		opsPerSec := float64(numInserts) / elapsed.Seconds()
		avgOpTime := elapsed / time.Duration(numInserts)
		height := calculateMBTreeHeight(tree.root)

		t.Logf("%-8d %-12d %-15.0f %-12v %-8d",
			fanout,
			elapsed.Milliseconds(),
			opsPerSec,
			avgOpTime,
			height)
	}
}

// 测试不同fanout对标准B+树顺序插入性能的影响
func TestBaseBTreeFanoutPerformance(t *testing.T) {
	const numInserts = 100000
	fanouts := []int{2, 4, 8, 16, 32, 64, 128}

	t.Logf("标准B+树(BaseMBTree)顺序插入性能测试 - %d条记录", numInserts)
	t.Logf("%-8s %-12s %-15s %-12s %-8s", "Fanout", "耗时(ms)", "吞吐量(ops/s)", "每次操作", "树高")
	t.Log("----------------------------------------------------------------")

	for _, fanout := range fanouts {
		tree := NewBaseBPlusTree(0, fanout)
		
		baseNum := 100000
		// 先写入100000条数据
		for i := 0; i < baseNum; i++ {
			tree.Insert(util.Key(i), util.Value(fmt.Sprintf("v%d", i)))
		}
		

		start := time.Now()
		for i := baseNum; i < baseNum + numInserts; i++ {
			tree.Insert(util.Key(i), util.Value(fmt.Sprintf("v%d", i)))
		}
		elapsed := time.Since(start)

		opsPerSec := float64(numInserts) / elapsed.Seconds()
		avgOpTime := elapsed / time.Duration(numInserts)
		height := calculateBaseMBTreeHeight(tree.root)

		t.Logf("%-8d %-12d %-15.0f %-12v %-8d",
			fanout,
			elapsed.Milliseconds(),
			opsPerSec,
			avgOpTime,
			height)
	}
}

// 对比两种B+树在最优fanout下的性能
func TestOptimalFanoutComparison(t *testing.T) {
	const numInserts = 500000

	// 基于分析的最优fanout
	optimizedFanout := 32 // 优化B+树推荐
	baseFanout := 8       // 标准B+树推荐

	t.Logf("最优fanout性能对比测试 - %d条记录", numInserts)

	// 测试优化B+树
	optimizedTree := NewBPlusTree(0, optimizedFanout)
	start := time.Now()
	for i := 0; i < numInserts; i++ {
		optimizedTree.Insert(util.Key(i), util.Value(fmt.Sprintf("v%d", i)))
	}
	optimizedElapsed := time.Since(start)

	// 强制提交临时节点
	if optimizedTree.tmp != nil && len(optimizedTree.tmp.KeyValues) > 0 {
		optimizedTree.commitTmpNode()
	}
	optimizedHeight := calculateMBTreeHeight(optimizedTree.root)

	// 测试标准B+树
	baseTree := NewBaseBPlusTree(0, baseFanout)
	start = time.Now()
	for i := 0; i < numInserts; i++ {
		baseTree.Insert(util.Key(i), util.Value(fmt.Sprintf("v%d", i)))
	}
	baseElapsed := time.Since(start)
	baseHeight := calculateBaseMBTreeHeight(baseTree.root)

	// 输出对比结果
	t.Logf("\n对比结果:")
	t.Logf("优化B+树 (fanout=%d): 耗时=%v, 吞吐量=%.0f ops/s, 树高=%d",
		optimizedFanout,
		optimizedElapsed.Round(time.Millisecond),
		float64(numInserts)/optimizedElapsed.Seconds(),
		optimizedHeight)

	t.Logf("标准B+树 (fanout=%d): 耗时=%v, 吞吐量=%.0f ops/s, 树高=%d",
		baseFanout,
		baseElapsed.Round(time.Millisecond),
		float64(numInserts)/baseElapsed.Seconds(),
		baseHeight)

	speedup := float64(baseElapsed) / float64(optimizedElapsed)
	t.Logf("性能提升: %.2fx", speedup)

	// 验证正确性
	sampleSize := 1000
	for i := 0; i < sampleSize; i++ {
		key := util.Key(i * (numInserts / sampleSize))

		optimizedVal, optimizedOk := optimizedTree.Search(key)
		baseVal, baseOk := baseTree.Search(key)

		if optimizedOk != baseOk {
			t.Errorf("搜索结果不一致: 键%d", key)
		}

		if optimizedOk && string(optimizedVal) != string(baseVal) {
			t.Errorf("值不一致: 键%d", key)
		}
	}
	t.Log("正确性验证通过")
}

// 测试内存使用情况
func TestMemoryUsageComparison(t *testing.T) {
	const numInserts = 100000
	fanouts := []int{4, 16, 64, 256}

	t.Logf("内存使用对比测试 - %d条记录", numInserts)
	t.Logf("%-8s %-15s %-15s %-12s", "Fanout", "优化B+树节点数", "标准B+树节点数", "节点数比率")
	t.Log("----------------------------------------------------------")

	for _, fanout := range fanouts {
		// 测试优化B+树
		optimizedTree := NewBPlusTree(0, fanout)
		for i := 0; i < numInserts; i++ {
			optimizedTree.Insert(util.Key(i), util.Value(fmt.Sprintf("v%d", i)))
		}
		if optimizedTree.tmp != nil && len(optimizedTree.tmp.KeyValues) > 0 {
			optimizedTree.commitTmpNode()
		}
		optimizedNodes := countMBTreeNodes(optimizedTree.root)

		// 测试标准B+树
		baseTree := NewBaseBPlusTree(0, fanout)
		for i := 0; i < numInserts; i++ {
			baseTree.Insert(util.Key(i), util.Value(fmt.Sprintf("v%d", i)))
		}
		baseNodes := countBaseMBTreeNodes(baseTree.root)

		ratio := float64(baseNodes) / float64(optimizedNodes)
		t.Logf("%-8d %-15d %-15d %-12.2f", fanout, optimizedNodes, baseNodes, ratio)
	}
}

// 辅助函数：计算MBTree高度
func calculateMBTreeHeight(n node) int {
	if n == nil {
		return 0
	}
	if n.IsLeaf() {
		return 1
	}
	internal := n.(*internalNode)
	if len(internal.Children) == 0 {
		return 1
	}
	return 1 + calculateMBTreeHeight(internal.Children[0])
}

// 辅助函数：计算BaseMBTree高度
func calculateBaseMBTreeHeight(n node) int {
	if n == nil {
		return 0
	}
	if n.IsLeaf() {
		return 1
	}
	internal := n.(*internalNode)
	if len(internal.Children) == 0 {
		return 1
	}
	return 1 + calculateBaseMBTreeHeight(internal.Children[0])
}

// 辅助函数：计算MBTree节点数
func countMBTreeNodes(n node) int {
	if n == nil {
		return 0
	}
	if n.IsLeaf() {
		return 1
	}
	internal := n.(*internalNode)
	count := 1
	for _, child := range internal.Children {
		count += countMBTreeNodes(child)
	}
	return count
}

// 辅助函数：计算BaseMBTree节点数
func countBaseMBTreeNodes(n node) int {
	if n == nil {
		return 0
	}
	if n.IsLeaf() {
		return 1
	}
	internal := n.(*internalNode)
	count := 1
	for _, child := range internal.Children {
		count += countBaseMBTreeNodes(child)
	}
	return count
}
