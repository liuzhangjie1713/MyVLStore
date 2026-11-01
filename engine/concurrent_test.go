package engine

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"testing"

	"VLStore/model"
)

func TestConcurrentGlobalSnapshotsAndFlush(t *testing.T) {
	e := indexEngine(t, model.BLAKE3)
	rows := indexRows(96*40 + 18)
	begin := make(chan struct{})
	errs := make(chan error, 5)
	var wg sync.WaitGroup
	for id := 0; id < 4; id++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-begin
			for round := 0; round < 160; round++ {
				s := e.Snapshot()
				lo := rows[(round*37+id)%len(rows)].Key
				hi := rows[len(rows)-1].Key
				result, p, err := s.ProveRange(lo, hi)
				if err != nil {
					errs <- err
					return
				}
				if err := (Verifier{}).VerifyRange(s.state.Root, s.State(), lo, hi, result, p); err != nil {
					errs <- fmt.Errorf("count=%d: %w", s.Count(), err)
					return
				}
				want := selectRows(rows[:s.Count()], lo, hi)
				if len(want) != len(result) {
					errs <- errors.New("mixed global snapshot result")
					return
				}
				for i := range want {
					if want[i].Key != result[i].Key {
						errs <- errors.New("wrong concurrent position")
						return
					}
				}
				runtime.Gosched()
			}
		}(id)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-begin
		for start := 0; start < len(rows); {
			end := start + 31
			if end > len(rows) {
				end = len(rows)
			}
			if _, err := e.AppendBatch(rows[start:end]); err != nil {
				errs <- err
				return
			}
			start = end
		}
	}()
	close(begin)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if err := e.WaitFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
}
