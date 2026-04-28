package disktable

import (
	"VLStore/util"
	"encoding/binary"
	"fmt"
	"os"
	"slices"
	"strings"
)

const (
	// SUBTREE_LEAF_COUNT defines how many leaves are in a single subtree.
	// A perfect binary tree with 64 leaves has 127 total nodes.
	// 32 bytes metadata + 127 nodes * 32 bytes/hash = 32 + 4064 = 4096 bytes (one 4KB page).
	SUBTREE_LEAF_COUNT = 64
	// SUBTREE_NODE_COUNT is the total number of nodes in a full subtree.
	SUBTREE_NODE_COUNT = SUBTREE_LEAF_COUNT*2 - 1
	// MHT_FILE_METADATA_SIZE defines the size of the metadata stored at the beginning of the file.
	// 8 bytes for total leaves, 8 bytes reserved.
	MHT_FILE_METADATA_SIZE = 16 // 8 bytes for total leaves, 8 bytes for fanout
	HASH_SIZE              = 32
	// PAGE_METADATA_SIZE defines the size of metadata stored in each page
	PAGE_METADATA_SIZE = 32 // 32 bytes for page metadata
	// SUBTREE_MHT_COMPONENT_ID is a unique component ID for subtree MHT caching
	SUBTREE_MHT_COMPONENT_ID = -1 // Use negative ID to avoid conflicts with regular components
)

// PageMetadata stores metadata for each page
type PageMetadata struct {
	TotalHashes uint32   // Total number of hashes in this page (2*padded_leaves - 1)
	LeafHashes  uint32   // Number of leaf hashes after padding to a power of 2
	Level       uint32   // Tree level (0 = leaf level)
	Reserved    [20]byte // Reserved for future use
}

// SerializeMetadata converts PageMetadata to bytes
func (pm *PageMetadata) SerializeMetadata() []byte {
	buf := make([]byte, PAGE_METADATA_SIZE)
	binary.LittleEndian.PutUint32(buf[0:4], pm.TotalHashes)
	binary.LittleEndian.PutUint32(buf[4:8], pm.LeafHashes)
	binary.LittleEndian.PutUint32(buf[8:12], pm.Level)
	copy(buf[16:32], pm.Reserved[:])
	return buf
}

// DeserializeMetadata converts bytes to PageMetadata
func DeserializeMetadata(data []byte) *PageMetadata {
	if len(data) < PAGE_METADATA_SIZE {
		panic("insufficient data for metadata")
	}
	pm := &PageMetadata{}
	pm.TotalHashes = binary.LittleEndian.Uint32(data[0:4])
	pm.LeafHashes = binary.LittleEndian.Uint32(data[4:8])
	pm.Level = binary.LittleEndian.Uint32(data[8:12])
	copy(pm.Reserved[:], data[16:32])
	return pm
}

// computeParentHash is a fanout=2 specific hash computation.
func computeParentHash(left, right util.H256, hasher util.Hasher) util.H256 {
	data := append(left[:], right[:]...)
	return hasher.HashBytes(data)
}

// hashKeyValue creates a hash from a key-value pair
func hashKeyValue(kv util.KeyValue, hasher util.Hasher) util.H256 {
	// Combine key and value for hashing
	keyBytes := make([]byte, 8)
	binary.LittleEndian.PutUint64(keyBytes, uint64(kv.Key))
	data := append(keyBytes, kv.Value...)
	return hasher.HashBytes(data)
}

// padToNextPowerOfTwo pads the slice by copying the last element until reaching next power of 2
func padToNextPowerOfTwo(hashes []util.H256) []util.H256 {
	if len(hashes) == SUBTREE_LEAF_COUNT {
		return hashes
	}

	if len(hashes) == 0 {
		return hashes
	}

	nextPowerOf2 := 1
	for nextPowerOf2 < len(hashes) {
		nextPowerOf2 *= 2
	}

	// If already a power of 2, return as is
	if nextPowerOf2 == len(hashes) {
		return hashes
	}

	// Pad with the last hash
	lastHash := hashes[len(hashes)-1]
	paddedHashes := make([]util.H256, nextPowerOf2)
	copy(paddedHashes, hashes)
	for i := len(hashes); i < nextPowerOf2; i++ {
		paddedHashes[i] = lastHash
	}

	return paddedHashes
}

