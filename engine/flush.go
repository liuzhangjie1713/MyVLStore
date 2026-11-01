package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

func (e *Engine) FlushError() error { e.statusMu.Lock(); defer e.statusMu.Unlock(); return e.flushErr }
func (e *Engine) setFlushError(err error) {
	e.statusMu.Lock()
	defer e.statusMu.Unlock()
	e.flushErr = errors.Join(e.flushErr, err)
}
func (e *Engine) run() {
	defer close(e.done)
	for job := range e.jobs {
		if job.barrier != nil {
			job.barrier <- e.FlushError()
			continue
		}
		path := filepath.Join(e.cfg.Directory, fmt.Sprintf("%06d.idx", job.component.id))
		started := time.Now()
		table, err := e.flush(context.Background(), path, job.frozen, job.values, e.cfg.Flush)
		e.flushNanos.Add(uint64(time.Since(started)))
		if err != nil {
			e.setFlushError(fmt.Errorf("flush component %d: %w", job.component.id, err))
			job = flushJob{}
			continue
		}
		e.flushes.Add(1)
		e.disks = append(e.disks, table)
		job.component.current.Store(&published{view: table.Snapshot(), disk: true})
		job = flushJob{}
	}
}

// WaitFlush inserts a barrier after previously submitted components. It does not
// freeze the active partial component or prevent subsequent foreground writes.
func (e *Engine) WaitFlush(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e.mu.Lock()
	barrier, err := e.flushBarrierLocked(ctx)
	e.mu.Unlock()
	if err != nil {
		return err
	}

	select {
	case err := <-barrier:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *Engine) flushBarrierLocked(ctx context.Context) (<-chan error, error) {
	if e.closed {
		return nil, ErrClosed
	}
	if e.cfg.ReadOnly {
		return nil, ErrReadOnly
	}
	if e.appendErr != nil {
		return nil, e.appendErr
	}
	barrier := make(chan error, 1)
	select {
	case e.jobs <- flushJob{barrier: barrier}:
		return barrier, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
