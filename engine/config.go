package engine

import (
	"errors"

	"VLStore/disktable"
	"VLStore/index"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

const (
	DefaultWriteBufferSize = 64 << 20
	DefaultReadCacheSize   = 64 << 20
	DefaultFlushQueueDepth = 2
)

type Config struct {
	Directory        string
	CreateIfMissing  bool            // create a new database when no checkpoint exists
	ErrorIfExists    bool            // reject an existing database
	ReadOnly         bool            // open the saved checkpoint without a writer or Flush worker
	ExpectedRoot     *model.Digest   // optional independently retained checkpoint root
	WriteBufferSize  uint64          // single-component index budget, including layout reserves
	FlushQueueDepth  int             // waiting jobs; excludes the one running Flush
	ReadCacheSize    uint64          // shared pinned and LRU page budget; zero disables caching
	Algorithm        model.Algorithm // zero accepts the saved algorithm, or selects SHA256 for a new database
	ValueHashWorkers int
	Flush            disktable.FlushOptions
	Index            index.Factory // nil selects MMR; also supply its verifier to remote clients
}

func DefaultConfig(directory string) Config {
	return Config{
		Directory: directory, WriteBufferSize: DefaultWriteBufferSize,
		FlushQueueDepth: DefaultFlushQueueDepth, ReadCacheSize: DefaultReadCacheSize,
		Algorithm: model.SHA256, ValueHashWorkers: 1,
	}
}

// Bind one engine-owned cache, including pinned pages, to every disk component.
// A separate caller-supplied cache would bypass ReadCacheSize.
func budgetReadOptions(size uint64, opts disktable.BMBOptions) (disktable.BMBOptions, error) {
	if size > uint64(^uint(0)>>1) || opts.Cache != nil || opts.ExpectedRoot != nil || opts.InternalCache > disktable.CacheNone {
		return disktable.BMBOptions{}, errors.New("invalid read cache configuration; use ReadCacheSize for the shared budget")
	}
	opts.Cache = disktable.NewPageCache(int(size / bmbtree.PageBytes))
	return opts, nil
}
