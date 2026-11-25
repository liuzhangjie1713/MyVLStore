package engine

import (
	"errors"

	"VLStore/internal/bmb"
	"VLStore/model"
)

const minOverlapBodyBytes = 64 << 10

// appendFragment runs under e.mu. The caller waits for the fragment's hash and
// sync work before rotating the component or releasing the borrowed input.
func (e *Engine) appendFragment(start, count, first uint64, rows []model.Record, syncLast bool) error {
	var bodyBytes uint64
	for _, row := range rows {
		bodyBytes += uint64(len(row.Value))
	}
	overlap := e.cfg.WriteOptimizations&OverlapLogWrite != 0 && bodyBytes >= minOverlapBodyBytes
	reuse := e.cfg.WriteOptimizations&ReuseWriteScratch != 0
	authenticate := e.cfg.WriteOptimizations&ParallelAuthentication != 0
	if !overlap && !reuse && !authenticate {
		refs, err := e.activeValues.AppendFragment(start, count, first, rows)
		if err != nil {
			return err
		}
		e.batchFragments.Add(1)
		e.dirtyLogs[e.activeValues] = true
		return e.active.RestoreBatch(rows, refs)
	}
	var prepared *bmb.PreparedBatch
	if reuse {
		prepared = &e.preparedWrite
		prepared.ResetBorrowed(rows, e.cfg.Algorithm)
		defer prepared.Release()
		defer e.fragmentScratch.Release()
	} else {
		prepared = bmb.NewPreparedBatch(rows, e.cfg.Algorithm)
	}
	if authenticate {
		prepared.EnableAuthentication(e.cfg.ValueHashWorkers)
		if overlap {
			prepared.EnableLeafPrehash(e.active.State().RecordCount)
		}
	}
	var done chan struct{}
	if overlap {
		done = make(chan struct{})
		go func() {
			prepared.Hash(e.memoryConfig().ValueHashWorkers)
			close(done)
		}()
	}
	var refs []model.RecordRef
	var err error
	if reuse {
		refs, err = e.activeValues.AppendFragmentWithScratch(start, count, first, prepared.Records(), &e.fragmentScratch)
	} else {
		refs, err = e.activeValues.AppendFragment(start, count, first, prepared.Records())
	}
	var syncDone chan error
	if err == nil && overlap && syncLast {
		// Only this file can sync ahead of publication here. The engine still
		// checks the preceding logs and directory in syncLogs after rotation.
		values := e.activeValues
		syncDone = make(chan error, 1)
		go func() {
			syncDone <- values.Sync()
		}()
	}
	if overlap {
		<-done
	}
	if err != nil {
		return err
	}
	if !overlap {
		prepared.Hash(e.memoryConfig().ValueHashWorkers)
	}
	e.batchFragments.Add(1)
	e.dirtyLogs[e.activeValues] = true
	err = e.active.RestorePrepared(prepared, refs)
	if syncDone != nil {
		if syncErr := <-syncDone; syncErr != nil {
			return errors.Join(err, syncErr)
		}
	}
	return err
}
