package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"runtime"
	"time"

	"VLStore/engine"
	"VLStore/model"
)

const rangeTraceVersion = "splitmix64-counter/range-domains-v1"

type rangeOptions struct {
	Input, Output, Mode                     string
	Rows, Queries, Warmup, Seed, CPUQueries uint64
}
type rangeRequest struct {
	Lo, Hi       model.Key
	Start, Count uint64
}

func rangeAt(mode string, seed, sequence, n, k, r uint64) (out rangeRequest, err error) {
	if n == 0 || k == 0 {
		return out, errors.New("empty range dataset")
	}
	x := traceRandom(seed, sequence)
	frozen := n / k * k
	var start uint64
	switch mode {
	case "empty_inside", "empty_gap", "empty_outside":
		if r != 0 {
			return out, errors.New("empty range modes require rows=0")
		}
		class := map[string]string{"empty_inside": "inside_miss", "empty_gap": "gap_miss", "empty_outside": "outside_miss"}[mode]
		q, err := requestAt(class, seed, sequence, n, k)
		return rangeRequest{Lo: q.Key, Hi: q.Key}, err
	case "uniform", "frozen":
		limit := n
		if mode == "frozen" {
			limit = frozen
		}
		if r == 0 || r > limit {
			return out, errors.New("range length outside domain")
		}
		start = traceIndex(x, limit-r+1)
	case "within":
		if r == 0 || r > k || frozen == 0 {
			return out, errors.New("invalid within-component range")
		}
		component := traceIndex(x, n/k)
		offset := traceIndex(traceRandom(x, 0), k-r+1)
		start = component*k + offset
	case "cross":
		if r < 2 || r > k || n/k < 2 {
			return out, errors.New("invalid cross-component range")
		}
		boundary := 1 + traceIndex(x, n/k-1)
		left := 1 + traceIndex(traceRandom(x, 0), r-1)
		start = boundary*k - left
	case "aligned", "offset":
		if r == 0 || r%k != 0 {
			return out, errors.New("coverage range must be a multiple of K")
		}
		components := r / k
		available := n / k
		if mode == "offset" {
			if components >= available {
				return out, errors.New("insufficient frozen components")
			}
			start = traceIndex(x, available-components)*k + k/2
		} else {
			if components > available {
				return out, errors.New("insufficient frozen components")
			}
			start = traceIndex(x, available-components+1) * k
		}
	case "latest":
		if r == 0 || r > n {
			return out, errors.New("invalid latest range")
		}
		start = n - r
	default:
		return out, fmt.Errorf("unknown range mode %q", mode)
	}
	return rangeRequest{Lo: key(start), Hi: key(start + r - 1), Start: start, Count: r}, nil
}

type rangeResult struct {
	Schema                          int                    `json:"schema"`
	Status                          string                 `json:"status"`
	Error                           string                 `json:"error,omitempty"`
	StartedUTC                      string                 `json:"started_utc"`
	Options                         rangeOptions           `json:"options"`
	DatasetOptions                  options                `json:"dataset_options"`
	Configuration                   configuration          `json:"configuration"`
	State                           engine.State           `json:"state"`
	TraceVersion                    string                 `json:"trace_version"`
	TraceSHA256                     string                 `json:"trace_sha256"`
	DatasetMetadataSHA256           string                 `json:"dataset_metadata_sha256"`
	OpenNS                          int64                  `json:"open_ns"`
	WindowNS                        int64                  `json:"window_ns"`
	VerifiedQueries                 uint64                 `json:"verified_queries"`
	ReturnedRecords                 uint64                 `json:"returned_records"`
	VerifiedQPS                     float64                `json:"verified_qps"`
	VerifiedRecordsPerS             float64                `json:"verified_records_per_second"`
	VerifiedBodyMiBPerS             float64                `json:"verified_body_mib_per_second"`
	Histograms                      map[string]histSummary `json:"histograms"`
	ProofPayloadBytes               byteSummary            `json:"proof_payload_bytes"`
	ProofEncodedBytes               byteSummary            `json:"proof_encoded_bytes"`
	ResultEncodedBytes              byteSummary            `json:"result_encoded_bytes"`
	ResponseBytes                   byteSummary            `json:"response_bytes"`
	BodyBytes                       byteSummary            `json:"body_bytes"`
	SelectedComponents              byteSummary            `json:"selected_components"`
	FullComponents                  byteSummary            `json:"full_components"`
	ActiveRecords                   byteSummary            `json:"active_records"`
	CheckpointEncodedBytes          int                    `json:"checkpoint_encoded_bytes"`
	Resources                       resources              `json:"resources"`
	GoMemory                        queryMemory            `json:"go_memory"`
	ReadCacheBefore, ReadCacheAfter uint64
	SampleFile                      string      `json:"sample_file"`
	SampleStride                    uint64      `json:"sample_stride"`
	SampleCount                     int         `json:"sample_count"`
	CPU                             pointCPU    `json:"cpu_replay"`
	ClockChainBaseline              histSummary `json:"clock_chain_baseline"`
}
type rangeMetric struct {
	pointMetric
	Rows, Components, Full, ActiveRows, Body uint64
}
type rangeSample struct {
	Sequence, Start, Lo, Hi, Rows, Query, Encode, Decode, Verify, Local, Proof, Response, Result, Components, Full, Body uint64
}

