#!/usr/bin/env bash
# ADR 0154 §4: the interpreter's workloads, timed on this commit and on
# BASE on the same machine, interleaved so a busy moment slows both, and
# compared with benchstat. A workload more than 10% slower, where benchstat
# says the difference is real (p < 0.05), fails the job.
#
#   .github/perf-compare.sh <base commit>
#
# PERF_RUNS sets the runs of each (10), PERF_LIMIT the percentage that
# fails (10), and PERF_BENCH which benchmarks run (every workload).
set -euo pipefail

base=${1:?usage: perf-compare.sh <base commit>}
runs=${PERF_RUNS:-10}
limit=${PERF_LIMIT:-10}
bench=${PERF_BENCH:-'^Benchmark(Bytes|Build|Records|Murmur2|Calls|Parse|While|Json|Floats|Enums|Forms)$'}
work=$(mktemp -d)
trap 'git worktree remove --force "$work/base" >/dev/null 2>&1 || true; rm -rf "$work"' EXIT

git worktree add --detach "$work/base" "$base" >/dev/null
(cd "$work/base" && go test -c -o "$work/base.test" ./compiler/runtime)
go test -c -o "$work/head.test" ./compiler/runtime

# Each binary runs from its own package directory, as go test would, so
# the workloads that read source files find them.
for i in $(seq "$runs"); do
	(cd "$work/base/compiler/runtime" && "$work/base.test" -test.run '^$' -test.bench "$bench" -test.benchtime 3x -test.benchmem >>"$work/base.txt")
	(cd compiler/runtime && "$work/head.test" -test.run '^$' -test.bench "$bench" -test.benchtime 3x -test.benchmem >>"$work/head.txt")
done

go run golang.org/x/perf/cmd/benchstat@latest "$work/base.txt" "$work/head.txt"

# In benchstat's CSV, a row of the sec/op table reads
#   While-4,0.5196,1%,0.6119,2%,+17.76%,p=0.000 n=10
# with "~" in place of the change when it isn't significant.
go run golang.org/x/perf/cmd/benchstat@latest -format csv "$work/base.txt" "$work/head.txt" 2>/dev/null |
	awk -F, -v limit="$limit" '
		/sec\/op/ { timing = 1; next }
		/^$/ || /B\/op/ || /allocs\/op/ || /MB\/s|B\/s/ { timing = 0 }
		timing && $6 ~ /^\+[0-9.]+%$/ {
			change = substr($6, 2, length($6) - 2) + 0
			if (change > limit) {
				printf "%s is %s slower than the base\n", $1, $6
				slower = 1
			}
		}
		END { exit slower }
	'
