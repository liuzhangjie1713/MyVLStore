package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"VLStore/disktable"
	"VLStore/engine"
	"VLStore/model"
)

const pointTraceVersion = "splitmix64-counter/mulhigh-v1"
const pointSampleStride = 1024

type pointOptions struct {
	Input      string
	Output     string
	Class      string
	Queries    uint64
	Warmup     uint64
	Seed       uint64
	CPUQueries uint64
}
type byteSummary struct {
	Count uint64  `json:"count"`
	Sum   uint64  `json:"sum"`
	Min   uint64  `json:"min"`
	Max   uint64  `json:"max"`
	Mean  float64 `json:"mean"`
}

func (s *byteSummary) add(n uint64) {
	s.Count++
	s.Sum += n
	if s.Count == 1 || n < s.Min {
		s.Min = n
	}
	if n > s.Max {
		s.Max = n
	}
	s.Mean = float64(s.Sum) / float64(s.Count)
}

type queryMemory struct {
	HeapAllocAtEnd uint64 `json:"heap_alloc_at_measurement_end"`
	HeapSysAtEnd   uint64 `json:"heap_sys_at_measurement_end"`
	TotalAllocated uint64 `json:"total_allocated_bytes"`
	GCCycles       uint32 `json:"gc_cycles"`
	GCPauseNS      uint64 `json:"gc_pause_ns"`
}
type pointCPU struct {
	Queries            uint64  `json:"queries"`
	QueryNSPerRequest  float64 `json:"query_cpu_ns_per_request"`
	VerifyNSPerRequest float64 `json:"verify_cpu_ns_per_request"`
	VerifyChunkSize    int     `json:"verify_chunk_size"`
}
type pointResult struct {
	Schema                 int                    `json:"schema"`
	Status                 string                 `json:"status"`
	Error                  string                 `json:"error,omitempty"`
	StartedUTC             string                 `json:"started_utc"`
	Options                pointOptions           `json:"options"`
	DatasetOptions         options                `json:"dataset_options"`
	Configuration          configuration          `json:"configuration"`
	State                  engine.State           `json:"state"`
	TraceVersion           string                 `json:"trace_version"`
	TraceSHA256            string                 `json:"trace_sha256"`
	DatasetMetadataSHA256  string                 `json:"dataset_metadata_sha256"`
	OpenNS                 int64                  `json:"open_ns"`
	WindowNS               int64                  `json:"window_ns"`
	VerifiedQueries        uint64                 `json:"verified_queries"`
	FoundQueries           uint64                 `json:"found_queries"`
	ActiveHits             uint64                 `json:"active_hits"`
	FrozenHits             uint64                 `json:"frozen_hits"`
	VerifiedQPS            float64                `json:"verified_qps"`
	HistogramFormat        string                 `json:"histogram_format"`
	Histograms             map[string]histSummary `json:"histograms"`
	ProofPayloadBytes      byteSummary            `json:"proof_payload_bytes"`
	ProofEncodedBytes      byteSummary            `json:"proof_encoded_bytes"`
	ResponseBytes          byteSummary            `json:"response_bytes"`
	CheckpointEncodedBytes int                    `json:"checkpoint_encoded_bytes"`
	ResultEncodedBytes     byteSummary            `json:"result_encoded_bytes"`
	SampleFile             string                 `json:"sample_file"`
	SampleStride           int                    `json:"sample_stride"`
	SampleCount            int                    `json:"sample_count"`
	Resources              resources              `json:"resources"`
	GoMemory               queryMemory            `json:"go_memory"`
	ReadCacheBefore        uint64                 `json:"read_cache_before"`
	ReadCacheAfter         uint64                 `json:"read_cache_after"`
	CPU                    pointCPU               `json:"cpu_replay"`
	ClockChainBaseline     histSummary            `json:"clock_chain_baseline"`
}

type pointRequest struct {
	Key   model.Key
	Index uint64
	Found bool
}
type pointMetric struct {
	Query, Encode, Decode, Verify, Local uint64
	Proof, Payload, Response, Result     uint64
	Found                                bool
}
type pointSample struct {
	Sequence, Key, Query, Encode, Decode, Verify, Local, Proof, Response, Found uint64
}