func executeRange(e *engine.Engine, trusted model.Digest, q rangeRequest, valueSize int) (m rangeMetric, err error) {
	start := time.Now()
	s := e.Snapshot()
	rows, p, err := s.ProveRange(q.Lo, q.Hi)
	queried := time.Now()
	if err != nil {
		return m, err
	}
	frame, proofBytes, resultBytes, err := encodeRange(s.State(), rows, p)
	encoded := time.Now()
	if err != nil {
		return m, err
	}
	response, err := decodeRange(frame)
	decoded := time.Now()
	if err != nil {
		return m, err
	}
	err = (engine.Verifier{}).VerifyRange(trusted, response.State, q.Lo, q.Hi, response.Rows, response.Proof)
	verified := time.Now()
	if err != nil {
		return m, err
	}
	if uint64(len(response.Rows)) != q.Count {
		return m, errors.New("wrong range result count")
	}
	if q.Count > 0 && (response.Rows[0].Key != key(q.Start) || response.Rows[len(response.Rows)-1].Key != key(q.Start+q.Count-1)) {
		return m, errors.New("range result disagrees with interval oracle")
	}
	body := uint64(resultBytes) - 8 - 20*q.Count
	if body != q.Count*uint64(valueSize) {
		return m, errors.New("wrong range body byte count")
	}
	m.pointMetric = pointMetric{Query: uint64(queried.Sub(start)), Encode: uint64(encoded.Sub(queried)),
		Decode: uint64(decoded.Sub(encoded)), Verify: uint64(verified.Sub(decoded)),
		Local: uint64(verified.Sub(start)), Proof: uint64(proofBytes), Payload: uint64(p.PayloadBytes()),
		Response: uint64(len(frame)), Result: uint64(resultBytes)}
	m.Rows, m.Body = q.Count, body
	if p.Frozen != nil {
		m.Components = uint64(len(p.Frozen.Parts))
		for _, part := range p.Frozen.Parts {
			if part.Result.Proof == nil {
				m.Full++
			}
		}
	}
	if p.Active != nil {
		m.Components++
		m.ActiveRows = p.Active.RowCount
		if p.Active.Proof == nil {
			m.Full++
		}
	}
	return m, nil
}

func rangeQuery(o rangeOptions) (out rangeResult, err error) {
	out = rangeResult{Schema: 1, Status: "failed", Options: o, StartedUTC: time.Now().UTC().Format(time.RFC3339Nano),
		TraceVersion: rangeTraceVersion, CheckpointEncodedBytes: globalStateWireBytes}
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
	if _, err = rangeAt(o.Mode, o.Seed, 0, saved.Options.Records, saved.State.MaxCompRecords, o.Rows); err != nil {
		return out, err
	}
	out.ClockChainBaseline = pointClockControl()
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
		return out, errors.New("range reopen changed checkpoint")
	}
	for i := uint64(0); i < o.Warmup; i++ {
		q, _ := rangeAt(o.Mode, o.Seed^0xd1b54a32d192ed03, i, saved.Options.Records, saved.State.MaxCompRecords, o.Rows)
		if _, err = executeRange(e, saved.State.Root, q, saved.Options.ValueSize); err != nil {
			return out, err
		}
	}
	hist := make([]nsHistogram, 6)
	out.SampleStride = max(uint64(1), (o.Queries+4095)/4096)
	samples := make([]rangeSample, 0, (o.Queries+out.SampleStride-1)/out.SampleStride)
	out.ReadCacheBefore = e.Stats().ReadCacheUsed
	var memBefore, memAfter runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	before := readResources()
	start = time.Now()
	for i := uint64(0); i < o.Queries; i++ {
		q, _ := rangeAt(o.Mode, o.Seed, i, saved.Options.Records, saved.State.MaxCompRecords, o.Rows)
		m, queryErr := executeRange(e, saved.State.Root, q, saved.Options.ValueSize)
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
		out.ResultEncodedBytes.add(m.Result)
		out.ResponseBytes.add(m.Response)
		out.BodyBytes.add(m.Body)
		out.SelectedComponents.add(m.Components)
		out.FullComponents.add(m.Full)
		out.ActiveRecords.add(m.ActiveRows)
		out.VerifiedQueries++
		out.ReturnedRecords += m.Rows
		if i%out.SampleStride == 0 {
			samples = append(samples, rangeSample{i, q.Start, binary.BigEndian.Uint64(q.Lo[8:]), binary.BigEndian.Uint64(q.Hi[8:]),
				m.Rows, m.Query, m.Encode, m.Decode, m.Verify, m.Local, m.Proof, m.Response, m.Result, m.Components, m.Full, m.Body})
		}
	}
	out.WindowNS = time.Since(start).Nanoseconds()
	out.Resources = readResources().delta(before)
	runtime.ReadMemStats(&memAfter)
	out.GoMemory = queryMemory{memAfter.HeapAlloc, memAfter.HeapSys, memAfter.TotalAlloc - memBefore.TotalAlloc,
		memAfter.NumGC - memBefore.NumGC, memAfter.PauseTotalNs - memBefore.PauseTotalNs}
	out.ReadCacheAfter = e.Stats().ReadCacheUsed
	seconds := float64(out.WindowNS) / 1e9
	out.VerifiedQPS = float64(out.VerifiedQueries) / seconds
	out.VerifiedRecordsPerS = float64(out.ReturnedRecords) / seconds
	out.VerifiedBodyMiBPerS = float64(out.BodyBytes.Sum) / (1 << 20) / seconds
	out.Histograms = make(map[string]histSummary)
	for i, name := range []string{"query", "encode", "decode", "codec", "verify", "local"} {
		out.Histograms[name] = hist[i].summary()
	}
	out.CPU, err = rangeCPUReplay(e, saved, o)
	if err != nil {
		return out, err
	}
	h := sha256.New()
	var count [8]byte
	for i := uint64(0); i < o.Queries; i++ {
		q, _ := rangeAt(o.Mode, o.Seed, i, saved.Options.Records, saved.State.MaxCompRecords, o.Rows)
		h.Write(q.Lo[:])
		h.Write(q.Hi[:])
		binary.BigEndian.PutUint64(count[:], q.Count)
		h.Write(count[:])
	}
	out.TraceSHA256 = hex.EncodeToString(h.Sum(nil))
	meta, err := datasetMetadata(cfg.Directory)
	if err != nil {
		return out, err
	}
	if meta != out.DatasetMetadataSHA256 {
		return out, errors.New("range query changed database files")
	}
	if err = e.Close(); err != nil {
		return out, err
	}
	out.SampleFile = o.Output + ".samples.u64le"
	out.SampleCount = len(samples)
	if err = writeRangeSamples(out.SampleFile, samples); err != nil {
		return out, err
	}
	out.Status = "success"
	return out, nil
}

