package bmbtree_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"VLStore/disktable"
	bmb "VLStore/memtable/bmbtree"
	"github.com/zeebo/blake3"
)

func records(n int) []bmb.Record {
	r := make([]bmb.Record, n)
	for i := range r {
		r[i] = bmb.Record{Key: bmb.KeyFromUint64(uint64(i) * 2), Value: []byte(fmt.Sprintf("log-%d", i))}
	}
	return r
}
func newTree(t testing.TB, algorithm bmb.Algorithm, capacity uint64, values bmb.ValueStore) *bmb.Tree {
	t.Helper()
	cfg := bmb.DefaultConfig()
	cfg.Algorithm = algorithm
	cfg.MaxRecords = capacity
	tree, err := bmb.New(7, 100, cfg, values)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}
func appendRows(t testing.TB, tree *bmb.Tree, rows []bmb.Record) {
	t.Helper()
	if err := tree.AppendBatch(rows); err != nil {
		t.Fatal(err)
	}
}

// Independent bottom-up oracle: no production page, tree-shape, or hash helpers.
func digest(algorithm bmb.Algorithm, data []byte) bmb.Digest {
	if algorithm == bmb.BLAKE3 {
		return bmb.Digest(blake3.Sum256(data))
	}
	return bmb.Digest(sha256.Sum256(data))
}
func combine(algorithm bmb.Algorithm, key bmb.Key, d bmb.Digest) bmb.Digest {
	b := append(append([]byte(nil), key[:]...), d[:]...)
	return digest(algorithm, b)
}
func micro(algorithm bmb.Algorithm, slots []bmb.Digest) bmb.Digest {
	nodes := make([]bmb.Digest, 32)
	copy(nodes, slots)
	for len(nodes) > 1 {
		next := make([]bmb.Digest, len(nodes)/2)
		for i := range next {
			next[i] = digest(algorithm, append(append([]byte(nil), nodes[2*i][:]...), nodes[2*i+1][:]...))
		}
		nodes = next
	}
	return nodes[0]
}

type oracleNode struct {
	max  bmb.Key
	hash bmb.Digest
}

func oracle(state bmb.State, rows []bmb.Record) (main, buffer, root bmb.Digest) {
	algorithm := state.Algorithm
	main = digest(algorithm, nil)
	buffer = micro(algorithm, nil)
	q := len(rows) / 32
	var nodes []oracleNode
	for i := 0; i < len(rows); i += 32 {
		end := i + 32
		if end > len(rows) {
			end = len(rows)
		}
		var slots []bmb.Digest
		for _, r := range rows[i:end] {
			slots = append(slots, combine(algorithm, r.Key, digest(algorithm, r.Value)))
		}
		d := micro(algorithm, slots)
		if end-i == 32 {
			nodes = append(nodes, oracleNode{rows[end-1].Key, d})
		} else {
			buffer = d
		}
	}
	for len(nodes) > 1 {
		var next []oracleNode
		for i := 0; i < len(nodes); i += 32 {
			end := i + 32
			if end > len(nodes) {
				end = len(nodes)
			}
			var slots []bmb.Digest
			for _, c := range nodes[i:end] {
				slots = append(slots, combine(algorithm, c.max, c.hash))
			}
			next = append(next, oracleNode{nodes[end-1].max, micro(algorithm, slots)})
		}
		nodes = next
	}
	if q > 0 {
		main = nodes[0].hash
	}
	expected := state
	expected.Version = 2
	expected.RecordCount = uint64(len(rows))
	expected.MinKey, expected.MainMaxKey, expected.MaxKey = bmb.Key{}, bmb.Key{}, bmb.Key{}
	if len(rows) > 0 {
		expected.MinKey, expected.MaxKey = rows[0].Key, rows[len(rows)-1].Key
	}
	if q > 0 {
		expected.MainMaxKey = rows[q*32-1].Key
	}
	expected.MainRoot, expected.BufferRoot = main, buffer
	root = oracleStateRoot(expected)
	return
}