// buildSubtreeFromKeyValues takes a batch of key-value pairs, hashes them, and builds a complete subtree.
// It returns all nodes of the subtree and metadata about the subtree.
func buildSubtreeFromKeyValues(keyValues []util.KeyValue, hasher util.Hasher) ([]util.H256, uint32, util.H256) {
	if len(keyValues) > SUBTREE_LEAF_COUNT {
		panic(fmt.Sprintf("cannot build subtree with more than %d key-values", SUBTREE_LEAF_COUNT))
	}

	// Convert key-values to hashes
	leafHashes := make([]util.H256, len(keyValues))
	for i, kv := range keyValues {
		leafHashes[i] = hashKeyValue(kv, hasher)
	}

	nodes, paddedLeafCount, root := buildSubtreeFromHashes(leafHashes, hasher)
	return nodes, paddedLeafCount, root
}

// buildSubtreeFromHashes builds a subtree from existing hashes (for higher levels)
func buildSubtreeFromHashes(hashes []util.H256, hasher util.Hasher) ([]util.H256, uint32, util.H256) {
	if len(hashes) == 0 {
		return nil, 0, util.H256{}
	}

	// Pad to next power of 2 if needed
	paddedHashes := padToNextPowerOfTwo(hashes)

	// Build the complete binary tree
	nodes := buildBinaryTree(paddedHashes, hasher)

	paddedLeafCount := uint32(len(paddedHashes))
	rootHash := nodes[len(nodes)-1]

	return nodes, paddedLeafCount, rootHash
}

// buildBinaryTree constructs a complete binary tree from leaf hashes
func buildBinaryTree(leaves []util.H256, hasher util.Hasher) []util.H256 {
	if len(leaves) == 0 {
		return nil
	}

	// Total nodes in complete binary tree = 2*leaves - 1
	totalNodes := len(leaves)*2 - 1
	nodes := make([]util.H256, totalNodes)

	// Copy leaves to the beginning (level 0)
	copy(nodes, leaves)

	// Build tree bottom-up
	currentLevelStart := 0
	currentLevelSize := len(leaves)

	for currentLevelSize > 1 {
		nextLevelStart := currentLevelStart + currentLevelSize
		nextLevelSize := currentLevelSize / 2

		for i := 0; i < nextLevelSize; i++ {
			left := nodes[currentLevelStart+i*2]
			right := nodes[currentLevelStart+i*2+1]
			nodes[nextLevelStart+i] = computeParentHash(left, right, hasher)
		}

		currentLevelStart = nextLevelStart
		currentLevelSize = nextLevelSize
	}

	return nodes
}

// NewTreePageFromSubtree creates a page from subtree nodes and metadata
func NewTreePageFromSubtree(nodes []util.H256, metadata *PageMetadata) *Page {
	page := NewPage()

	// Write metadata to the first 32 bytes
	metadataBytes := metadata.SerializeMetadata()
	copy(page.Data[0:PAGE_METADATA_SIZE], metadataBytes)

	// Write hashes starting after metadata (up to 127 hashes = 4064 bytes)
	if len(nodes) > SUBTREE_NODE_COUNT {
		panic(fmt.Sprintf("too many hashes for page: %d", len(nodes)))
	}

	offset := PAGE_METADATA_SIZE
	for _, hash := range nodes {
		copy(page.Data[offset:offset+HASH_SIZE], hash[:])
		offset += HASH_SIZE
	}

	return page
}

// ExtractSubtreeFromTreePage extracts hashes and metadata from a tree page
func ExtractSubtreeFromTreePage(page *Page) ([]util.H256, *PageMetadata) {
	// Extract metadata from first 32 bytes
	metadataBytes := page.Data[0:PAGE_METADATA_SIZE]
	metadata := DeserializeMetadata(metadataBytes)

	// Extract hashes starting after metadata
	nodes := make([]util.H256, metadata.TotalHashes)
	offset := PAGE_METADATA_SIZE
	for i := uint32(0); i < metadata.TotalHashes; i++ {
		if offset+HASH_SIZE > PAGE_SIZE {
			break
		}
		copy(nodes[i][:], page.Data[offset:offset+HASH_SIZE])
		offset += HASH_SIZE
	}

	return nodes, metadata
}

