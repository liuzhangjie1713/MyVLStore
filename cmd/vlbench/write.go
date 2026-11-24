package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"VLStore/disktable"
	"VLStore/engine"
	"VLStore/memtable/bmbtree"
)

type configuration struct {
	WriteBufferBytes   uint64                    `json:"write_buffer_bytes"`
	ReadCacheBytes     uint64                    `json:"read_cache_bytes"`
	QueueDepth         int                       `json:"queue_depth"`
	InternalCache      string                    `json:"internal_cache"`
	NoSync             bool                      `json:"no_sync"`
	ValueHashWorkers   int                       `json:"value_hash_workers"`
	GOMAXPROCS         int                       `json:"gomaxprocs"`
	WriteOptimizations engine.WriteOptimizations `json:"write_optimizations"`
	SyncWrites         bool                      `json:"sync_writes"`
}

type timings struct {
	OpenNS       int64 `json:"open_ns"`
	BuildNS      int64 `json:"build_ns"`
	CreateNS     int64 `json:"create_ns"`
	CheckpointNS int64 `json:"checkpoint_ns"`
	CloseNS      int64 `json:"close_ns"`
}

type latency struct {
	Count       int     `json:"count"`
	Mean        float64 `json:"mean"`
	Min         int64   `json:"min"`
	P50         int64   `json:"p50"`
	P95         int64   `json:"p95"`
	P99         int64   `json:"p99"`
	Max         int64   `json:"max"`
	P99Reliable bool    `json:"p99_reliable"`
}

type buildResult struct {
	Schema             int           `json:"schema"`
	Status             string        `json:"status"`
	Error              string        `json:"error,omitempty"`
	StartedUTC         string        `json:"started_utc"`
	Options            options       `json:"options"`
	InputVersion       string        `json:"input_version"`
	GoVersion          string        `json:"go_version"`
	Configuration      configuration `json:"configuration"`
	AcceptedRecords    uint64        `json:"accepted_records"`
	State              engine.State  `json:"state"`
	RootHex            string        `json:"root_hex"`
	Timing             timings       `json:"timing"`
	RecordsPerSecond   float64       `json:"records_per_second"`
	CreateRecordsPerS  float64       `json:"create_records_per_second"`
	LogicalMiBPerS     float64       `json:"logical_mib_per_second"`
	BatchLatencyNS     latency       `json:"batch_latency_ns"`
	LatencyFile        string        `json:"latency_file"`
	LatencyBufferBytes uint64        `json:"latency_buffer_bytes"`
	BeforeStats        engine.Stats  `json:"before_stats"`
	AfterStats         engine.Stats  `json:"after_stats"`
	Resources          resources     `json:"resources_at_checkpoint"`
	GoMemory           goMemory      `json:"go_memory"`
	Storage            storage       `json:"storage"`
}

func engineConfig(o options) (engine.Config, error) {
	cfg := engine.DefaultConfig(o.Directory)
	cfg.CreateIfMissing, cfg.ErrorIfExists = true, true
	if o.BMBVersion > 255 {
		return cfg, errors.New("BMB checkpoint version exceeds one byte")
	}
	cfg.BMBVersion = uint8(o.BMBVersion)
	if o.HashWorkers != 0 {
		cfg.ValueHashWorkers = o.HashWorkers
	}
	if o.WriteOptimizations != "" {
		cfg.WriteOptimizations = 0
		for _, name := range strings.Split(o.WriteOptimizations, ",") {
			switch name {
			case "none":
				if o.WriteOptimizations != "none" {
					return cfg, errors.New("none cannot be combined with optimizations")
				}
			case "parallel":
				cfg.WriteOptimizations |= engine.ParallelRecordHash
			case "overlap":
				cfg.WriteOptimizations |= engine.OverlapLogWrite
			case "reuse":
				cfg.WriteOptimizations |= engine.ReuseWriteScratch
			case "auth":
				cfg.WriteOptimizations |= engine.ParallelAuthentication
			default:
				return cfg, fmt.Errorf("unknown write optimization %q", name)
			}
		}
	}
	switch o.Profile {
	case "controlled":
		m, err := bmbtree.MemoryLayoutForRecords(32768)
		if err != nil {
			return cfg, err
		}
		cfg.WriteBufferSize, cfg.ReadCacheSize, cfg.FlushQueueDepth = m.Size(), 32<<20, 1
		cfg.Flush.ReadOptions.InternalCache = disktable.CacheNone
	case "default":
	default:
		return cfg, errors.New("profile must be controlled or default")
	}
	return cfg, nil
}

