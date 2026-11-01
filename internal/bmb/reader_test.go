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