// MHTPageWriter handles writing the subtree of MHT to a file.
type MHTPageWriter struct {
	File           *os.File
	NumStoredPages int // one page means one subtree
	hasher         util.Hasher
	totalLeaves    uint64
}

func NewMHTPageWriter(fileName string, hasher util.Hasher, totalLeaves uint64) (*MHTPageWriter, error) {
	file, err := os.OpenFile(fileName, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0666)
	if err != nil {
		return nil, err
	}

	// Reserve space for metadata at the beginning of the file.
	if _, err := file.WriteAt(make([]byte, MHT_FILE_METADATA_SIZE), 0); err != nil {
		file.Close()
		return nil, err
	}

	return &MHTPageWriter{
		File:           file,
		NumStoredPages: 0,
		hasher:         hasher,
		totalLeaves:    totalLeaves,
	}, nil
}

// Close writes the final metadata and closes the file.
func (w *MHTPageWriter) Close() error {
	if w.File == nil {
		return nil
	}

	// Write metadata (total leaves) at the beginning of the file.
	buf := make([]byte, MHT_FILE_METADATA_SIZE)
	binary.LittleEndian.PutUint64(buf[0:8], w.totalLeaves)
	if _, err := w.File.WriteAt(buf, 0); err != nil {
		w.File.Close() // Attempt to close even on error
		return err
	}

	err := w.File.Close()
	w.File = nil // Prevent double closing
	return err
}

// WriteSubtree creates a page from nodes and metadata, then writes it to file
func (w *MHTPageWriter) WriteSubtree(nodes []util.H256, paddedLeafCount uint32, realLeafCount uint32, level uint32) error {
	metadata := &PageMetadata{
		TotalHashes: uint32(len(nodes)),
		LeafHashes:  paddedLeafCount,
		Level:       level,
	}
	page := NewTreePageFromSubtree(nodes, metadata)
	_, err := w.writeSubtreePage(page, nodes)
	return err
}

// writeSubtreePage writes a page and returns the root hash
func (w *MHTPageWriter) writeSubtreePage(page *Page, nodes []util.H256) (util.H256, error) {
	offset := MHT_FILE_METADATA_SIZE + int64(w.NumStoredPages*PAGE_SIZE)
	_, err := w.File.WriteAt(page.Data[:], offset)
	if err != nil {
		return util.H256{}, err
	}
	w.NumStoredPages++

	// Return root hash (last node in the tree)
	if len(nodes) > 0 {
		return nodes[len(nodes)-1], nil
	}
	return util.H256{}, nil
}

// ConstructSubtreeMHTFromKeyValues builds MHT from key-value pairs with the new subtree layout.
func ConstructSubtreeMHTFromKeyValues(keyValues []util.KeyValue, fileName string, hasher util.Hasher) error {
	writer, err := NewMHTPageWriter(fileName, hasher, uint64(len(keyValues)))
	if err != nil {
		return err
	}
	defer writer.Close()

	// Level 0: Process key-value pairs in batches of 64
	var currentLevelRoots []util.H256
	level := uint32(0)

	for i := 0; i < len(keyValues); i += SUBTREE_LEAF_COUNT {
		end := i + SUBTREE_LEAF_COUNT
		if end > len(keyValues) {
			end = len(keyValues)
		}
		batch := keyValues[i:end]

		nodes, paddedLeafCount, root := buildSubtreeFromKeyValues(batch, hasher)
		err := writer.WriteSubtree(nodes, paddedLeafCount, uint32(len(batch)), level)
		if err != nil {
			return err
		}
		currentLevelRoots = append(currentLevelRoots, root)
	}

	// Higher levels: Build tree from roots of lower level
	level++
	for len(currentLevelRoots) > 1 {
		var nextLevelRoots []util.H256

		for i := 0; i < len(currentLevelRoots); i += SUBTREE_LEAF_COUNT {
			end := i + SUBTREE_LEAF_COUNT
			if end > len(currentLevelRoots) {
				end = len(currentLevelRoots)
			}
			batch := currentLevelRoots[i:end]

			nodes, paddedLeafCount, root := buildSubtreeFromHashes(batch, hasher)
			err := writer.WriteSubtree(nodes, paddedLeafCount, uint32(len(batch)), level)
			if err != nil {
				return err
			}
			nextLevelRoots = append(nextLevelRoots, root)
		}

		currentLevelRoots = nextLevelRoots
		level++
	}

	return nil
}

