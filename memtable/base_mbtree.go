package memtable

import (
	"VLStore/util"
	"bytes"
	"fmt"
	"sort"
)

// MemTableInterface 定义内存表的通用接口
type MemTableInterface interface {
	GetComponentID() int
	GetHash() util.H256
	KeyNum() int
	LoadAllKeyValues() []util.KeyValue
	Search(key util.Key) (util.Value, bool)
	RangeSearch(startKey, endKey util.Key) []util.KeyValue
	Insert(key util.Key, value util.Value)
	GenerateRangeProof(startKey, endKey util.Key) ([]util.KeyValue, RangeProof)
	PrintTree() string
}

// BaseMBTree 标准的Merkle B+树实现，作为baseline
type BaseMBTree struct {
	componentID int
	root        node
	keyNum      int
	fanout      int
	hasher      util.Hasher
}

func (t *BaseMBTree) GetComponentID() int {
	return t.componentID
}

func (t *BaseMBTree) GetHash() util.H256 {
	if t.root == nil {
		return util.H256{}
	}
	return t.root.GetHash()
}

func (t *BaseMBTree) KeyNum() int {
	return t.keyNum
}

// NewBaseBPlusTree 创建新的标准B+树
func NewBaseBPlusTree(componentID int, fanout int) *BaseMBTree {
	return &BaseMBTree{
		componentID: componentID,
		root:        nil,
		keyNum:      0,
		fanout:      fanout,
		hasher:      util.NewHasher(util.BLAKE3),
	}
}

// LoadAllKeyValues 获取树中叶子节点所有键值对
func (t *BaseMBTree) LoadAllKeyValues() []util.KeyValue {
	result := make([]util.KeyValue, 0)

	if t.root == nil {
		return result
	}

	// 找到最左边的叶子节点
	current := t.root
	for !current.IsLeaf() {
		current = current.(*internalNode).Children[0]
	}

	// 遍历叶子节点
	for current != nil {
		currentLeaf := current.(*leafNode)
		if currentLeaf == nil {
			break
		}
		result = append(result, currentLeaf.KeyValues...)
		current = currentLeaf.Next
	}

	return result
}

// Search 单点查询，返回指定键的值
func (t *BaseMBTree) Search(key util.Key) (util.Value, bool) {
	if t.root == nil {
		return nil, false
	}

	current := t.root
	for {
		if current.IsLeaf() {
			leaf := current.(*leafNode)

			// 在叶子节点中搜索
			for _, kv := range leaf.KeyValues {
				if kv.Key == key {
					return kv.Value, true
				}
			}
			return nil, false
		} else {
			internal := current.(*internalNode)

			// 在内部节点中找到正确的子节点
			childIndex := 0
			for i := 0; i < len(internal.Keys); i++ {
				if key >= internal.Keys[i] {
					childIndex = i + 1
				} else {
					break
				}
			}

			if childIndex >= len(internal.Children) {
				return nil, false
			}

			current = internal.Children[childIndex]
		}
	}
}

// RangeSearch 范围查询，返回指定范围内的所有键值对
func (t *BaseMBTree) RangeSearch(startKey, endKey util.Key) []util.KeyValue {
	result := make([]util.KeyValue, 0)

	if t.root == nil {
		return result
	}

	// 找到第一个包含startKey的叶子节点
	current := t.root
	for !current.IsLeaf() {
		internal := current.(*internalNode)

		childIndex := 0
		for i := 0; i < len(internal.Keys); i++ {
			if startKey >= internal.Keys[i] {
				childIndex = i + 1
			} else {
				break
			}
		}

		if childIndex >= len(internal.Children) {
			childIndex = len(internal.Children) - 1
		}

		current = internal.Children[childIndex]
	}

	// 从找到的叶子节点开始遍历
	leaf := current.(*leafNode)
	for leaf != nil {
		for _, kv := range leaf.KeyValues {
			if kv.Key >= startKey && kv.Key <= endKey {
				result = append(result, kv)
			}
			if kv.Key > endKey {
				return result
			}
		}
		leaf = leaf.Next
	}

	return result
}

// Insert 插入键值对，采用标准B+树插入逻辑
func (t *BaseMBTree) Insert(key util.Key, value util.Value) {
	t.keyNum++

	// 如果树为空，创建根节点
	if t.root == nil {
		leaf := t.createBaseLeafNode()
		leaf.KeyValues = append(leaf.KeyValues, util.KeyValue{Key: key, Value: value})
		sort.Slice(leaf.KeyValues, func(i, j int) bool {
			return leaf.KeyValues[i].Key < leaf.KeyValues[j].Key
		})
		leaf.ComputeHash(t.hasher)
		t.root = leaf
		return
	}

	// 找到应该插入的叶子节点
	leaf := t.findLeafForInsert(key)

	// 在叶子节点中插入键值对
	leaf.KeyValues = append(leaf.KeyValues, util.KeyValue{Key: key, Value: value})
	sort.Slice(leaf.KeyValues, func(i, j int) bool {
		return leaf.KeyValues[i].Key < leaf.KeyValues[j].Key
	})
	leaf.ComputeHash(t.hasher)

	// 检查是否需要分裂
	if len(leaf.KeyValues) > t.fanout {
		t.splitLeaf(leaf)
	}
}