// Encode the documented protocol independently of production byte offsets.
func oracleStateRoot(s bmb.State) bmb.Digest {
	var encoded bytes.Buffer
	encoded.WriteString("VLStore/BMB/State")
	encoded.WriteByte(s.Version)
	encoded.WriteByte(byte(s.Algorithm))
	for _, n := range []uint64{s.MaxRecords, s.ComponentID, s.StartSeq, s.RecordCount} {
		_ = binary.Write(&encoded, binary.BigEndian, n)
	}
	encoded.Write(s.MinKey[:])
	encoded.Write(s.MainMaxKey[:])
	encoded.Write(s.MaxKey[:])
	encoded.Write(s.MainRoot[:])
	encoded.Write(s.BufferRoot[:])
	return digest(s.Algorithm, encoded.Bytes())
}

func assertOracle(t testing.TB, state bmb.State, rows []bmb.Record) {
	t.Helper()
	main, buffer, root := oracle(state, rows)
	if state.Version != 2 || state.RecordCount != uint64(len(rows)) || state.MainRoot != main || state.BufferRoot != buffer || state.Root != root {
		t.Fatalf("oracle mismatch at n=%d", len(rows))
	}
}

func TestEveryPrefixAndFrozen(t *testing.T) {
	for _, algorithm := range []bmb.Algorithm{bmb.SHA256, bmb.BLAKE3} {
		t.Run(fmt.Sprint(algorithm), func(t *testing.T) {
			tree := newTree(t, algorithm, 1088, nil)
			rows := records(1088)
			assertOracle(t, tree.State(), nil)
			var old []*bmb.View
			for i := range rows {
				appendRows(t, tree, rows[i:i+1])
				v := tree.AcquireView()
				assertOracle(t, v.State(), rows[:i+1])
				if i%31 == 0 {
					old = append(old, v)
				}
				if v.Stats().OldPagesCopied > 4 {
					t.Fatal("copied more than the old right spine")
				}
			}
			for _, v := range old {
				n := int(v.State().RecordCount)
				assertOracle(t, v.State(), rows[:n])
				got, p, err := v.ProveRange(rows[0].Key, rows[n-1].Key)
				if err != nil {
					t.Fatal(err)
				}
				if err = bmb.VerifyRange(v.State().Root, v.State(), rows[0].Key, rows[n-1].Key, got, p); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := tree.Freeze(); err != nil {
				t.Fatal(err)
			}
			if err := tree.AppendBatch([]bmb.Record{{Key: bmb.KeyFromUint64(99999)}}); !errors.Is(err, bmb.ErrFrozen) {
				t.Fatal(err)
			}
		})
	}
}

func TestBatchSplittingHeightAndSnapshots(t *testing.T) {
	rows := records(32800)
	for _, algorithm := range []bmb.Algorithm{bmb.SHA256, bmb.BLAKE3} {
		bulk := newTree(t, algorithm, 32800, nil)
		appendRows(t, bulk, rows)
		assertOracle(t, bulk.State(), rows)
		other := newTree(t, algorithm, 32800, nil)
		rng := rand.New(rand.NewSource(6))
		var old []*bmb.View
		for pos := 0; pos < len(rows); {
			n := 1 + rng.Intn(1500)
			if pos+n > len(rows) {
				n = len(rows) - pos
			}
			appendRows(t, other, rows[pos:pos+n])
			pos += n
			old = append(old, other.AcquireView())
			if other.AcquireView().Stats().OldPagesCopied > 4 {
				t.Fatal("COW bound")
			}
		}
		if other.State() != bulk.State() {
			t.Fatal("root depends on batch boundaries")
		}
		for _, v := range old {
			proof, err := other.AcquireView().ProveConsistency(v.State())
			if err != nil {
				t.Fatal(err)
			}
			if err = bmb.VerifyConsistency(v.State().Root, v.State(), other.State().Root, other.State(), proof); err != nil {
				t.Fatalf("n=%d: %v", v.State().RecordCount, err)
			}
			last := int(v.State().RecordCount) - 1
			got, rp, err := v.ProveRange(rows[last-2].Key, rows[last].Key)
			if err != nil {
				t.Fatal(err)
			}
			if err = bmb.VerifyRange(v.State().Root, v.State(), rows[last-2].Key, rows[last].Key, got, rp); err != nil {
				t.Fatal(err)
			}
		}
		levels, err := other.AcquireView().FrozenLayout()
		if err != nil || len(levels) != 4 {
			t.Fatalf("height: %v %v", levels, err)
		}
		for _, i := range []int{0, 31, 32, 1023, 1024, 32767, 32768, 32799} {
			row, ok, p, err := other.AcquireView().ProveGet(rows[i].Key)
			if err != nil || !ok {
				t.Fatalf("get %d: %v", i, err)
			}
			if err = bmb.VerifyGet(other.State().Root, other.State(), rows[i].Key, row, ok, p); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestUint128AndEmptyValues(t *testing.T) {
	tree := newTree(t, bmb.SHA256, 64, nil)
	rows := []bmb.Record{
		{Key: bmb.Key{}},
		{Key: bmb.NewKey(0, ^uint64(0)), Value: []byte{}},
		{Key: bmb.NewKey(1, 0), Value: []byte("x")},
		{Key: bmb.NewKey(^uint64(0), ^uint64(0)), Value: []byte("last")},
	}
	appendRows(t, tree, rows)
	v := tree.AcquireView()
	assertOracle(t, v.State(), rows)
	got, p, err := v.ProveRange(rows[0].Key, rows[3].Key)
	if err != nil {
		t.Fatal(err)
	}
	if err = bmb.VerifyRange(v.State().Root, v.State(), rows[0].Key, rows[3].Key, got, p); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		got, found, p, err := v.ProveGet(row.Key)
		if err != nil || !found {
			t.Fatal(err)
		}
		if err = bmb.VerifyGet(v.State().Root, v.State(), row.Key, got, found, p); err != nil {
			t.Fatal(err)
		}
	}
	got, p, err = v.ProveRange(rows[2].Key, rows[2].Key)
	if err != nil {
		t.Fatal(err)
	}
	bad := p
	bad.Before = nil
	if bmb.VerifyRange(v.State().Root, v.State(), rows[2].Key, rows[2].Key, got, bad) == nil {
		t.Fatal("accepted missing predecessor")
	}
	bad = p
	boundary := *bad.After
	boundary.ValueHash[0] ^= 1
	bad.After = &boundary
	if bmb.VerifyRange(v.State().Root, v.State(), rows[2].Key, rows[2].Key, got, bad) == nil {
		t.Fatal("accepted changed successor")
	}
}

func TestRangeCompletenessAndTampering(t *testing.T) {
	for _, algorithm := range []bmb.Algorithm{bmb.SHA256, bmb.BLAKE3} {
		for _, n := range []int{0, 1, 3, 9, 31, 32, 33, 63, 64, 65, 1057} {
			tree := newTree(t, algorithm, 2048, nil)
			rows := records(n)
			if n > 0 {
				appendRows(t, tree, rows)
			}
			v := tree.AcquireView()
			rng := rand.New(rand.NewSource(int64(n)))
			for i := 0; i < 50; i++ {
				a, b := rng.Intn(n*2+5), rng.Intn(n*2+5)
				if a > b {
					a, b = b, a
				}
				lo, hi := bmb.KeyFromUint64(uint64(a)), bmb.KeyFromUint64(uint64(b))
				got, p, err := v.ProveRange(lo, hi)
				if err != nil {
					t.Fatal(err)
				}
				if err = bmb.VerifyRange(v.State().Root, v.State(), lo, hi, got, p); err != nil {
					t.Fatalf("algo=%d n=%d [%d,%d]: %v", algorithm, n, a, b, err)
				}
				var expected []bmb.Record
				for _, row := range rows {
					if row.Key.Compare(lo) >= 0 && row.Key.Compare(hi) <= 0 {
						expected = append(expected, row)
					}
				}
				if len(expected) != len(got) {
					t.Fatal("query omitted records")
				}
				if len(got) > 0 {
					bad := append([]bmb.Record(nil), got...)
					bad[0].Value = []byte("tampered")
					if bmb.VerifyRange(v.State().Root, v.State(), lo, hi, bad, p) == nil {
						t.Fatal("accepted changed value")
					}
					if bmb.VerifyRange(v.State().Root, v.State(), lo, hi, got[1:], p) == nil {
						t.Fatal("accepted omitted record")
					}
				}
				if len(p.Hashes) > 0 {
					bad := p
					bad.Hashes = append([]bmb.Digest(nil), p.Hashes...)
					bad.Hashes[0][0] ^= 1
					if bmb.VerifyRange(v.State().Root, v.State(), lo, hi, got, bad) == nil {
						t.Fatal("accepted changed sibling")
					}
				}
				bad := p
				bad.Start++
				if bmb.VerifyRange(v.State().Root, v.State(), lo, hi, got, bad) == nil {
					t.Fatal("accepted shifted position")
				}
				bad = p
				bad.Hashes = append(append([]bmb.Digest(nil), p.Hashes...), bmb.Digest{})
				if bmb.VerifyRange(v.State().Root, v.State(), lo, hi, got, bad) == nil {
					t.Fatal("accepted unused witness")
				}
				encoded, _ := json.Marshal(p)
				var decoded bmb.RangeProof
				if err := json.Unmarshal(encoded, &decoded); err != nil {
					t.Fatal(err)
				}
				if err := bmb.VerifyRange(v.State().Root, v.State(), lo, hi, got, decoded); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

func TestParallelRangeAuthenticatesInteriorAndBoundaryRows(t *testing.T) {
	old := runtime.GOMAXPROCS(4)
	defer runtime.GOMAXPROCS(old)

	for _, algorithm := range []bmb.Algorithm{bmb.SHA256, bmb.BLAKE3} {
		tree := newTree(t, algorithm, 2048, nil)
		rows := records(1553)
		appendRows(t, tree, rows)
		view := tree.AcquireView()
		state := view.State()
		// Begin within a main-tree page and end within the tail buffer.
		lo, hi := rows[7].Key, rows[1545].Key
		result, proof, err := view.ProveRange(lo, hi)
		if err != nil {
			t.Fatal(err)
		}
		verify := func(got []bmb.Record, p bmb.RangeProof) error {
			return bmb.VerifyRange(state.Root, state, lo, hi, got, p)
		}
		if err := verify(result, proof); err != nil {
			t.Fatal(err)
		}
		for _, i := range []int{0, 600, len(result) - 1} {
			bad := append([]bmb.Record(nil), result...)
			bad[i].Value = []byte("changed")
			if verify(bad, proof) == nil {
				t.Fatalf("accepted modified row %d with algorithm %d", i, algorithm)
			}
		}
		badProof := proof
		badProof.Hashes = append(append([]bmb.Digest(nil), proof.Hashes...), bmb.Digest{})
		if verify(result, badProof) == nil {
			t.Fatal("accepted extra proof material")
		}

		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := verify(result, proof); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
	}
}

func TestConsistencyAllSmallPrefixes(t *testing.T) {
	for _, algorithm := range []bmb.Algorithm{bmb.SHA256, bmb.BLAKE3} {
		tree := newTree(t, algorithm, 128, nil)
		rows := records(70)
		states := []bmb.State{tree.State()}
		for i := range rows {
			appendRows(t, tree, rows[i:i+1])
			current := tree.AcquireView()
			for _, old := range states {
				p, err := current.ProveConsistency(old)
				if err != nil {
					t.Fatal(err)
				}
				if err = bmb.VerifyConsistency(old.Root, old, current.State().Root, current.State(), p); err != nil {
					t.Fatalf("%d -> %d: %v", old.RecordCount, current.State().RecordCount, err)
				}
				if len(p.Prefix) > 0 {
					bad := p
					bad.Prefix = append([]bmb.Digest(nil), p.Prefix...)
					bad.Prefix[0][0] ^= 1
					if bmb.VerifyConsistency(old.Root, old, current.State().Root, current.State(), bad) == nil {
						t.Fatal("accepted changed prefix")
					}
				}
				if len(p.Suffix) > 0 {
					bad := p
					bad.Suffix = append([]bmb.Digest(nil), p.Suffix...)
					bad.Suffix[0][0] ^= 1
					if bmb.VerifyConsistency(old.Root, old, current.State().Root, current.State(), bad) == nil {
						t.Fatal("accepted changed suffix")
					}
				}
			}
			states = append(states, current.State())
		}
		p, err := tree.AcquireView().ProveConsistency(tree.State())
		if err != nil {
			t.Fatal(err)
		}
		if err = bmb.VerifyConsistency(tree.State().Root, tree.State(), tree.State().Root, tree.State(), p); err != nil {
			t.Fatal(err)
		}
		other := newTree(t, algorithm, 128, nil)
		wrong := records(3)
		wrong[0].Value = []byte("rewritten")
		appendRows(t, other, wrong)
		p, err = tree.AcquireView().ProveConsistency(other.State())
		if err != nil {
			t.Fatal(err)
		}
		if bmb.VerifyConsistency(other.State().Root, other.State(), tree.State().Root, tree.State(), p) == nil {
			t.Fatal("accepted rewritten old history")
		}
	}
}

type failingValues struct{}

func (failingValues) AppendBatch([]bmb.Record) ([]bmb.RecordRef, error) {
	return nil, errors.New("injected write failure")
}
func (failingValues) Read(bmb.RecordRef) (bmb.Record, error) {
	return bmb.Record{}, io.ErrUnexpectedEOF
}
func TestInputAtomicityAndCounters(t *testing.T) {
	tree := newTree(t, bmb.SHA256, 128, nil)
	rows := records(129)
	old := tree.State()
	for _, bad := range [][]bmb.Record{nil, rows[:129], {rows[1], rows[0]}, {rows[0], rows[0]}} {
		if tree.AppendBatch(bad) == nil {
			t.Fatal("accepted invalid batch")
		}
		if tree.State() != old {
			t.Fatal("failed batch changed state")
		}
	}
	appendRows(t, tree, rows[:1])
	v := tree.AcquireView()
	if s := v.Stats(); s.SlotHashes != 1 || s.MicroHashes != 5 || s.MainMicroHashes != 0 || s.ComponentHashes != 1 {
		t.Fatalf("counters: %+v", s)
	}
	rows[0].Value[0] ^= 1
	got, ok, err := v.Get(rows[0].Key)
	if err != nil || !ok || bytes.Equal(got.Value, rows[0].Value) {
		t.Fatal("caller retained ownership of stored value")
	}
	old = tree.State()
	if tree.AppendBatch(rows[:1]) == nil || old != tree.State() {
		t.Fatal("duplicate append")
	}
	appendRows(t, tree, rows[1:63])
	before := tree.AcquireView()
	appendRows(t, tree, rows[63:64])
	after := tree.AcquireView()
	if before.State().MainRoot == after.State().MainRoot || after.Stats().MainMicroHashes == 0 {
		t.Fatal("one-record boundary crossing failed")
	}
	if _, err := tree.Freeze(); !errors.Is(err, bmb.ErrNotFull) {
		t.Fatal(err)
	}
	failing := newTree(t, bmb.SHA256, 32, failingValues{})
	old = failing.State()
	if failing.AppendBatch(records(1)) == nil || failing.State() != old {
		t.Fatal("write failure published index state")
	}
	cfg := bmb.DefaultConfig()
	cfg.MaxRecords = 64
	cfg.ValueHashWorkers = 4
	parallel, err := bmb.New(7, 100, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	appendRows(t, parallel, records(64))
	assertOracle(t, parallel.State(), records(64))
}

func TestConcurrentSnapshots(t *testing.T) {
	tree := newTree(t, bmb.SHA256, 2048, nil)
	rows := records(2048)
	var wg sync.WaitGroup
	for reader := 0; reader < 4; reader++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				v := tree.AcquireView()
				n := v.State().RecordCount
				key := bmb.KeyFromUint64(n)
				row, found, p, err := v.ProveGet(key)
				if err != nil {
					t.Error(err)
					return
				}
				if err = bmb.VerifyGet(v.State().Root, v.State(), key, row, found, p); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	for i := 0; i < len(rows); i += 8 {
		appendRows(t, tree, rows[i:i+8])
	}
	wg.Wait()
}

type shortWriter struct{}

func (shortWriter) Write(b []byte) (int, error) { return len(b) / 2, nil }
func TestValueFileAndPageExactExport(t *testing.T) {
	for _, capacity := range []int{32, 96, 1024, 1056} {
		t.Run(fmt.Sprint(capacity), func(t *testing.T) {
			store, err := disktable.OpenValueFile(filepath.Join(t.TempDir(), "values.dat"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			tree := newTree(t, bmb.SHA256, uint64(capacity), store)
			rows := records(capacity)
			if _, err := tree.AcquireView().WriteIndexTo(io.Discard); !errors.Is(err, bmb.ErrNotFull) {
				t.Fatal(err)
			}
			appendRows(t, tree, rows)
			v := tree.AcquireView()
			var buf bytes.Buffer
			count, err := v.WriteIndexTo(&buf)
			if err != nil {
				t.Fatal(err)
			}
			if count != int64(buf.Len()) {
				t.Fatal("byte count")
			}
			levels, err := v.FrozenLayout()
			if err != nil {
				t.Fatal(err)
			}
			data := buf.Bytes()
			footer := data[len(data)-bmb.PageBytes:]
			state := v.State()
			if string(footer[:8]) != "BMBPG003" || footer[10] != 2 || binary.BigEndian.Uint64(footer[32:40]) != uint64(capacity) || !bytes.Equal(footer[152:184], state.Root[:]) {
				t.Fatal("footer")
			}
			offset := uint64(disktable.ValueFileHeaderBytes)
			for i, r := range rows {
				p := data[(i/32)*bmb.PageBytes : (i/32+1)*bmb.PageBytes]
				if p[0] != 1 || p[1] != 0 || binary.BigEndian.Uint16(p[2:4]) != 32 || binary.BigEndian.Uint32(p[4:8]) != uint32(i/32) {
					t.Fatal("leaf header")
				}
				slot := p[64+(i%32)*64 : 64+(i%32+1)*64]
				vh := digest(bmb.SHA256, r.Value)
				if !bytes.Equal(slot[:16], r.Key[:]) || !bytes.Equal(slot[16:48], vh[:]) || binary.BigEndian.Uint64(slot[48:56]) != offset || binary.BigEndian.Uint64(slot[56:64]) != uint64(20+len(r.Value)) {
					t.Fatal("leaf slot")
				}
				offset += uint64(20 + len(r.Value))
				got, ok, err := v.Get(r.Key)
				if err != nil || !ok || !bytes.Equal(got.Value, r.Value) {
					t.Fatal("value file read")
				}
			}
			for _, layout := range levels {
				for i := uint64(0); i < layout.Pages; i++ {
					p := data[layout.Offset+i*bmb.PageBytes : layout.Offset+(i+1)*bmb.PageBytes]
					valid := int(binary.BigEndian.Uint16(p[2:4]))
					var slots []bmb.Digest
					for j := 0; j < valid; j++ {
						var key bmb.Key
						var d bmb.Digest
						copy(key[:], p[64+j*64:80+j*64])
						copy(d[:], p[80+j*64:112+j*64])
						slots = append(slots, combine(bmb.SHA256, key, d))
					}
					root := micro(bmb.SHA256, slots)
					if !bytes.Equal(root[:], p[32:64]) {
						t.Fatal("page hash")
					}
					for j, d := range slots {
						if !bytes.Equal(d[:], p[2112+(32+j-2)*32:2112+(32+j-1)*32]) {
							t.Fatal("micro-tree mapping")
						}
					}
				}
			}
			f, err := os.Create(filepath.Join(t.TempDir(), "index.dat"))
			if err != nil {
				t.Fatal(err)
			}
			written, err := v.WriteIndexFile(f)
			if err != nil {
				t.Fatal(err)
			}
			f.Close()
			disk, err := os.ReadFile(f.Name())
			if err != nil || written != count || !bytes.Equal(disk, data) {
				t.Fatal("writev export differs")
			}
			if _, err := v.WriteIndexTo(shortWriter{}); !errors.Is(err, io.ErrShortWrite) {
				t.Fatal(err)
			}
		})
	}
}
