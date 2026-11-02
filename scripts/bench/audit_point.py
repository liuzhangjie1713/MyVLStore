#!/usr/bin/env python3
"""Independently audit point histograms, samples, byte accounting, and run statistics."""

import argparse
import array
import csv
import hashlib
import json
import math
from pathlib import Path
import statistics
import sys

MASK = (1 << 64) - 1


def random_at(seed, sequence):
    z = (seed + (sequence + 1) * 0x9E3779B97F4A7C15) & MASK
    z = ((z ^ (z >> 30)) * 0xBF58476D1CE4E5B9) & MASK
    z = ((z ^ (z >> 27)) * 0x94D049BB133111EB) & MASK
    return z ^ (z >> 31)


def expected_key(kind, seed, sequence, n, k):
    x = random_at(seed, sequence)
    frozen = n // k * k
    if kind == "uniform":
        return 2 * ((x * n >> 64) + 1), 1
    if kind == "frozen":
        return 2 * ((x * frozen >> 64) + 1), 1
    if kind == "active":
        return 2 * (frozen + (x * (n - frozen) >> 64) + 1), 1
    if kind == "outside_miss":
        return (1 if x & 1 == 0 else 2 * (n + 1)), 0
    if kind == "gap_miss":
        return 2 * (1 + (x * (n // k - 1) >> 64)) * k + 1, 0
    attempt = 0
    while True:
        i = random_at(x, attempt) * (n - 1) >> 64
        if (i + 1) % k != 0:
            return 2 * (i + 1) + 1, 0
        attempt += 1


def bounds(index):
    if index < 256:
        return index, index
    shift = index // 256 - 1
    lo = (256 + index % 256) << shift
    return lo, min(MASK, ((257 + index % 256) << shift) - 1)


def check_histogram(h, queries):
    assert h["count"] == queries
    assert sum(b["count"] for b in h["bins"]) == queries
    total = 0
    target = [(math.ceil(queries * q), name) for q, name in
              ((.5, "p50_ns"), (.95, "p95_ns"), (.99, "p99_ns"))]
    cursor, lower_sum, upper_sum = 0, 0, 0
    for b in h["bins"]:
        lo, hi = bounds(b["index"])
        lower_sum += max(lo, h["min_ns"]) * b["count"]
        upper_sum += min(hi, h["max_ns"]) * b["count"]
        total += b["count"]
        while cursor < len(target) and total >= target[cursor][0]:
            assert h[target[cursor][1]] == min(hi, h["max_ns"])
            cursor += 1
    assert lower_sum / queries - 1e-6 <= h["mean_ns"] <= upper_sum / queries + 1e-6
    assert h["min_ns"] <= h["p50_ns"] <= h["p95_ns"] <= h["p99_ns"] <= h["max_ns"]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("results", type=Path)
    args = parser.parse_args()
    root = args.results.resolve()
    manifest = json.loads((root / "manifest.json").read_text())
    assert manifest["status"] == "complete" and manifest["completed_runs"] == 50
    with (root / "raw.csv").open() as file:
        raw = list(csv.DictReader(file))
    with (root / "summary.csv").open() as file:
        summary = list(csv.DictReader(file))
    groups, paired = {}, {}
    requests, sample_count = 0, 0
    for row in raw:
        result = json.loads(Path(row["point_result"]).read_text())
        q = int(row["queries"])
        assert result["status"] == "success" and result["verified_queries"] == q
        assert q >= 100000 and result["window_ns"] >= 30_000_000_000
        assert result["configuration"]["gomaxprocs"] == 4
        assert result["checkpoint_encoded_bytes"] == 307
        assert result["cpu_replay"]["queries"] == 100000
        assert bytes(result["state"]["Root"]).hex() == row["root_hex"]
        source = json.loads(Path(result["options"]["Input"]).read_text())
        assert result["state"] == source["state"]
        for h in result["histograms"].values():
            check_histogram(h, q)
        h = result["histograms"]
        assert math.isclose(h["local"]["mean_ns"], sum(h[p]["mean_ns"] for p in
                            ("query", "encode", "decode", "verify")), rel_tol=1e-11)
        assert math.isclose(h["codec"]["mean_ns"], h["encode"]["mean_ns"] + h["decode"]["mean_ns"],
                            rel_tol=1e-11)
        proof, response, record = (result[x] for x in
                                   ("proof_encoded_bytes", "response_bytes", "result_encoded_bytes"))
        assert proof["count"] == response["count"] == record["count"] == q
        assert response["sum"] == proof["sum"] + record["sum"] + 321 * q
        assert math.isclose(result["verified_qps"], q / (result["window_ns"] / 1e9), rel_tol=1e-12)
        kind, n = row["query_class"], int(row["records"])
        seed, k = int(row["query_seed"]), result["state"]["MaxCompRecords"]
        if kind in ("uniform", "frozen", "active"):
            assert result["found_queries"] == q and result["active_hits"] + result["frozen_hits"] == q
        else:
            assert result["found_queries"] == 0
        if kind == "frozen":
            assert result["active_hits"] == 0
        if kind == "active":
            assert result["frozen_hits"] == 0
        data = array.array("Q")
        data.frombytes(Path(result["sample_file"]).read_bytes())
        if sys.byteorder != "little":
            data.byteswap()
        assert len(data) == result["sample_count"] * 10
        assert result["sample_count"] == (q + 1023) // 1024
        for j in range(result["sample_count"]):
            sequence, key, query, encode, decode, verify, local, pb, rb, found = data[j*10:j*10+10]
            assert sequence == j * 1024
            assert (key, found) == expected_key(kind, seed, sequence, n, k)
            assert local == query + encode + decode + verify
            assert rb == 321 + pb + (20 + source["options"]["ValueSize"] if found else 0)
        ident = (row["profile"], n, kind)
        groups.setdefault(ident, []).append(row)
        pair = (n, kind, row["repeat"])
        assert paired.setdefault(pair, row["trace_sha256"]) == row["trace_sha256"]
        requests += q
        sample_count += result["sample_count"]
    for s in summary:
        runs = groups[(s["profile"], int(s["records"]), s["query_class"])]
        assert len(runs) == 5 and len({r["dataset_seed"] for r in runs}) == 5
        assert len({r["queries"] for r in runs}) == 1
        for metric in ("verified_qps", "local_mean_us", "query_mean_us", "verify_mean_us"):
            values = [float(r[metric]) for r in runs]
            mean = statistics.mean(values)
            half = 2.7764451051977987 * statistics.stdev(values) / math.sqrt(5)
            assert math.isclose(mean, float(s[metric + "_mean"]), rel_tol=1e-12)
            assert math.isclose(half, float(s[metric + "_ci95_half"]), rel_tol=1e-12)
    for relative, expected in manifest["source_sha256"].items():
        assert hashlib.sha256(Path(relative).read_bytes()).hexdigest() == expected, relative
    audit = dict(status="passed", runs=len(raw), configurations=len(summary), verified_queries=requests,
                 diagnostic_samples_checked=sample_count, histogram_request_values_checked=requests*6,
                 checks=["six complete histograms per request", "quantile upper bounds and mean intervals",
                         "direct local and stage arithmetic", "binary byte accounting",
                         "sampled keys against independent Python generator", "found/miss domains",
                         "trusted source roots", "paired traces and fixed counts",
                         "five independent seeds", "minimum 30-second windows", "95% t intervals",
                         "measurement source fingerprints"])
    (root / "audit.json").write_text(json.dumps(audit, indent=2) + "\n")
    print(json.dumps(audit))


if __name__ == "__main__":
    main()