// PageRangeProof represents a proof for a range within a single page
type PageRangeProof struct {
	PageIndex       int        // Which page in this level
	StartInPage     int       // Start offset within the page [start, end)
	EndInPage       int      // End offset within the page
	PaddedLeafCount int        // Power-of-2 leaf count used for tree construction
	SiblingHashes   [][]util.H256 // Sibling hashes needed for proof (bottom-up order)
}

// LevelProof represents the proof for one level
type LevelProof struct {
	Level            int // Current level (0 = KV leaf level)
	NumLeavesLevel   int // Total leaves in this level
	SubtreeLeafCount int // Fixed to 64
	// Use one of the following:
	Combined *PageRangeProof // When left and right boundaries are in the same page
	Left     *PageRangeProof // Left boundary page
	Right    *PageRangeProof // Right boundary page
}

// SubtreeRangeProof represents the complete multi-level range proof for subtree MHT
type SubtreeRangeProof struct {
	TotalLeaves      int       // Original KV leaf count
	SubtreeLeafCount int       // Fixed to 64
	Fanout           int        // Fixed to 2
	Levels           []LevelProof // Bottom-up level proofs
}

// computePageWindow calculates which pages contain the range boundaries and their offsets
// Uses closed interval [rangeStart, rangeEnd]
func computePageWindow(rangeStart, rangeEnd int, subtreeLeafCount int) (leftPage, rightPage int, startInLeft, endInRight int) {
	leftPage = rangeStart / subtreeLeafCount
	rightPage = (rangeEnd - 1) / subtreeLeafCount
	startInLeft = rangeStart % subtreeLeafCount
	endInRight = rangeEnd % subtreeLeafCount
	if endInRight == 0 && rangeEnd > 0 {
		rightPage = (rangeEnd - 1) / subtreeLeafCount
		endInRight = subtreeLeafCount
	}
	return
}

// buildPageRangeProof generates a proof for a range within a single page
func buildPageRangeProof(pageNodes []util.H256, paddedLeafCount int, startInPage, endInPage int, pageIndex int) (*PageRangeProof, error) {
	if startInPage >= endInPage || endInPage > paddedLeafCount {
		return nil, fmt.Errorf("invalid range: [%d, %d) for page with %d leaves", startInPage, endInPage, paddedLeafCount)
	}

	// Extract sibling hashes needed for the range proof
	siblings := extractSiblingHashes(pageNodes, paddedLeafCount, startInPage, endInPage)

	return &PageRangeProof{
		PageIndex:       pageIndex,
		StartInPage:     startInPage,
		EndInPage:       endInPage,
		PaddedLeafCount: paddedLeafCount,
		SiblingHashes:   siblings,
	}, nil
}

