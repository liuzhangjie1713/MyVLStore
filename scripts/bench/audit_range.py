#!/usr/bin/env python3
"""Independent Python audit of E3 domains, histograms, wire bytes and run statistics."""

import argparse
import array
import csv
import hashlib
import json
import math
from pathlib import Path
import statistics
import sys
import tarfile

from audit_point import check_histogram, expected_key, random_at

T95 = {3: 4.302652729696142, 5: 2.7764451051977987}
SEEDS = (17, 29, 43, 71, 101)
SEED_XOR = 0x6A09E667F3BCC909


def expected_range(mode, seed, sequence, n, k, r):
    x = random_at(seed, sequence)
    c = n // k
    if mode.startswith("empty_"):
        key, found = expected_key(
            {"empty_inside": "inside_miss", "empty_gap": "gap_miss",
             "empty_outside": "outside_miss"}[mode], seed, sequence, n, k)
        assert found == 0 and r == 0
        return 0, key, key, 0
    if mode in ("uniform", "frozen"):
        limit = n if mode == "uniform" else c*k
        s = x*(limit-r+1) >> 64
    elif mode == "within":
        s = (x*c >> 64)*k + (random_at(x, 0)*(k-r+1) >> 64)
    elif mode == "cross":
        boundary = 1 + (x*(c-1) >> 64)
        s = boundary*k - 1 - (random_at(x, 0)*(r-1) >> 64)
    elif mode == "aligned":
        s = (x*(c-r//k+1) >> 64)*k
    elif mode == "offset":
        s = (x*(c-r//k) >> 64)*k + k//2
    elif mode == "latest":
        s = n-r
    else:
        raise ValueError(mode)
    assert 0 <= s <= n-r
    if mode in ("frozen", "within", "cross", "aligned", "offset"):
        assert s+r <= c*k
    if mode == "within":
        assert s//k == (s+r-1)//k
    if mode == "cross":
        assert (s+r-1)//k - s//k == 1
    return s, 2*(s+1), 2*(s+r), r


def expected_shape(mode, start, r, n, k):
    if mode.startswith("empty_"):
        return (1 if mode == "empty_inside" else 0), 0
    end = start+r
    frozen = n//k*k
    selected = (end-1)//k - start//k + 1
    full = max(0, min(end//k, n//k) - (start+k-1)//k)
    if n > frozen and start <= frozen and end == n:
        full += 1
    return selected, full


def check_result(result, row):
    q, r = int(row["queries"]), int(row["rows"])
    n, v = int(row["records"]), int(row["value_size"])
    k, seed, mode = result["state"]["MaxCompRecords"], int(row["query_seed"]), row["mode"]
    assert result["status"] == "success" and result["verified_queries"] == q
    assert result["configuration"]["gomaxprocs"] == 4
    assert result["checkpoint_encoded_bytes"] == 307
    assert result["trace_version"] == "splitmix64-counter/range-domains-v1"
    assert bytes(result["state"]["Root"]).hex() == row["root_hex"]
    source = json.loads(Path(result["options"]["Input"]).read_text())
    assert result["state"] == source["state"]
    assert result["options"]["Queries"] == q and result["options"]["Rows"] == r
    assert result["options"]["Mode"] == mode and result["options"]["Seed"] == seed
    assert result["dataset_options"]["Records"] == n
    assert result["dataset_options"]["ValueSize"] == v
    assert result["returned_records"] == q*r == int(row["returned_records"])
    assert int(row["queries"]) >= 1
    for h in result["histograms"].values():
        check_histogram(h, q)
    h = result["histograms"]
    assert set(h) == {"query", "encode", "decode", "codec", "verify", "local"}
    assert math.isclose(h["local"]["mean_ns"], sum(h[p]["mean_ns"] for p in
                        ("query", "encode", "decode", "verify")), rel_tol=1e-11)
    assert math.isclose(h["codec"]["mean_ns"], h["encode"]["mean_ns"] + h["decode"]["mean_ns"],
                        rel_tol=1e-11)
    pb, rb, result_bytes, body = (result[x] for x in
                                ("proof_encoded_bytes", "response_bytes",
                                 "result_encoded_bytes", "body_bytes"))
    assert pb["count"] == rb["count"] == result_bytes["count"] == body["count"] == q
    assert body["sum"] == q*r*v
    assert result_bytes["sum"] == q*(8+20*r)+body["sum"]
    assert rb["sum"] == 321*q+pb["sum"]+result_bytes["sum"]
    seconds = result["window_ns"]/1e9
    for actual, expected in ((result["verified_qps"], q/seconds),
                             (result["verified_records_per_second"], q*r/seconds),
                             (result["verified_body_mib_per_second"], q*r*v/(1<<20)/seconds)):
        assert math.isclose(actual, expected, rel_tol=1e-12, abs_tol=1e-10)
    assert result["window_ns"] >= h["local"]["mean_ns"]*q-1
    assert result["cpu_replay"]["queries"] == min(q, result["options"]["CPUQueries"])
    data = array.array("Q")
    data.frombytes(Path(result["sample_file"]).read_bytes())
    if sys.byteorder != "little":
        data.byteswap()
    stride = max(1, (q+4095)//4096)
    count = (q+stride-1)//stride
    assert result["sample_stride"] == stride
    assert result["sample_count"] == count
    assert len(data) == count*16
    sampled_selected, sampled_full = 0, 0
    for j in range(count):
        (sequence, start, lo, hi, returned, query, encode, decode, verify, local,
         proof, response, result_size, selected, full, body_size) = data[j*16:j*16+16]
        assert sequence == j*stride
        assert (start, lo, hi, returned) == expected_range(mode, seed, sequence, n, k, r)
        assert (selected, full) == expected_shape(mode, start, r, n, k)
        assert local == query+encode+decode+verify
        assert body_size == r*v
        assert result_size == 8+20*r+body_size
        assert response == 321+proof+result_size
        for value, phase in ((query, "query"), (encode, "encode"), (decode, "decode"),
                             (verify, "verify"), (local, "local")):
            assert h[phase]["min_ns"] <= value <= h[phase]["max_ns"]
        assert pb["min"] <= proof <= pb["max"]
        sampled_selected += selected
        sampled_full += full
    if stride == 1:
        assert result["selected_components"]["sum"] == sampled_selected
        assert result["full_components"]["sum"] == sampled_full
    if mode == "within":
        assert result["selected_components"]["sum"] == q
    if mode == "cross":
        assert result["selected_components"]["sum"] == 2*q
    if mode == "aligned":
        assert result["selected_components"]["sum"] == q*r//k
        assert result["full_components"]["sum"] == q*r//k
    if mode == "offset":
        assert result["selected_components"]["sum"] == q*(r//k+1)
        assert result["full_components"]["sum"] == q*(r//k-1)
    return count


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("results", type=Path)
    args = parser.parse_args()
    root = args.results.resolve()
    manifest = json.loads((root/"manifest.json").read_text())
    repeats = manifest["repeats"]
    assert manifest["status"] == "complete" and manifest["completed_runs"] == 30*repeats
    with (root/"raw.csv").open() as file:
        raw = list(csv.DictReader(file))
    with (root/"summary.csv").open() as file:
        summary = list(csv.DictReader(file))
    calibration = json.loads((root/"calibration.json").read_text())
    assert len(raw) == 30*repeats and len(summary) == 30
    groups, paired, requests, records, samples = {}, {}, 0, 0, 0
    for row in raw:
        result = json.loads(Path(row["range_result"]).read_text())
        q, r, n, v = (int(row[x]) for x in ("queries", "rows", "records", "value_size"))
        samples += check_result(result, row)
        assert result["window_ns"] >= 30_000_000_000, row["run_id"]
        assert int(row["query_seed"]) == int(row["dataset_seed"]) ^ SEED_XOR
        assert row["p95_stable"] == str(q >= 1000)
        assert row["p99_stable"] == str(q >= 10000)
        suffix = "nonempty" if r else row["mode"]
        group = f"n{n}-v{v}-r{r}-{suffix}"
        budget = calibration["budgets"][group]
        expected_minimum = 64 if budget["large"] and 1000/budget["min_rate"] > 60 else 1000
        expected_q = max(expected_minimum, math.ceil(budget["max_rate"]*30*1.25))
        assert budget["minimum_queries"] == expected_minimum
        assert q == budget["queries"] == expected_q == manifest["queries_by_comparison_group"][group]
        ident = (row["profile"], n, v, row["mode"], r)
        groups.setdefault(ident, []).append(row)
        pair = (n, v, row["mode"], r, row["repeat"])
        assert paired.setdefault(pair, row["trace_sha256"]) == row["trace_sha256"]
        requests += q
        records += q*r
    for s in summary:
        runs = groups[(s["profile"], int(s["records"]), int(s["value_size"]),
                       s["mode"], int(s["rows"]))]
        assert len(runs) == repeats and {int(r["dataset_seed"]) for r in runs} == set(SEEDS[:repeats])
        assert len({r["queries"] for r in runs}) == 1
        for metric in ("verified_qps", "verified_records_per_second", "local_mean_us",
                       "query_mean_us", "verify_mean_us", "proof_encoded_bytes", "response_bytes"):
            values = [float(r[metric]) for r in runs]
            mean = statistics.mean(values)
            half = T95[repeats]*statistics.stdev(values)/math.sqrt(repeats)
            assert math.isclose(mean, float(s[metric+"_mean"]), rel_tol=1e-12, abs_tol=1e-12)
            assert math.isclose(half, float(s[metric+"_ci95_half"]), rel_tol=1e-12, abs_tol=1e-12)
    repo = Path(__file__).resolve().parents[2]
    for relative, expected in manifest["source_sha256"].items():
        assert hashlib.sha256((repo/relative).read_bytes()).hexdigest() == expected, relative
    revisions = manifest.get("execution_revisions", [])
    for revision in revisions:
        with tarfile.open(root/revision["source_archive"], "r:gz") as archive:
            for relative, expected in revision["source_sha256"].items():
                assert hashlib.sha256(archive.extractfile(relative).read()).hexdigest() == expected
                if relative != "scripts/bench/run_range.py":
                    assert expected == manifest["source_sha256"][relative]
    if revisions:
        amendment = json.loads((root/manifest["repetition_amendment"]).read_text())
        assert amendment["repeats"] == repeats
        previous = json.loads((root/"manifest-before-amendment.json").read_text())
        assert revisions[0]["completed_runs"] == previous["completed_runs"]
        assert revisions[0]["completed_runs"] >= amendment["completed_runs_at_request"]
    audit = dict(status="passed", runs=len(raw), configurations=len(summary),
                 independent_repeats=repeats, confidence_interval_df=repeats-1,
                 verified_queries=requests, returned_records=records,
                 diagnostic_samples_checked=samples, histogram_request_values_checked=requests*6,
                 checks=["six complete histograms per request", "quantiles and mean intervals",
                         "direct local and phase arithmetic", "actual full-response byte accounting",
                         "independent Python range domains and component coverage",
                         "trusted roots from verified write datasets", "paired traces and fixed counts",
                         "preregistered large-result budgets", "independent dataset seeds",
                         "minimum 30-second windows", "run-level 95% t intervals",
                         "measurement source fingerprints and archived scheduler revisions"])
    (root/"audit.json").write_text(json.dumps(audit, indent=2)+"\n")
    print(json.dumps(audit))


if __name__ == "__main__":
    main()
