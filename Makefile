GO ?= go
PYTHON ?= python3
GO_DIRS := cmd component disktable engine index internal memtable model

.PHONY: check fmt fmt-check test race vet bench-smoke plots-check

check: fmt-check vet test race plots-check

fmt:
	gofmt -w $(GO_DIRS)

fmt-check:
	@test -z "$$(gofmt -l $(GO_DIRS))"

test:
	$(GO) test ./...

race:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

bench-smoke:
	$(GO) test ./memtable/bench ./disktable ./engine -run '^$$' -bench . -benchmem -benchtime=1x

plots-check:
	$(PYTHON) -c 'import ast, pathlib; [ast.parse(p.read_text(), filename=str(p)) for p in pathlib.Path("scripts/plot").glob("*.py")]'