// extractSiblingHashes get a merkle proof for the range [start, end] in a page(full binary subtree)
// It will expand to sibling boundaries then remove proving range
// Uses closed interval [start, end]
func extractSiblingHashes(nodes []util.H256, paddedLeafCount int, start, end int) [][]util.H256 {
	var siblings [][]util.H256
	if start >= end || paddedLeafCount == 0 {
		return siblings
	}

	totalNodeCount := paddedLeafCount * 2 - 1

	// Current level parameters
	curLevelSize := paddedLeafCount
	startIdx := 0 // Offset for current level in the nodes array
	levelL := start
	levelR := end

	for curLevelSize > 1 {
		// Compute the boundary of sibling groups (expand to complete sibling boundaries)
		// the leftmost and rightmost sibling nodes of the range
		proofPosL := levelL - levelL%2
		proofPosR := levelR - levelR%2 + 1

		// Clamp to actual level size
		if proofPosR >= curLevelSize {
			proofPosR = curLevelSize - 1
		}

		// Adjust positions by adding the start index of current level
		proofPosL = proofPosL + startIdx
		proofPosR = proofPosR + startIdx

		fmt.Printf("proofPosL: %d, proofPosR: %d\n", proofPosL, proofPosR)

		// Extract all hashes in the sibling boundary range
		if proofPosL < totalNodeCount && proofPosR < totalNodeCount {
			// Get all hashes in the boundary range (similar to proveNonLeaf's approach)
			v := make([]util.H256, proofPosR-proofPosL+1)
			for i := proofPosL; i <= proofPosR; i++ {
				v[i-proofPosL] = nodes[i]
			}

			// Remove the proving range from the boundary hashes (similar to proveNonLeaf)
			// Calculate relative positions within the boundary
			removeStart := levelL - (proofPosL - startIdx)
			removeEnd := levelR - (proofPosL - startIdx)

			fmt.Printf("removeStart: %d, removeEnd: %d\n", removeStart, removeEnd)
			

			// Use slices.Delete to remove the proving range, keeping only sibling hashes
			if removeStart < len(v) && removeEnd <= len(v) && removeStart <= removeEnd {
				v = slices.Delete(v, removeStart, removeEnd + 1)
				if len(v) > 0 {
					siblings = append(siblings, v)
				}
			}
		}

		// Move to parent level
		levelL /= 2
		levelR /= 2
		startIdx += curLevelSize
		curLevelSize /= 2 
	}

	return siblings
}

// readPageFromFile reads a specific page from the MHT file
func readPageFromFile(file *os.File, pageIndex int) (*Page, error) {
	offset := MHT_FILE_METADATA_SIZE + int64(pageIndex*PAGE_SIZE)
	page := NewPage()
	_, err := file.ReadAt(page.Data[:], offset)
	if err != nil {
		return nil, err
	}
	return page, nil
}

// computePageRootFromFullLeaves computes the root hash of a page from its full leaves
func computePageRootFromFullLeaves(pageLeaves []util.H256, hasher util.Hasher) (util.H256, int, error) {
	if len(pageLeaves) == 0 {
		return util.H256{}, 0, fmt.Errorf("empty page leaves")
	}

	paddedLeaves := padToNextPowerOfTwo(pageLeaves)
	nodes := buildBinaryTree(paddedLeaves, hasher)

	if len(nodes) == 0 {
		return util.H256{}, 0, fmt.Errorf("failed to build tree")
	}

	root := nodes[len(nodes)-1]
	return root, len(paddedLeaves), nil
}



// generateLevelProof generates proof for a single level
func generateLevelProof(file *os.File, pageOffset, pagesInLevel, rangeStart, rangeEnd, numLeavesLevel int, level int) (*LevelProof, int, int, error) {
	leftPage, rightPage, startInLeft, endInRight := computePageWindow(rangeStart, rangeEnd, SUBTREE_LEAF_COUNT)

	levelProof := &LevelProof{
		Level:            level,
		NumLeavesLevel:   numLeavesLevel,
		SubtreeLeafCount: SUBTREE_LEAF_COUNT,
	}

	if leftPage == rightPage {
		// Same page - generate combined proof
		page, err := readPageFromFile(file, pageOffset+leftPage)
		if err != nil {
			return nil, 0, 0, err
		}

		nodes, metadata := ExtractSubtreeFromTreePage(page)
		pageProof, err := buildPageRangeProof(nodes, int(metadata.LeafHashes), startInLeft, endInRight, leftPage)
		if err != nil {
			return nil, 0, 0, err
		}

		levelProof.Combined = pageProof

		// For next level, the range becomes a single "leaf" (the page root)
		newRangeStart := leftPage
		newRangeEnd := leftPage + 1

		return levelProof, newRangeStart, newRangeEnd, nil
	} else {
		// Different pages - generate separate proofs for left and right boundaries

		// Left boundary page
		leftPageData, err := readPageFromFile(file, pageOffset+leftPage)
		if err != nil {
			return nil, 0, 0, err
		}
		leftNodes, leftMetadata := ExtractSubtreeFromTreePage(leftPageData)
		leftProof, err := buildPageRangeProof(leftNodes, int(leftMetadata.LeafHashes), startInLeft, SUBTREE_LEAF_COUNT, leftPage)
		if err != nil {
			return nil, 0, 0, err
		}

		// Right boundary page
		rightPageData, err := readPageFromFile(file, pageOffset+rightPage)
		if err != nil {
			return nil, 0, 0, err
		}
		rightNodes, rightMetadata := ExtractSubtreeFromTreePage(rightPageData)
		rightProof, err := buildPageRangeProof(rightNodes, int(rightMetadata.LeafHashes), 0, endInRight, rightPage)
		if err != nil {
			return nil, 0, 0, err
		}

		levelProof.Left = leftProof
		levelProof.Right = rightProof

		// For next level, the range spans from leftPage to rightPage+1
		newRangeStart := leftPage
		newRangeEnd := rightPage + 1

		return levelProof, newRangeStart, newRangeEnd, nil
	}
}

