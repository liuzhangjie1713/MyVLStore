// vlbench runs reproducible, fully checkpointed ingestion experiments on Linux.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
)

type options struct {
	Directory          string
	Output             string
	Profile            string
	Records            uint64
	Batch              int
	ValueSize          int
	Seed               uint64
	HashWorkers        int
	BMBVersion         uint
	WriteOptimizations string
	SyncWrites         bool
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: vlbench build|verify|generate|point|range [flags]")
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	o := options{}
	fs.StringVar(&o.Output, "output", "", "new JSON result file, outside the database")
	procs := fs.Int("gomaxprocs", 4, "Go scheduler limit")
	input := ""
	q := pointOptions{}
	r := rangeOptions{}
	switch args[0] {
	case "build", "generate":
		fs.StringVar(&o.Directory, "dir", "", "fresh database directory")
		fs.StringVar(&o.Profile, "profile", "controlled", "controlled or default")
		fs.Uint64Var(&o.Records, "records", 1000000, "number of records")
		fs.IntVar(&o.Batch, "batch", 100, "records per AppendBatch")
		fs.IntVar(&o.ValueSize, "value-size", 128, "value bytes")
		fs.Uint64Var(&o.Seed, "seed", 17, "deterministic input seed")
		fs.IntVar(&o.HashWorkers, "value-hash-workers", 4, "maximum body hash workers")
		if args[0] == "build" {
			fs.UintVar(&o.BMBVersion, "bmb-version", 0, "BMB checkpoint version (0 or 2 for padded, 3 for compact tail)")
		}
		fs.StringVar(&o.WriteOptimizations, "write-optimizations", "parallel,overlap,reuse,auth", "comma-separated parallel,overlap,reuse,auth; none disables all")
		fs.BoolVar(&o.SyncWrites, "sync-writes", args[0] == "build", "wait for durable logs before each atomic batch returns")
	case "verify":
		fs.StringVar(&input, "input", "", "trusted build result from another process")
	case "point":
		fs.StringVar(&q.Input, "input", "", "trusted write.json for a saved dataset")
		fs.StringVar(&q.Class, "class", "uniform", "uniform, frozen, active, inside_miss, gap_miss, outside_miss")
		fs.Uint64Var(&q.Queries, "queries", 100000, "fixed measured request count")
		fs.Uint64Var(&q.Warmup, "warmup", 10000, "unmeasured warmup requests")
		fs.Uint64Var(&q.Seed, "query-seed", 17, "deterministic query seed")
		fs.Uint64Var(&q.CPUQueries, "cpu-queries", 100000, "separate CPU replay requests; 0 disables")
	case "range":
		fs.StringVar(&r.Input, "input", "", "trusted write.json for a saved dataset")
		fs.StringVar(&r.Mode, "mode", "frozen", "frozen, uniform, within, cross, aligned, offset, latest, or empty_*")
		fs.Uint64Var(&r.Rows, "rows", 1600, "requested result records; 0 for empty_* modes")
		fs.Uint64Var(&r.Queries, "queries", 1000, "fixed measured request count")
		fs.Uint64Var(&r.Warmup, "warmup", 100, "unmeasured warmup requests")
		fs.Uint64Var(&r.Seed, "query-seed", 17, "deterministic query seed")
		fs.Uint64Var(&r.CPUQueries, "cpu-queries", 1000, "separate CPU replay requests; 0 disables")
	default:
		return fmt.Errorf("unknown operation %q", args[0])
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 || o.Output == "" || *procs < 1 {
		return errors.New("output and positive gomaxprocs are required; unexpected positional arguments")
	}
	if (args[0] == "build" || args[0] == "generate") && o.HashWorkers < 1 {
		return errors.New("value-hash-workers must be positive")
	}
	if _, err := os.Lstat(o.Output); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("output must not already exist: %s", o.Output)
	}
	if args[0] == "point" || args[0] == "range" {
		source := q.Input
		if args[0] == "range" {
			source = r.Input
		}
		_, cfg, err := loadPointDataset(source)
		if err != nil {
			return err
		}
		if err = pointOutputOutside(cfg.Directory, o.Output); err != nil {
			return err
		}
	}
	runtime.GOMAXPROCS(*procs)
	var result any
	var err error
	switch args[0] {
	case "build":
		result, err = build(o)
	case "verify":
		result, err = verify(input)
	case "generate":
		result, err = generate(o)
	case "point":
		q.Output = o.Output
		result, err = point(q)
	case "range":
		r.Output = o.Output
		result, err = rangeQuery(r)
	}
	return errors.Join(err, writeJSON(o.Output, result))
}

func writeJSON(path string, value any) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	err = enc.Encode(value)
	return errors.Join(err, f.Close())
}