// findLeafForInsert 找到应该插入key的叶子节点
func (t *BaseMBTree) findLeafForInsert(key util.Key) *leafNode {
	current := t.root

	for !current.IsLeaf() {
		internal := current.(*internalNode)

		childIndex := 0
		for i := 0; i < len(internal.Keys); i++ {
			if key >= internal.Keys[i] {
				childIndex = i + 1
			} else {
				break
			}
		}

		if childIndex >= len(internal.Children) {
			childIndex = len(internal.Children) - 1
		}

		current = internal.Children[childIndex]
	}

	return current.(*leafNode)
}

// splitLeaf 分裂叶子节点
func (t *BaseMBTree) splitLeaf(leaf *leafNode) {
	mid := len(leaf.KeyValues) / 2

	// 创建新的右叶子节点
	rightLeaf := t.createBaseLeafNode()
	rightLeaf.KeyValues = append(rightLeaf.KeyValues, leaf.KeyValues[mid:]...)
	rightLeaf.Next = leaf.Next
	rightLeaf.ComputeHash(t.hasher)

	// 更新原叶子节点
	leaf.KeyValues = leaf.KeyValues[:mid]
	leaf.Next = rightLeaf
	leaf.ComputeHash(t.hasher)

	// 手动更新父节点的ChildHashes（叶子节点的ComputeHash不会自动更新父节点）
	if leaf.Parent != nil {
		for i, child := range leaf.Parent.Children {
			if child == leaf {
				leaf.Parent.ChildHashes[i] = leaf.Hash
				break
			}
		}
	}

	// 获取提升的键
	promoteKey := rightLeaf.KeyValues[0].Key

	// 如果叶子节点是根节点，创建新的根
	if leaf.Parent == nil {
		newRoot := t.createBaseInternalNode()
		newRoot.Keys = append(newRoot.Keys, promoteKey)
		newRoot.Children = append(newRoot.Children, leaf, rightLeaf)
		newRoot.ChildHashes = append(newRoot.ChildHashes, leaf.Hash, rightLeaf.Hash)

		leaf.Parent = newRoot
		rightLeaf.Parent = newRoot
		newRoot.ComputeHash(t.hasher)
		t.root = newRoot
		return
	}

	// 将新键插入到父节点
	parent := leaf.Parent
	rightLeaf.Parent = parent
	t.insertIntoInternal(parent, promoteKey, rightLeaf)
}

// insertIntoInternal 将键和子节点插入到内部节点
func (t *BaseMBTree) insertIntoInternal(internal *internalNode, key util.Key, newChild node) {
	// 找到插入位置
	insertIndex := 0
	for i := 0; i < len(internal.Keys); i++ {
		if key < internal.Keys[i] {
			break
		}
		insertIndex++
	}

	// 插入键
	internal.Keys = append(internal.Keys, util.Key(0))
	copy(internal.Keys[insertIndex+1:], internal.Keys[insertIndex:])
	internal.Keys[insertIndex] = key

	// 插入子节点
	internal.Children = append(internal.Children, nil)
	copy(internal.Children[insertIndex+2:], internal.Children[insertIndex+1:])
	internal.Children[insertIndex+1] = newChild

	// 插入子节点哈希
	internal.ChildHashes = append(internal.ChildHashes, util.H256{})
	copy(internal.ChildHashes[insertIndex+2:], internal.ChildHashes[insertIndex+1:])
	internal.ChildHashes[insertIndex+1] = newChild.GetHash()

	// 更新子节点的父指针和ParentId
	if newChild.IsLeaf() {
		newChild.(*leafNode).Parent = internal
	} else {
		childInternal := newChild.(*internalNode)
		childInternal.Parent = internal
		childInternal.ParentId = insertIndex + 1
	}

	// 更新insertIndex+1之后所有子节点的ParentId
	for i := insertIndex + 2; i < len(internal.Children); i++ {
		if !internal.Children[i].IsLeaf() {
			internal.Children[i].(*internalNode).ParentId = i
		}
	}

	internal.ComputeHash(t.hasher)

	// 检查是否需要分裂内部节点
	if len(internal.Keys) > t.fanout {
		t.splitInternal(internal)
	}
}