// GenerateSubtreeRangeProofFromFile is the main entry point for generating range proofs
// Uses closed interval [rangeStart, rangeEnd] (both inclusive)
func GenerateRangeProof(fileName string, rangeStart, rangeEnd int) (*SubtreeRangeProof, error) {
	file, err := os.Open(fileName)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	// Read total leaves from file metadata
	metadataBuf := make([]byte, MHT_FILE_METADATA_SIZE)
	_, err = file.ReadAt(metadataBuf, 0)
	if err != nil {
		return nil, err
	}
	totalLeaves := int(binary.LittleEndian.Uint64(metadataBuf[0:8]))	

	// Validate closed interval [rangeStart, rangeEnd]
	if rangeStart > rangeEnd || rangeEnd >= totalLeaves {
		return nil, fmt.Errorf("invalid closed range: [%d, %d] for total leaves %d", rangeStart, rangeEnd, totalLeaves)
	}

	proof := &SubtreeRangeProof{
		TotalLeaves:      totalLeaves,
		SubtreeLeafCount: SUBTREE_LEAF_COUNT,
		Fanout:           2,
		Levels:           []LevelProof{},
	}

	curRangeStart := rangeStart
	curRangeEnd := rangeEnd
	curLevelLeaveCnt := totalLeaves
	curLevel := 0
	curLevelStartPageOffset := 0 // Track cumulative page offset for reading

	for curLevelLeaveCnt > 1 {
		// Genrate current level proof
		pageNumInLevel := (curLevelLeaveCnt + int(SUBTREE_LEAF_COUNT) - 1) / int(SUBTREE_LEAF_COUNT)

		levelProof, newRangeStart, newRangeEnd, err := generateLevelProof(
			file, curLevelStartPageOffset, pageNumInLevel, curRangeStart, curRangeEnd,
			curLevelLeaveCnt, curLevel)
		if err != nil {
			return nil, err
		}

		proof.Levels = append(proof.Levels, *levelProof)

		// Move to next level
		curLevelStartPageOffset += pageNumInLevel
		curRangeStart = newRangeStart
		curRangeEnd = newRangeEnd
		curLevelLeaveCnt = pageNumInLevel
		curLevel++
	}

	return proof, nil
}







































































// SerializeSubtreeRangeProof converts SubtreeRangeProof to bytes for storage/transmission
func (proof *SubtreeRangeProof) SerializeSubtreeRangeProof() []byte {
	// Simple binary encoding - can be optimized later
	var buf []byte

	// Header: total leaves, subtree leaf count, fanout, num levels
	header := make([]byte, 16)
	binary.LittleEndian.PutUint64(header[0:8], uint64(proof.TotalLeaves))
	binary.LittleEndian.PutUint32(header[8:12], uint32(proof.SubtreeLeafCount))
	header[12] = uint8(proof.Fanout)
	header[13] = uint8(len(proof.Levels))
	buf = append(buf, header...)

	// Serialize each level
	for _, level := range proof.Levels {
		levelData := serializeLevelProof(&level)
		buf = append(buf, levelData...)
	}

	return buf
}