func traceRandom(seed, sequence uint64) uint64 {
	z := seed + (sequence+1)*0x9e3779b97f4a7c15
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}
func traceIndex(random, count uint64) uint64 {
	hi, _ := bits.Mul64(random, count)
	return hi
}
func requestAt(class string, seed, sequence, n, k uint64) (pointRequest, error) {
	if n == 0 || k == 0 {
		return pointRequest{}, errors.New("empty point dataset")
	}
	x := traceRandom(seed, sequence)
	frozen := n / k * k
	var i uint64
	found := true
	switch class {
	case "uniform":
		i = traceIndex(x, n)
	case "frozen":
		if frozen == 0 {
			return pointRequest{}, errors.New("no frozen records")
		}
		i = traceIndex(x, frozen)
	case "active":
		if n == frozen {
			return pointRequest{}, errors.New("no active records")
		}
		i = frozen + traceIndex(x, n-frozen)
	case "inside_miss":
		if n < 2 {
			return pointRequest{}, errors.New("no internal gap")
		}
		for attempt := uint64(0); ; attempt++ {
			i = traceIndex(traceRandom(x, attempt), n-1)
			if (i+1)%k != 0 {
				break
			}
		}
		return pointRequest{Key: model.KeyFromUint64(2*(i+1) + 1)}, nil
	case "gap_miss":
		c := n / k
		if c < 2 {
			return pointRequest{}, errors.New("no frozen component gap")
		}
		boundary := 1 + traceIndex(x, c-1)
		return pointRequest{Key: model.KeyFromUint64(2*boundary*k + 1)}, nil
	case "outside_miss":
		q := uint64(1)
		if x&1 != 0 {
			q = 2 * (n + 1)
		}
		return pointRequest{Key: model.KeyFromUint64(q)}, nil
	default:
		return pointRequest{}, fmt.Errorf("unknown point class %q", class)
	}
	return pointRequest{Key: key(i), Index: i, Found: found}, nil
}

func loadPointDataset(input string) (buildResult, engine.Config, error) {
	var saved buildResult
	data, err := os.ReadFile(input)
	if err != nil {
		return saved, engine.Config{}, err
	}
	if err = json.Unmarshal(data, &saved); err != nil {
		return saved, engine.Config{}, err
	}
	if saved.Status != "success" || saved.InputVersion != inputVersion {
		return saved, engine.Config{}, errors.New("invalid trusted build result")
	}
	cfg, err := engineConfig(saved.Options)
	if err != nil {
		return saved, cfg, err
	}
	cfg.WriteBufferSize = saved.Configuration.WriteBufferBytes
	cfg.ReadCacheSize = saved.Configuration.ReadCacheBytes
	cfg.FlushQueueDepth = saved.Configuration.QueueDepth
	cfg.Flush.ReadOptions.InternalCache = disktable.CacheTop
	if saved.Configuration.InternalCache == "none" {
		cfg.Flush.ReadOptions.InternalCache = disktable.CacheNone
	}
	cfg.Algorithm = saved.State.Algorithm
	cfg.CreateIfMissing, cfg.ErrorIfExists, cfg.ReadOnly = false, false, true
	cfg.ExpectedRoot = &saved.State.Root
	return saved, cfg, nil
}

func datasetMetadata(dir string) (string, error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, f := range files {
		info, err := f.Info()
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s %d %d\n", f.Name(), info.Size(), info.ModTime().UnixNano())
	}
	data, err := os.ReadFile(filepath.Join(dir, "dataset.json"))
	if err != nil {
		return "", err
	}
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil)), nil
}

func executePoint(e *engine.Engine, trusted model.Digest, q pointRequest, valueSize int) (m pointMetric, err error) {
	start := time.Now()
	s := e.Snapshot()
	row, found, p, err := s.ProveGet(q.Key)
	queried := time.Now()
	if err != nil {
		return m, err
	}
	frame, proofBytes, err := encodePoint(s.State(), row, found, p)
	encoded := time.Now()
	if err != nil {
		return m, err
	}
	response, err := decodePoint(frame)
	decoded := time.Now()
	if err != nil {
		return m, err
	}
	err = (engine.Verifier{}).VerifyGet(trusted, response.State, q.Key, response.Row, response.Found, response.Proof)
	verified := time.Now()
	if err != nil {
		return m, err
	}
	if found != q.Found || response.Found != q.Found || found && (response.Row.Key != q.Key || len(response.Row.Value) != valueSize) {
		return m, errors.New("point result disagrees with the input oracle")
	}
	m = pointMetric{Query: uint64(queried.Sub(start)), Encode: uint64(encoded.Sub(queried)),
		Decode: uint64(decoded.Sub(encoded)), Verify: uint64(verified.Sub(decoded)),
		Local: uint64(verified.Sub(start)), Proof: uint64(proofBytes), Payload: uint64(p.PayloadBytes()),
		Response: uint64(len(frame)), Found: found}
	if found {
		m.Result = uint64(20 + len(row.Value))
	}
	return m, nil
}