func rangeCPUReplay(e *engine.Engine, saved buildResult, o rangeOptions) (out pointCPU, err error) {
	out.Queries = min(o.Queries, o.CPUQueries)
	estimatedBytes := max(uint64(1), o.Rows*uint64(20+saved.Options.ValueSize))
	out.VerifyChunkSize = int(max(uint64(1), min(uint64(256), (2<<20)/estimatedBytes)))
	if out.Queries == 0 {
		return out, nil
	}
	start := cpuTime()
	for i := uint64(0); i < out.Queries; i++ {
		q, _ := rangeAt(o.Mode, o.Seed, i, saved.Options.Records, saved.State.MaxCompRecords, o.Rows)
		if _, _, err = e.Snapshot().ProveRange(q.Lo, q.Hi); err != nil {
			return out, err
		}
	}
	out.QueryNSPerRequest = float64(cpuTime()-start) / float64(out.Queries)
	var total int64
	for first := uint64(0); first < out.Queries; {
		n := min(uint64(out.VerifyChunkSize), out.Queries-first)
		queries := make([]rangeRequest, int(n))
		responses := make([]rangeResponse, int(n))
		for j := range queries {
			queries[j], _ = rangeAt(o.Mode, o.Seed, first+uint64(j), saved.Options.Records, saved.State.MaxCompRecords, o.Rows)
			q := queries[j]
			rows, p, err := e.Snapshot().ProveRange(q.Lo, q.Hi)
			if err != nil {
				return out, err
			}
			frame, _, _, err := encodeRange(saved.State, rows, p)
			if err != nil {
				return out, err
			}
			responses[j], err = decodeRange(frame)
			if err != nil {
				return out, err
			}
		}
		start := cpuTime()
		for j, r := range responses {
			q := queries[j]
			if err = (engine.Verifier{}).VerifyRange(saved.State.Root, r.State, q.Lo, q.Hi, r.Rows, r.Proof); err != nil {
				return out, err
			}
		}
		total += cpuTime() - start
		first += n
	}
	out.VerifyNSPerRequest = float64(total) / float64(out.Queries)
	return out, nil
}

func writeRangeSamples(path string, samples []rangeSample) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(f, 64<<10)
	var data [128]byte
	for _, s := range samples {
		values := [...]uint64{s.Sequence, s.Start, s.Lo, s.Hi, s.Rows, s.Query, s.Encode, s.Decode, s.Verify, s.Local,
			s.Proof, s.Response, s.Result, s.Components, s.Full, s.Body}
		for i, n := range values {
			binary.LittleEndian.PutUint64(data[i*8:], n)
		}
		if _, err = w.Write(data[:]); err != nil {
			return errors.Join(err, f.Close())
		}
	}
	return errors.Join(w.Flush(), f.Close())
}
