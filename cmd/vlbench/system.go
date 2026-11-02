package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

type resources struct {
	UserCPUNS   int64  `json:"user_cpu_ns"`
	SystemCPUNS int64  `json:"system_cpu_ns"`
	MaxRSSKiB   int64  `json:"process_peak_rss_kib"`
	ReadBytes   uint64 `json:"process_read_bytes"`
	WriteBytes  uint64 `json:"process_write_bytes"`
}

func readResources() resources {
	var usage syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	r := resources{
		UserCPUNS:   usage.Utime.Sec*1e9 + usage.Utime.Usec*1000,
		SystemCPUNS: usage.Stime.Sec*1e9 + usage.Stime.Usec*1000, MaxRSSKiB: usage.Maxrss,
	}
	data, _ := os.ReadFile("/proc/self/io")
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		n, _ := strconv.ParseUint(fields[1], 10, 64)
		switch fields[0] {
		case "read_bytes:":
			r.ReadBytes = n
		case "write_bytes:":
			r.WriteBytes = n
		}
	}
	return r
}

func (r resources) delta(before resources) resources {
	r.UserCPUNS -= before.UserCPUNS
	r.SystemCPUNS -= before.SystemCPUNS
	r.ReadBytes -= before.ReadBytes
	r.WriteBytes -= before.WriteBytes
	return r
}

type goMemory struct {
	HeapAllocAtCheckpoint uint64 `json:"heap_alloc_at_checkpoint"`
	HeapSysAtCheckpoint   uint64 `json:"heap_sys_at_checkpoint"`
	TotalAllocatedBytes   uint64 `json:"total_allocated_bytes"`
	GCCycles              uint32 `json:"gc_cycles"`
	GCPauseNS             uint64 `json:"gc_pause_ns"`
}

func memoryDelta(before, after runtime.MemStats) goMemory {
	return goMemory{after.HeapAlloc, after.HeapSys, after.TotalAlloc - before.TotalAlloc,
		after.NumGC - before.NumGC, after.PauseTotalNs - before.PauseTotalNs}
}

type fileSize struct {
	Name           string `json:"name"`
	LogicalBytes   uint64 `json:"logical_bytes"`
	AllocatedBytes uint64 `json:"allocated_bytes"`
}
type storage struct {
	Files          []fileSize `json:"files"`
	TotalBytes     uint64     `json:"total_bytes"`
	AllocatedBytes uint64     `json:"allocated_bytes"`
	VlogBytes      uint64     `json:"vlog_bytes"`
	IndexBytes     uint64     `json:"index_bytes"`
	MetadataBytes  uint64     `json:"metadata_bytes"`
}

func measureStorage(dir string) (out storage, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out, err
	}
	for _, e := range entries {
		info, err := os.Lstat(filepath.Join(dir, e.Name()))
		if err != nil {
			return out, err
		}
		if !info.Mode().IsRegular() {
			return out, fmt.Errorf("unexpected dataset entry %s", e.Name())
		}
		size := uint64(info.Size())
		allocated := uint64(info.Sys().(*syscall.Stat_t).Blocks) * 512
		switch {
		case strings.HasSuffix(e.Name(), ".vlog"):
			out.VlogBytes += size
		case strings.HasSuffix(e.Name(), ".idx"):
			out.IndexBytes += size
		case e.Name() == "dataset.json" || e.Name() == "LOCK":
			out.MetadataBytes += size
		default:
			return out, fmt.Errorf("unexpected dataset file %s", e.Name())
		}
		out.Files = append(out.Files, fileSize{e.Name(), size, allocated})
		out.TotalBytes += size
		out.AllocatedBytes += allocated
	}
	return out, nil
}