func point(o pointOptions) (out pointResult, err error) {
	out = pointResult{Schema: 1, Status: "failed", Options: o, TraceVersion: pointTraceVersion,
		StartedUTC: time.Now().UTC().Format(time.RFC3339Nano), CheckpointEncodedBytes: globalStateWireBytes,
		HistogramFormat: "log2/256-subdivisions; ns quantiles are upper bounds; relative error <= 0.390625%"}
	defer func() {
		if err != nil {
			out.Status, out.Error = "failed", err.Error()
		}
	}()
	if o.Queries == 0 {
		return out, errors.New("queries must be positive")
	}
	saved, cfg, err := loadPointDataset(o.Input)
	if err != nil {
		return out, err
	}
	if err = pointOutputOutside(cfg.Directory, o.Output); err != nil {
		return out, err
	}
	out.ClockChainBaseline = pointClockControl()
	if _, err = requestAt(o.Class, o.Seed, 0, saved.Options.Records, saved.State.MaxCompRecords); err != nil {
		return out, err
	}
	out.DatasetOptions = saved.Options
	out.Configuration = saved.Configuration
	out.Configuration.GOMAXPROCS = runtime.GOMAXPROCS(0)
	out.State = saved.State
	out.DatasetMetadataSHA256, err = datasetMetadata(cfg.Directory)
	if err != nil {
		return out, err
	}
	start := time.Now()
	e, err := engine.Open(cfg)
	out.OpenNS = time.Since(start).Nanoseconds()
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, e.Close()) }()
	if e.State() != saved.State {
		return out, errors.New("point reopen changed checkpoint")
	}
	for i := uint64(0); i < o.Warmup; i++ {
		q, _ := requestAt(o.Class, o.Seed^0xd1b54a32d192ed03, i, saved.Options.Records, saved.State.MaxCompRecords)
		if _, err = executePoint(e, saved.State.Root, q, saved.Options.ValueSize); err != nil {
			return out, err
		}
	}
	hist := make([]nsHistogram, 6)
	samples := make([]pointSample, 0, (o.Queries+pointSampleStride-1)/pointSampleStride)
	out.SampleStride = pointSampleStride
	out.ReadCacheBefore = e.Stats().ReadCacheUsed
	var memoryBefore, memoryAfter runtime.MemStats
	runtime.ReadMemStats(&memoryBefore)
	before := readResources()
	start = time.Now()
	for i := uint64(0); i < o.Queries; i++ {
		q, _ := requestAt(o.Class, o.Seed, i, saved.Options.Records, saved.State.MaxCompRecords)
		m, queryErr := executePoint(e, saved.State.Root, q, saved.Options.ValueSize)
		if queryErr != nil {
			return out, queryErr
		}
		hist[0].add(m.Query)
		hist[1].add(m.Encode)
		hist[2].add(m.Decode)
		hist[3].add(m.Encode + m.Decode)
		hist[4].add(m.Verify)
		hist[5].add(m.Local)
		out.ProofPayloadBytes.add(m.Payload)
		out.ProofEncodedBytes.add(m.Proof)
		out.ResponseBytes.add(m.Response)
		out.ResultEncodedBytes.add(m.Result)
		out.VerifiedQueries++
		if m.Found {
			out.FoundQueries++
			if q.Index < saved.State.FrozenCount()*saved.State.MaxCompRecords {
				out.FrozenHits++
			} else {
				out.ActiveHits++
			}
		}
		if i%pointSampleStride == 0 {
			found := uint64(0)
			if m.Found {
				found = 1
			}
			samples = append(samples, pointSample{i, binary.BigEndian.Uint64(q.Key[8:]),
				m.Query, m.Encode, m.Decode, m.Verify, m.Local, m.Proof, m.Response, found})
		}
	}
	out.WindowNS = time.Since(start).Nanoseconds()
	out.Resources = readResources().delta(before)
	runtime.ReadMemStats(&memoryAfter)
	out.GoMemory = queryMemory{memoryAfter.HeapAlloc, memoryAfter.HeapSys,
		memoryAfter.TotalAlloc - memoryBefore.TotalAlloc, memoryAfter.NumGC - memoryBefore.NumGC,
		memoryAfter.PauseTotalNs - memoryBefore.PauseTotalNs}
	out.ReadCacheAfter = e.Stats().ReadCacheUsed
	out.VerifiedQPS = float64(out.VerifiedQueries) / (float64(out.WindowNS) / 1e9)
	out.Histograms = make(map[string]histSummary)
	for i, name := range []string{"query", "encode", "decode", "codec", "verify", "local"} {
		out.Histograms[name] = hist[i].summary()
	}
	out.CPU, err = pointCPUReplay(e, saved, o)
	if err != nil {
		return out, err
	}
	h := sha256.New()
	for i := uint64(0); i < o.Queries; i++ {
		q, _ := requestAt(o.Class, o.Seed, i, saved.Options.Records, saved.State.MaxCompRecords)
		h.Write(q.Key[:])
	}
	out.TraceSHA256 = hex.EncodeToString(h.Sum(nil))
	after, err := datasetMetadata(cfg.Directory)
	if err != nil {
		return out, err
	}
	if after != out.DatasetMetadataSHA256 {
		return out, errors.New("query changed database files")
	}
	if err = e.Close(); err != nil {
		return out, err
	}
	out.SampleFile = o.Output + ".samples.u64le"
	out.SampleCount = len(samples)
	if err = writePointSamples(out.SampleFile, samples); err != nil {
		return out, err
	}
	out.Status = "success"
	return out, nil
}

