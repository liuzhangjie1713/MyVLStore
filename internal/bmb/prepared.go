package bmb

// PreparedBatch holds one component-local part of a logical engine batch.
// Fields are private so RestorePrepared accepts only hashes computed here.
// Hash must finish before RestorePrepared; the engine owns that synchronization.
type PreparedBatch struct {
	records     []Record
	entries     []Entry
	algorithm   Algorithm
	hashed      bool
	slots       []Digest
	authWorkers int
	leafFirst   int
	leafHashes  []fullLeafHashes
	batchSHA256 bool
}

func NewPreparedBatch(rows []Record, algorithm Algorithm) *PreparedBatch {
	p := &PreparedBatch{records: make([]Record, len(rows)), entries: make([]Entry, len(rows)), algorithm: algorithm}
	for i, row := range rows {
		p.records[i] = Record{Key: row.Key, Value: append([]byte(nil), row.Value...)}
		p.entries[i].Key = row.Key
	}
	return p
}

// Records returns stable, read-only input for the paired synchronous log write.
// A borrowed batch remains valid only until Release.
func (p *PreparedBatch) Records() []Record { return p.records }

func (p *PreparedBatch) Hash(workers int) {
	p.batchSHA256 = hashRecordsWithSlots(p.records, p.entries, p.slots, hashing{p.algorithm}, workers, p.leafFirst, p.leafHashes)
	p.hashed = true
}

// ResetBorrowed is for a synchronous engine call: input is immutable until
// Hash, log writes and RestorePrepared all finish. No body is retained by Views.
func (p *PreparedBatch) ResetBorrowed(rows []Record, algorithm Algorithm) {
	p.records, p.algorithm, p.hashed = rows, algorithm, false
	p.authWorkers, p.batchSHA256 = 0, false
	p.slots = p.slots[:0]
	p.leafFirst, p.leafHashes = 0, p.leafHashes[:0]
	if cap(p.entries) < len(rows) {
		p.entries = make([]Entry, len(rows))
	} else {
		p.entries = p.entries[:len(rows)]
	}
	for i, row := range rows {
		p.entries[i].Key = row.Key
	}
}

// Release drops caller references and bounds cached metadata to 1MiB.
func (p *PreparedBatch) Release() {
	p.records, p.hashed = nil, false
	p.authWorkers, p.batchSHA256 = 0, false
	p.leafFirst, p.leafHashes = 0, p.leafHashes[:0]
	if cap(p.slots) > (1<<20)/32 {
		p.slots = nil
	} else {
		p.slots = p.slots[:0]
	}
	if cap(p.entries) > (1<<20)/64 {
		p.entries = nil
	} else {
		p.entries = p.entries[:0]
	}
}

func firstFullLeaf(recordCount uint64) int {
	return (Capacity - int(recordCount%Capacity)) % Capacity
}

// EnableLeafPrehash lets Hash compute the interior digests of independent full
// leaves while the log is being written. The old tail still needs its Page.
// Call after EnableAuthentication and before Hash.
func (p *PreparedBatch) EnableLeafPrehash(recordCount uint64) {
	const maxPrehashedLeaves = 1024 // less than 1 MiB of retained scratch
	p.leafFirst = firstFullLeaf(recordCount)
	p.leafHashes = p.leafHashes[:0]
	full := (len(p.entries) - p.leafFirst) / Capacity
	if p.authWorkers == 0 || full < minParallelFullLeaves {
		return
	}
	full = min(full, maxPrehashedLeaves)
	if cap(p.leafHashes) < full {
		p.leafHashes = make([]fullLeafHashes, full)
	} else {
		p.leafHashes = p.leafHashes[:full]
	}
}

// EnableAuthentication prepares slot hashes in the same tasks as body hashes.
// Call before Hash; independent full leaf pages then share this worker budget.
func (p *PreparedBatch) EnableAuthentication(workers int) {
	p.authWorkers = max(1, workers)
	if cap(p.slots) < len(p.entries) {
		p.slots = make([]Digest, len(p.entries))
	} else {
		p.slots = p.slots[:len(p.entries)]
	}
}