// splitInternal 分裂内部节点
func (t *BaseMBTree) splitInternal(internal *internalNode) {
	mid := len(internal.Keys) / 2
	promoteKey := internal.Keys[mid]

	// 创建新的右内部节点
	rightInternal := t.createBaseInternalNode()
	rightInternal.Keys = append(rightInternal.Keys, internal.Keys[mid+1:]...)
	rightInternal.Children = append(rightInternal.Children, internal.Children[mid+1:]...)
	rightInternal.ChildHashes = append(rightInternal.ChildHashes, internal.ChildHashes[mid+1:]...)

	// 更新子节点的父指针
	for i, child := range rightInternal.Children {
		if child.IsLeaf() {
			child.(*leafNode).Parent = rightInternal
		} else {
			child.(*internalNode).Parent = rightInternal
			child.(*internalNode).ParentId = i
		}
	}
	rightInternal.ComputeHash(t.hasher)

	// 更新原内部节点
	internal.Keys = internal.Keys[:mid]
	internal.Children = internal.Children[:mid+1]
	internal.ChildHashes = internal.ChildHashes[:mid+1]
	internal.ComputeHash(t.hasher)

	// 如果内部节点是根节点，创建新的根
	if internal.Parent == nil {
		newRoot := t.createBaseInternalNode()
		newRoot.Keys = append(newRoot.Keys, promoteKey)
		newRoot.Children = append(newRoot.Children, internal, rightInternal)
		newRoot.ChildHashes = append(newRoot.ChildHashes, internal.Hash, rightInternal.Hash)

		internal.Parent = newRoot
		internal.ParentId = 0
		rightInternal.Parent = newRoot
		rightInternal.ParentId = 1
		newRoot.ComputeHash(t.hasher)
		t.root = newRoot
		return
	}

	// 将新键插入到父节点
	parent := internal.Parent
	rightInternal.Parent = parent
	t.insertIntoInternal(parent, promoteKey, rightInternal)
}

func (t *BaseMBTree) createBaseLeafNode() *leafNode {
	leaf := &leafNode{
		Parent:    nil,
		KeyValues: make([]util.KeyValue, 0),
		Next:      nil,
	}
	leaf.ComputeHash(t.hasher)
	return leaf
}

func (t *BaseMBTree) createBaseInternalNode() *internalNode {
	internal := &internalNode{
		Parent:      nil,
		Keys:        make([]util.Key, 0),
		Children:    make([]node, 0),
		ChildHashes: make([]util.H256, 0),
	}
	internal.ComputeHash(t.hasher)
	return internal
}

// PrintTree 打印整个树的结构
func (t *BaseMBTree) PrintTree() string {
	if t.root == nil {
		return "空树"
	}

	var buffer bytes.Buffer
	height := t.calculateHeight(t.root)
	nodeCount := t.countNodes(t.root)

	buffer.WriteString(fmt.Sprintf("标准B+树 (阶数=%d, 键数=%d, 树高=%d, 节点总数=%d)\n",
		t.fanout, t.keyNum, height, nodeCount))
	buffer.WriteString("----------------------------------------\n")

	return buffer.String()
}

func (t *BaseMBTree) calculateHeight(n node) int {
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

	return 1 + t.calculateHeight(internal.Children[0])
}

func (t *BaseMBTree) countNodes(n node) int {
	if n == nil {
		return 0
	}

	if n.IsLeaf() {
		return 1
	}

	internal := n.(*internalNode)
	count := 1

	for _, child := range internal.Children {
		count += t.countNodes(child)
	}

	return count
}

// GenerateRangeProof 生成范围查询证明
func (t *BaseMBTree) GenerateRangeProof(startKey, endKey util.Key) ([]util.KeyValue, RangeProof) {
	proof := RangeProof{
		Levels: make([][]level, 0),
	}
	results := make([]util.KeyValue, 0)

	if t.root == nil {
		return results, proof
	}

	queue := make([]node, 0)
	queue = append(queue, t.root)

	prevCount := 1
	curCount := 0
	curLevelProof := make([]level, 0)

	for len(queue) > 0 {
		curNode := queue[0]
		queue = queue[1:]
		prevCount--

		if !curNode.IsLeaf() {
			internal := curNode.(*internalNode)
			startIdx, endIdx := internal.SearchProveIdxRange(startKey, endKey)
			curCount += endIdx - startIdx + 1

			curLevelProof = append(curLevelProof, level{
				StartIdx: startIdx,
				EndIdx:   endIdx,
				Node:     curNode,
			})

			for i := startIdx; i <= endIdx; i++ {
				queue = append(queue, internal.Children[i])
			}
		} else {
			leaf := curNode.(*leafNode)
			startIdx, endIdx := leaf.SearchProveIdxRange(startKey, endKey)
			curCount += endIdx - startIdx + 1

			curLevelProof = append(curLevelProof, level{
				StartIdx: startIdx,
				EndIdx:   endIdx,
				Node:     curNode,
			})

			for i := startIdx; i <= endIdx; i++ {
				results = append(results, leaf.KeyValues[i])
			}
		}

		if prevCount == 0 {
			prevCount = curCount
			curCount = 0
			proof.Levels = append(proof.Levels, curLevelProof)
			curLevelProof = make([]level, 0)
		}
	}

	return results, proof
}

// ReconstructBaseMBTreeRangeProof 重构标准B+树的范围证明
// 由于使用相同的节点结构，可以直接调用已有的ReconstructRangeProof函数
func ReconstructBaseMBTreeRangeProof(startKey, endKey util.Key, results []util.KeyValue, proof RangeProof) util.H256 {
	return ReconstructRangeProof(startKey, endKey, results, proof)
}