func pointOutputOutside(directory, output string) error {
	dir, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	dst, err := filepath.Abs(output)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(dir, dst)
	if err != nil || rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("point results must be outside the database")
	}
	return nil
}
func pointClockControl() histSummary {
	h := new(nsHistogram)
	var stamps [5]time.Time
	for i := 0; i < 100000; i++ {
		for j := range stamps {
			stamps[j] = time.Now()
		}
		h.add(uint64(stamps[4].Sub(stamps[0])))
	}
	return h.summary()
}

func cpuTime() int64 {
	var u syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &u)
	return (u.Utime.Sec+u.Stime.Sec)*1e9 + (u.Utime.Usec+u.Stime.Usec)*1000
}
func pointCPUReplay(e *engine.Engine, saved buildResult, o pointOptions) (out pointCPU, err error) {
	out.Queries = min(o.Queries, o.CPUQueries)
	out.VerifyChunkSize = 256
	if out.Queries == 0 {
		return out, nil
	}
	start := cpuTime()
	for i := uint64(0); i < out.Queries; i++ {
		q, _ := requestAt(o.Class, o.Seed, i, saved.Options.Records, saved.State.MaxCompRecords)
		if _, _, _, err = e.Snapshot().ProveGet(q.Key); err != nil {
			return out, err
		}
	}
	out.QueryNSPerRequest = float64(cpuTime()-start) / float64(out.Queries)
	var total int64
	for first := uint64(0); first < out.Queries; {
		n := min(uint64(256), out.Queries-first)
		queries := make([]pointRequest, int(n))
		responses := make([]pointResponse, int(n))
		for j := range queries {
			queries[j], _ = requestAt(o.Class, o.Seed, first+uint64(j), saved.Options.Records, saved.State.MaxCompRecords)
			row, found, p, err := e.Snapshot().ProveGet(queries[j].Key)
			if err != nil {
				return out, err
			}
			frame, _, err := encodePoint(saved.State, row, found, p)
			if err != nil {
				return out, err
			}
			responses[j], err = decodePoint(frame)
			if err != nil {
				return out, err
			}
		}
		start := cpuTime()
		for j, r := range responses {
			if err = (engine.Verifier{}).VerifyGet(saved.State.Root, r.State, queries[j].Key, r.Row, r.Found, r.Proof); err != nil {
				return out, err
			}
		}
		total += cpuTime() - start
		first += n
	}
	out.VerifyNSPerRequest = float64(total) / float64(out.Queries)
	return out, nil
}

func writePointSamples(path string, samples []pointSample) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(f, 64<<10)
	var data [80]byte
	for _, s := range samples {
		for i, n := range [...]uint64{s.Sequence, s.Key, s.Query, s.Encode, s.Decode, s.Verify, s.Local, s.Proof, s.Response, s.Found} {
			binary.LittleEndian.PutUint64(data[i*8:], n)
		}
		if _, err = w.Write(data[:]); err != nil {
			return errors.Join(err, f.Close())
		}
	}
	return errors.Join(w.Flush(), f.Close())
}
