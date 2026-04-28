package disktable

import (
	"VLStore/util"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestSubtreeRangeProofGeneration(t *testing.T) {
	// Initialize hasher
	hasher := util.NewHasher(util.SHA256)

	// Create test data: 200 key-value pairs
	var keyValues []util.KeyValue
	for i := 0; i < 200; i++ {
		kv := util.KeyValue{
			Key:   util.Key(i),
			Value: []byte(fmt.Sprintf("value_%d", i)),
		}
		keyValues = append(keyValues, kv)
	}

	t.Logf("Creating subtree MHT with %d key-value pairs...", len(keyValues))

	// Create MHT file
	filename := "test_subtree_mht.dat"
	err := ConstructSubtreeMHTFromKeyValues(keyValues, filename, hasher)
	if err != nil {
		t.Fatalf("Error creating MHT: %v", err)
	}
	defer os.Remove(filename) // Clean up

	t.Logf("MHT file created: %s", filename)

	// Test different range proofs (using closed intervals)
	testRanges := []struct {
		start, end int
		name       string
	}{
		{10, 19, "Small range within single page [10,19]"},
		{50, 149, "Medium range spanning multiple pages [50,149]"},
		{0, 9, "Range at start [0,9]"},
		{190, 199, "Range at end [190,199]"},
		{30, 34, "Tiny range [30,34]"},
		{0, 199, "Full range [0,199]"},
	}

	for _, testRange := range testRanges {
		t.Run(testRange.name, func(t *testing.T) {
			t.Logf("Testing %s: closed interval [%d, %d]", testRange.name, testRange.start, testRange.end)

			startTime := time.Now()
			proof, err := GenerateRangeProof(filename, testRange.start, testRange.end)
			duration := time.Since(startTime)

			if err != nil {
				t.Fatalf("Error generating proof: %v", err)
			}

			t.Logf("Proof generated in %v", duration)
			t.Logf("Proof details:\n%s", proof.String())

			// Verify proof structure
			if proof.TotalLeaves != 200 {
				t.Errorf("Expected total leaves 200, got %d", proof.TotalLeaves)
			}
			if proof.SubtreeLeafCount != SUBTREE_LEAF_COUNT {
				t.Errorf("Expected subtree leaf count %d, got %d", SUBTREE_LEAF_COUNT, proof.SubtreeLeafCount)
			}
			if proof.Fanout != 2 {
				t.Errorf("Expected fanout 2, got %d", proof.Fanout)
			}

			// Calculate proof size
			serialized := proof.SerializeSubtreeRangeProof()
			t.Logf("Serialized proof size: %d bytes", len(serialized))

			// Show proof efficiency
			rangeSize := testRange.end - testRange.start
			t.Logf("Range size: %d leaves, Proof size per leaf: %.2f bytes",
				rangeSize, float64(len(serialized))/float64(rangeSize))

			// Verify each level has valid structure
			for i, level := range proof.Levels {
				t.Logf("Level %d: NumLeavesLevel=%d", i, level.NumLeavesLevel)

				// Verify that either Combined or (Left and/or Right) is set
				hasProof := level.Combined != nil || level.Left != nil || level.Right != nil
				if !hasProof {
					t.Errorf("Level %d has no proof data", i)
				}

				// Verify that Combined and (Left/Right) are mutually exclusive
				if level.Combined != nil && (level.Left != nil || level.Right != nil) {
					t.Errorf("Level %d has both Combined and Left/Right proofs", i)
				}
			}
		})
	}
}

func TestPageWindowComputation(t *testing.T) {
	testCases := []struct {
		rangeStart, rangeEnd                    int
		expectedLeftPage, expectedRightPage     int
		expectedStartInLeft, expectedEndInRight int
		name                                    string
	}{
		{0, 10, 0, 0, 0, 10, "Small range in first page"},
		{60, 70, 0, 1, 60, 6, "Range spanning two pages"},
		{64, 128, 1, 1, 0, 64, "Full second page"},
		{63, 65, 0, 1, 63, 1, "Boundary crossing"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			leftPage, rightPage, startInLeft, endInRight := computePageWindow(
				tc.rangeStart, tc.rangeEnd, SUBTREE_LEAF_COUNT)

			if leftPage != tc.expectedLeftPage {
				t.Errorf("Expected leftPage %d, got %d", tc.expectedLeftPage, leftPage)
			}
			if rightPage != tc.expectedRightPage {
				t.Errorf("Expected rightPage %d, got %d", tc.expectedRightPage, rightPage)
			}
			if startInLeft != tc.expectedStartInLeft {
				t.Errorf("Expected startInLeft %d, got %d", tc.expectedStartInLeft, startInLeft)
			}
			if endInRight != tc.expectedEndInRight {
				t.Errorf("Expected endInRight %d, got %d", tc.expectedEndInRight, endInRight)
			}
		})
	}
}

func TestPageRootComputation(t *testing.T) {
	hasher := util.NewHasher(util.SHA256)

	// Create some test leaves
	leaves := make([]util.H256, 10)
	for i := 0; i < 10; i++ {
		data := []byte(fmt.Sprintf("leaf_%d", i))
		leaves[i] = hasher.HashBytes(data)
	}

	root, paddedCount, err := computePageRootFromFullLeaves(leaves, hasher)
	if err != nil {
		t.Fatalf("Error computing page root: %v", err)
	}

	t.Logf("Computed root: %x", root)
	t.Logf("Padded count: %d", paddedCount)

	// Verify padded count is power of 2 and >= len(leaves)
	if paddedCount < int(len(leaves)) {
		t.Errorf("Padded count %d should be >= %d", paddedCount, len(leaves))
	}

	// Check if it's power of 2
	if paddedCount&(paddedCount-1) != 0 {
		t.Errorf("Padded count %d should be power of 2", paddedCount)
	}
}


func TestExtractSiblingHashes(t *testing.T) {
	hasher := util.NewHasher(util.SHA256)

	nodes := make([]util.H256, 15)
	for i := 0; i < 15; i++ {
		nodes[i] = hasher.HashBytes([]byte(fmt.Sprintf("node_%d", i)))
	}
	

	start := 3
	end := 7

	siblings := extractSiblingHashes(nodes, 8, start, end)
	t.Logf("siblings: %v", siblings)
	//根据哈希值打印节点序号
	for i, sibling := range siblings {
		for _, node := range sibling {
			for j, n := range nodes {
				if node == n {
					t.Logf("sibling %d: %d", i, j)
				}
			}
		}
	}
}
