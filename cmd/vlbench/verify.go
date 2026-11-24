package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"VLStore/engine"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

type verifyResult struct {
	Status          string   `json:"status"`
	Error           string   `json:"error,omitempty"`
	VerifiedRecords uint64   `json:"verified_records"`
	Chunks          uint64   `json:"chunks"`
	OpenNS          int64    `json:"open_ns"`
	VerifyNS        int64    `json:"verify_ns"`
	ContentSHA256   string   `json:"content_sha256"`
	RootHex         string   `json:"root_hex"`
	MainRoots       []string `json:"component_main_roots,omitempty"`
}

func verify(input string) (out verifyResult, err error) {
	out.Status = "failed"
	defer func() {
		if err != nil {
			out.Status, out.Error = "failed", err.Error()
		}
	}()
	data, err := os.ReadFile(input)
	if err != nil {
		return out, err
	}
	var saved buildResult
	if err = json.Unmarshal(data, &saved); err != nil {
		return out, err
	}
	if saved.Status != "success" || saved.InputVersion != inputVersion {
		return out, errors.New("trusted build manifest is not valid for verification")
	}
	cfg, err := engineConfig(saved.Options)
	if err != nil {
		return out, err
	}
	cfg.CreateIfMissing, cfg.ErrorIfExists, cfg.ReadOnly = false, false, true
	cfg.ExpectedRoot = &saved.State.Root
	started := time.Now()
	e, err := engine.Open(cfg)
	out.OpenNS = time.Since(started).Nanoseconds()
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, e.Close()) }()
	if e.State() != saved.State {
		return out, errors.New("reopen changed the trusted checkpoint")
	}
	out.RootHex = saved.RootHex
	snapshot := e.Snapshot()
	for _, component := range e.Components() {
		state, ok := component.View.Checkpoint().(bmbtree.State)
		if !ok {
			return out, errors.New("expected BMB checkpoint")
		}
		out.MainRoots = append(out.MainRoots, hex.EncodeToString(state.MainRoot[:]))
	}
	verifier := engine.Verifier{}
	expected := make([]byte, saved.Options.ValueSize)
	digest := sha256.New()
	var header [model.RecordHeaderBytes]byte
	started = time.Now()
	for first := uint64(0); first < saved.Options.Records; {
		end := min(saved.Options.Records, first+4096)
		lo, hi := key(first), key(end-1)
		rows, proof, err := snapshot.ProveRange(lo, hi)
		if err != nil {
			return out, err
		}
		if len(rows) != int(end-first) {
			return out, errors.New("wrong replayed row count")
		}
		if err := verifier.VerifyRange(saved.State.Root, saved.State, lo, hi, rows, proof); err != nil {
			return out, err
		}
		for i, row := range rows {
			index := first + uint64(i)
			fillValue(expected, index, saved.Options.Seed)
			if row.Key != key(index) || !bytes.Equal(row.Value, expected) {
				return out, fmt.Errorf("oracle mismatch at record %d", index)
			}
			model.EncodeRecordHeader(header[:], row)
			digest.Write(header[:])
			digest.Write(row.Value)
		}
		out.VerifiedRecords += uint64(len(rows))
		out.Chunks++
		first = end
	}
	out.VerifyNS = time.Since(started).Nanoseconds()
	out.ContentSHA256 = hex.EncodeToString(digest.Sum(nil))
	if err = e.Close(); err != nil {
		return out, err
	}
	out.Status = "success"
	return out, nil
}
