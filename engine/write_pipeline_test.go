package engine

import (
	"bytes"
	"context"
	"testing"

	"VLStore/model"
)

func TestWritePipelineRootsAndInputLifetime(t *testing.T) {
	const n = 1056*2 + 17
	rows := make([]model.Record, n)
	for i := range rows {
		rows[i] = model.Record{Key: model.KeyFromUint64(uint64(i + 1)), Value: bytes.Repeat([]byte{byte(i)}, 4096+i%17)}
	}
	var want State
	for _, optimizations := range []WriteOptimizations{0, ParallelRecordHash, OverlapLogWrite, ParallelRecordHash | OverlapLogWrite, ReuseWriteScratch, ParallelRecordHash | OverlapLogWrite | ReuseWriteScratch, ParallelAuthentication, AllWriteOptimizations, AllWriteOptimizations &^ ParallelRecordHash, AllWriteOptimizations &^ OverlapLogWrite, AllWriteOptimizations &^ ReuseWriteScratch} {
		cfg := testConfig(t)
		cfg.WriteBufferSize = testBufferSize(t, 1056)
		cfg.WriteOptimizations = optimizations
		cfg.ValueHashWorkers = 4
		e, err := Open(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.AppendBatch(rows[:17]); err != nil {
			t.Fatal(err)
		}
		old := e.Snapshot()
		if _, err := e.AppendBatchWithOptions(rows[17:], WriteOptions{Sync: true}); err != nil {
			t.Fatal(err)
		}
		assertAtomicHistory(t, old, rows[:17])
		saved, err := e.Checkpoint(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if optimizations == 0 {
			want = saved
		} else if saved != want {
			t.Fatal("execution policy changed authenticated state")
		}
		// Caller memory may be reused immediately after Append returns.
		rows[0].Value[0] ^= 1
		got, found, _, err := e.Snapshot().ProveGet(rows[0].Key)
		rows[0].Value[0] ^= 1
		if err != nil || !found || !bytes.Equal(got.Value, rows[0].Value) {
			t.Fatal("writer retained caller body", err)
		}
		if err := e.Close(); err != nil {
			t.Fatal(err)
		}
		reopened, err := Open(readOnlyConfig(cfg, &saved.Root))
		if err != nil {
			t.Fatal(err)
		}
		assertAtomicHistory(t, reopened.Snapshot(), rows)
		if err := reopened.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBorrowedHashWorkFinishesBeforeLogFailureReturns(t *testing.T) {
	cfg := testConfig(t)
	cfg.WriteOptimizations = AllWriteOptimizations
	cfg.WriteBufferSize = testBufferSize(t, 512)
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	before := e.State()
	if err := e.activeValues.Close(); err != nil {
		t.Fatal(err)
	}
	rows := make([]model.Record, 256)
	for i := range rows {
		rows[i] = model.Record{Key: model.KeyFromUint64(uint64(i + 1)), Value: make([]byte, 4096)}
	}
	if n, err := e.AppendBatchWithOptions(rows, WriteOptions{Sync: true}); n != 0 || err == nil {
		t.Fatal("accepted failed log write", n, err)
	}
	// The race detector would report a read/write race if error handling left
	// the borrowed-input hasher running after returning to its caller.
	for _, row := range rows {
		for i := range row.Value {
			row.Value[i] = byte(i)
		}
	}
	if e.State() != before {
		t.Fatal("log failure published a batch")
	}
	if n, err := e.AppendBatch(rows); n != 0 || err == nil {
		t.Fatal("failed writer was not fenced")
	}
}
