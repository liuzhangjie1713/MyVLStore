package engine

import (
	"VLStore/internal/bmb"
	"VLStore/model"
)

const minOverlapBodyBytes = 64 << 10

// appendFragment runs under e.mu. All hash work finishes even on log failure,
// before returning or releasing any borrowed input or reusable metadata.
func (e *Engine) appendFragment(start, count, first uint64, rows []model.Record) error {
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
	return e.active.RestorePrepared(prepared, refs)
}
