package bmb

import "VLStore/memtable"

// Shared value storage contracts; file storage lives in disktable.
type ValueStore = memtable.ValueStore
type MemoryValues = memtable.MemoryValues
