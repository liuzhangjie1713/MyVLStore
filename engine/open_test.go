package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"VLStore/memtable"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

func TestCloseReopenAndContinueWriting(t *testing.T) {
	for _, algorithm := range []model.Algorithm{model.SHA256, model.BLAKE3} {
		for _, count := range []int{0, 1, 70, 96, 114, 288} {
			t.Run(fmt.Sprintf("hash%d/n%d", algorithm, count), func(t *testing.T) {
				cfg := testConfig(t)
				cfg.Algorithm = algorithm
				e, err := Open(cfg)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { e.Close() })
				rows := indexRows(count + 250)
				if count > 0 {
					if _, err := e.AppendBatch(rows[:count]); err != nil {
						t.Fatal(err)
					}
				}
				old := e.State()
				// No explicit Checkpoint is needed before a normal Close.
				if err := e.Close(); err != nil {
					t.Fatal(err)
				}
				cfg.CreateIfMissing = false
				cfg.WriteBufferSize += 8 * bmbtree.PageBytes
				cfg.FlushQueueDepth, cfg.ReadCacheSize = 1, 0
				e, err = Open(cfg)
				if err != nil {
					t.Fatal(err)
				}
				if e.State() != old || e.Stats().ComponentMemory.MaxRecords != 96 {
					t.Fatal("reopen changed the saved state or K")
				}
				if count > 0 {
					if _, err := e.AppendBatch(rows[count-1 : count]); !errors.Is(err, memtable.ErrOrder) {
						t.Fatal("reopen forgot the last key", err)
					}
				}
				if n, err := e.AppendBatch(rows[count:]); err != nil || n != 250 {
					t.Fatal("reopened append", n, err)
				}
				next := e.Snapshot()
				proof, err := next.ProveConsistency(old)
				if err != nil {
					t.Fatal(err)
				}
				if err := (Verifier{}).VerifyConsistency(old.Root, old, next.State().Root, next.State(), proof); err != nil {
					t.Fatal(err)
				}
				if err := e.Close(); err != nil {
					t.Fatal(err)
				}
				e, err = Open(cfg)
				if err != nil {
					t.Fatal(err)
				}
				if e.State() != next.State() {
					t.Fatal("second reopen lost appended records")
				}
				got, witness, err := e.Snapshot().ProveRange(rows[0].Key, rows[len(rows)-1].Key)
				if err != nil {
					t.Fatal(err)
				}
				equalRows(t, got, rows)
				if err := (Verifier{}).VerifyRange(e.State().Root, e.State(), rows[0].Key, rows[len(rows)-1].Key, got, witness); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestOpenFlagsAndWriterLock(t *testing.T) {
	cfg := testConfig(t)
	cfg.Directory = filepath.Join(cfg.Directory, "database")
	cfg.CreateIfMissing = false
	if _, err := Open(cfg); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("opened a missing database", err)
	}
	cfg.CreateIfMissing = true
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	if _, err := Open(cfg); !errors.Is(err, ErrLocked) {
		t.Fatal("allowed a second writer", err)
	}
	reader, err := Open(readOnlyConfig(cfg, nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reader.AppendBatch(indexRows(1)); !errors.Is(err, ErrReadOnly) {
		t.Fatal("read-only engine accepted an append", err)
	}
	if _, err := reader.Checkpoint(context.Background()); !errors.Is(err, ErrReadOnly) {
		t.Fatal("read-only engine published a checkpoint", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.ErrorIfExists = true
	if _, err := Open(cfg); !errors.Is(err, os.ErrExist) {
		t.Fatal("ignored ErrorIfExists", err)
	}
	cfg.ErrorIfExists, cfg.CreateIfMissing = false, false
	e, err = Open(cfg)
	if err != nil {
		t.Fatal("failed open did not release its lock", err)
	}
}

func TestReopenConfigurationCompatibility(t *testing.T) {
	cfg := testConfig(t)
	cfg.Algorithm = model.BLAKE3
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	wrong := cfg
	wrong.Algorithm = model.SHA256
	if e, err := Open(wrong); err == nil {
		e.Close()
		t.Fatal("accepted a different hash algorithm")
	}
	wrong = cfg
	wrong.WriteBufferSize--
	if e, err := Open(wrong); err == nil {
		e.Close()
		t.Fatal("accepted an insufficient component budget")
	}
	cfg.Algorithm = 0
	e, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if e.State().Algorithm != model.BLAKE3 {
		t.Fatal("did not inherit the saved hash algorithm")
	}
}

func TestWritableOpenRemovesTornSuffixAndTemporaryFiles(t *testing.T) {
	for _, name := range []string{"000001.vlog", "000001.idx", "000002.vlog", "000002.idx.tmp-test", datasetManifestName + ".tmp-test"} {
		t.Run(name, func(t *testing.T) {
			cfg := testConfig(t)
			e, err := Open(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.AppendBatch(indexRows(70)); err != nil {
				t.Fatal(err)
			}
			saved := e.State()
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(cfg.Directory, name)
			original, _ := os.ReadFile(path)
			f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write([]byte("unfinished")); err != nil {
				f.Close()
				t.Fatal(err)
			}
			f.Close()
			recovered, err := Open(cfg)
			if err != nil {
				t.Fatal("recovery failed", err)
			}
			if recovered.State() != saved {
				t.Fatal("adopted unfinished records")
			}
			if err := recovered.Close(); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(path)
			if name == "000001.vlog" {
				if err != nil || !bytes.Equal(original, after) {
					t.Fatal("did not truncate the torn suffix", err)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal("kept uncommitted derived files", err)
			}
			reader, err := Open(readOnlyConfig(cfg, &saved.Root))
			if err != nil {
				t.Fatal("saved prefix is no longer readable", err)
			}
			defer reader.Close()
			if reader.State() != saved {
				t.Fatal("read-only open adopted unfinished records")
			}
		})
	}
}