// serializeLevelProof serializes a single level proof
func serializeLevelProof(level *LevelProof) []byte {
	var buf []byte

	// Level header: level, num leaves, flags
	header := make([]byte, 16)
	binary.LittleEndian.PutUint32(header[0:4], uint32(level.Level))
	binary.LittleEndian.PutUint64(header[4:12], uint64(level.NumLeavesLevel))
	binary.LittleEndian.PutUint32(header[12:16], uint32(level.SubtreeLeafCount))

	// Flags: combined=1, left=2, right=4
	flags := uint8(0)
	if level.Combined != nil {
		flags |= 1
	}
	if level.Left != nil {
		flags |= 2
	}
	if level.Right != nil {
		flags |= 4
	}

	buf = append(buf, header...)
	buf = append(buf, flags)

	// Serialize page proofs
	if level.Combined != nil {
		pageData := serializePageRangeProof(level.Combined)
		buf = append(buf, pageData...)
	}
	if level.Left != nil {
		pageData := serializePageRangeProof(level.Left)
		buf = append(buf, pageData...)
	}
	if level.Right != nil {
		pageData := serializePageRangeProof(level.Right)
		buf = append(buf, pageData...)
	}

	return buf
}

// serializePageRangeProof serializes a page range proof
func serializePageRangeProof(proof *PageRangeProof) []byte {
	var buf []byte

	// Page proof header
	header := make([]byte, 24)
	binary.LittleEndian.PutUint64(header[0:8], uint64(proof.PageIndex))
	binary.LittleEndian.PutUint32(header[8:12], uint32(proof.StartInPage))
	binary.LittleEndian.PutUint32(header[12:16], uint32(proof.EndInPage))
	binary.LittleEndian.PutUint32(header[16:20], uint32(proof.PaddedLeafCount))
	binary.LittleEndian.PutUint32(header[20:24], uint32(len(proof.SiblingHashes))) // TODO: check if this is correct			

	buf = append(buf, header...)

	// Sibling hashes
	for _, sibling := range proof.SiblingHashes {
		for _, hash := range sibling {
			buf = append(buf, hash[:]...)
		}
	}

	return buf
}

// String provides a human-readable representation of the proof
func (proof *SubtreeRangeProof) String() string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("SubtreeRangeProof{\n"))
	sb.WriteString(fmt.Sprintf("  TotalLeaves: %d\n", proof.TotalLeaves))
	sb.WriteString(fmt.Sprintf("  SubtreeLeafCount: %d\n", proof.SubtreeLeafCount))
	sb.WriteString(fmt.Sprintf("  Fanout: %d\n", proof.Fanout))
	sb.WriteString(fmt.Sprintf("  Levels: %d\n", len(proof.Levels)))

	for i, level := range proof.Levels {
		sb.WriteString(fmt.Sprintf("  Level %d: {\n", i))
		sb.WriteString(fmt.Sprintf("    Level: %d\n", level.Level))
		sb.WriteString(fmt.Sprintf("    NumLeavesLevel: %d\n", level.NumLeavesLevel))

		if level.Combined != nil {
			sb.WriteString(fmt.Sprintf("    Combined: Page %d [%d, %d) with %d siblings\n",
				level.Combined.PageIndex, level.Combined.StartInPage, level.Combined.EndInPage, len(level.Combined.SiblingHashes)))
		}
		if level.Left != nil {
			sb.WriteString(fmt.Sprintf("    Left: Page %d [%d, %d) with %d siblings\n",
				level.Left.PageIndex, level.Left.StartInPage, level.Left.EndInPage, len(level.Left.SiblingHashes)))
		}
		if level.Right != nil {
			sb.WriteString(fmt.Sprintf("    Right: Page %d [%d, %d) with %d siblings\n",
				level.Right.PageIndex, level.Right.StartInPage, level.Right.EndInPage, len(level.Right.SiblingHashes)))
		}
		sb.WriteString("  }\n")
	}
	sb.WriteString("}")
	return sb.String()
}