func build(o options) (out buildResult, err error) {
	out = buildResult{Schema: 1, Status: "failed", Options: o, InputVersion: inputVersion,
		StartedUTC: time.Now().UTC().Format(time.RFC3339Nano), GoVersion: runtime.Version()}
	defer func() {
		if err != nil {
			out.Status, out.Error = "failed", err.Error()
		}
	}()
	if err = o.validate(); err != nil {
		return out, err
	}
	if o.Directory == "" {
		return out, errors.New("dir is required")
	}
	database, err := filepath.Abs(o.Directory)
	if err != nil {
		return out, err
	}
	output, err := filepath.Abs(o.Output)
	if err != nil {
		return out, err
	}
	rel, err := filepath.Rel(database, output)
	if err != nil || rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return out, errors.New("result must be outside the database directory")
	}
	cfg, err := engineConfig(o)
	if err != nil {
		return out, err
	}
	out.Configuration = configuration{cfg.WriteBufferSize, cfg.ReadCacheSize, cfg.FlushQueueDepth,
		"top", cfg.Flush.NoSync, cfg.ValueHashWorkers, runtime.GOMAXPROCS(0), cfg.WriteOptimizations, o.SyncWrites}
	if cfg.Flush.ReadOptions.InternalCache == disktable.CacheNone {
		out.Configuration.InternalCache = "none"
	}
	batches := (o.Records-1)/uint64(o.Batch) + 1
	if batches > uint64(^uint(0)>>1)/8 {
		return out, errors.New("latency sample count overflows")
	}
	samples := make([]int64, 0, int(batches))
	rows := inputBuffer(o)
	out.LatencyBufferBytes = batches * 8
	var memoryBefore runtime.MemStats
	runtime.ReadMemStats(&memoryBefore)
	createStart := time.Now()
	e, err := engine.Open(cfg)
	out.Timing.OpenNS = time.Since(createStart).Nanoseconds()
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, e.Close()) }()
	out.BeforeStats = e.Stats()
	if o.Profile == "controlled" && e.State().MaxCompRecords != 32768 {
		return out, errors.New("unexpected controlled component capacity")
	}
	beforeCPU := readResources()
	buildStart := time.Now()
	for first := uint64(0); first < o.Records; {
		n := min(uint64(len(rows)), o.Records-first)
		batch := rows[:int(n)]
		fillBatch(batch, first, o.Seed)
		started := time.Now()
		written, appendErr := e.AppendBatchWithOptions(batch, engine.WriteOptions{Sync: o.SyncWrites})
		elapsed := time.Since(started).Nanoseconds()
		samples = append(samples, elapsed)
		out.AcceptedRecords += uint64(written)
		if appendErr != nil || written != int(n) {
			return out, errors.Join(appendErr, fmt.Errorf("accepted %d of %d batch records", written, n))
		}
		first += n
	}
	checkpointStart := time.Now()
	out.State, err = e.Checkpoint(context.Background())
	completed := time.Now()
	out.Timing.CheckpointNS = completed.Sub(checkpointStart).Nanoseconds()
	out.Timing.BuildNS = completed.Sub(buildStart).Nanoseconds()
	out.Timing.CreateNS = completed.Sub(createStart).Nanoseconds()
	afterCPU := readResources()
	out.Resources = afterCPU.delta(beforeCPU)
	var memoryAfter runtime.MemStats
	runtime.ReadMemStats(&memoryAfter)
	out.GoMemory = memoryDelta(memoryBefore, memoryAfter)
	if err != nil {
		return out, err
	}
	out.AfterStats = e.Stats()
	out.RootHex = hex.EncodeToString(out.State.Root[:])
	if out.State.TotalRecords != o.Records || out.AfterStats.FrozenMemoryComponents != 0 ||
		uint64(out.AfterStats.DiskComponents) != out.State.FrozenCount() {
		return out, errors.New("checkpoint did not complete the requested dataset")
	}
	closeStart := time.Now()
	err = e.Close()
	out.Timing.CloseNS = time.Since(closeStart).Nanoseconds()
	if err != nil {
		return out, err
	}
	out.Storage, err = measureStorage(o.Directory)
	if err != nil {
		return out, err
	}
	frozen := out.State.FrozenCount()
	expectedValues := o.Records*uint64(20+o.ValueSize) + 8*(frozen+1) + disktable.FragmentHeaderBytes*out.AfterStats.BatchFragments
	expectedIndex := frozen * (out.AfterStats.ComponentMemory.ArenaSize + bmbtree.PageBytes)
	if out.Storage.VlogBytes != expectedValues || out.Storage.IndexBytes != expectedIndex {
		return out, fmt.Errorf("file layout mismatch: vlog %d/%d idx %d/%d",
			out.Storage.VlogBytes, expectedValues, out.Storage.IndexBytes, expectedIndex)
	}
	out.LatencyFile = o.Output + ".latencies.u64le"
	if err = writeSamples(out.LatencyFile, samples); err != nil {
		return out, err
	}
	out.BatchLatencyNS = describe(samples)
	out.RecordsPerSecond = float64(o.Records) / (float64(out.Timing.BuildNS) / 1e9)
	out.CreateRecordsPerS = float64(o.Records) / (float64(out.Timing.CreateNS) / 1e9)
	out.LogicalMiBPerS = out.RecordsPerSecond * float64(16+o.ValueSize) / (1 << 20)
	out.Status = "success"
	return out, nil
}

func describe(samples []int64) latency {
	if len(samples) == 0 {
		return latency{}
	}
	ordered := append([]int64(nil), samples...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i] < ordered[j] })
	var sum float64
	for _, n := range samples {
		sum += float64(n)
	}
	quantile := func(q float64) int64 { return ordered[int(math.Ceil(q*float64(len(ordered))))-1] }
	return latency{len(samples), sum / float64(len(samples)), ordered[0], quantile(.5), quantile(.95),
		quantile(.99), ordered[len(ordered)-1], len(samples) >= 10000}
}

func writeSamples(path string, samples []int64) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(f, 64<<10)
	var data [8]byte
	for _, n := range samples {
		binary.LittleEndian.PutUint64(data[:], uint64(n))
		if _, err := w.Write(data[:]); err != nil {
			return errors.Join(err, f.Close())
		}
	}
	return errors.Join(w.Flush(), f.Close())
}
