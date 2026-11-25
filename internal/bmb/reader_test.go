package bmb

import (
	"errors"
	"reflect"
	"testing"
)

type failingPages struct {
	PageSource
	err error
}

func (s failingPages) Pages(int, uint32, int) ([]Page, error) { return nil, s.err }

type failingValues struct{ err error }

func (s failingValues) Read(RecordRef) (Record, error) { return Record{}, s.err }
func TestSharedReaderPropagatesScanAndValueErrors(t *testing.T) {
	view, _, _ := compactTree(t, SHA256, 70, 96, nil)
	failure := errors.New("injected read failure")
	reader, err := NewReader(view.State(), failingPages{memoryPages{view}, failure}, view.values)
	if err != nil {
		t.Fatal(err)
	}
	lo, hi := view.State().MinKey, view.State().MaxKey
	if _, _, err := reader.ProveRange(lo, hi); !errors.Is(err, failure) {
		t.Fatal("scan error lost", err)
	}
	reader, err = NewReader(view.State(), memoryPages{view}, failingValues{failure})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := reader.ProveRange(lo, hi); !errors.Is(err, failure) {
		t.Fatal("value error lost", err)
	}
	if _, _, err := reader.Get(lo); !errors.Is(err, failure) {
		t.Fatal("point error lost", err)
	}
}
func TestMeasuredQueryUsesSameProof(t *testing.T) {
	view, _, _ := compactTree(t, BLAKE3, 70, 1056, nil)
	lo, hi := NewKey(1, 1), NewKey(57, 3)
	want, wp, err := view.ProveRange(lo, hi)
	if err != nil {
		t.Fatal(err)
	}
	got, gp, _, err := view.ProveRangeWithStats(lo, hi)
	if err != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gp, wp) {
		t.Fatal("instrumentation changed query", err)
	}
}

type countingPointPages struct {
	PageSource
	pages []pageKey
}

func (s *countingPointPages) Page(level int, id uint32) (*Page, error) {
	s.pages = append(s.pages, pageKey{level, id})
	return s.PageSource.Page(level, id)
}

func TestPointInclusionReadsOnlyHitPath(t *testing.T) {
	view, _, _ := compactTree(t, SHA256, 0, 96, nil)
	reader := view.reader()
	source := &countingPointPages{PageSource: reader.source}
	reader.source = source
	for _, pos := range []int{31, 32, 63, 64} {
		key := NewKey(uint64(pos/16), uint64(pos%16))
		source.pages = nil
		row, found, p, err := reader.ProveGet(key)
		if err != nil || !found || p.Start != uint64(pos) || p.Version != PointInclusionProofVersion || p.Before != nil || p.After != nil {
			t.Fatal("expected single-record opening", pos, found, p, err)
		}
		want := []pageKey{{1, 0}, {0, uint32(pos / Capacity)}}
		if !reflect.DeepEqual(source.pages, want) {
			t.Fatalf("point %d read %v, want %v", pos, source.pages, want)
		}
		_, rangeProof, err := reader.ProveRange(key, key)
		if err != nil || p.PayloadBytes() >= rangeProof.PayloadBytes() {
			t.Fatalf("point %d: point=%d range=%d, %v", pos, p.PayloadBytes(), rangeProof.PayloadBytes(), err)
		}
		if err := VerifyGet(view.state.Root, view.state, key, row, found, p); err != nil {
			t.Fatal(err)
		}
		if VerifyRange(view.state.Root, view.state, key, key, []Record{row}, p) == nil ||
			VerifyGet(view.state.Root, view.state, key, Record{}, false, p) == nil {
			t.Fatal("accepted inclusion as a range or missing point")
		}
	}
}
