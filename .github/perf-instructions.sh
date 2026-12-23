#!/usr/bin/env bash
# fiig-bench PLAN §6: the interpreter's workloads, counted in instructions
# on this commit and on BASE. Wall time swings with where the linker puts
# hot functions (ADR 0154's results saw `while` move 7% between builds of
# the same code); an instruction count doesn't. Cachegrind counts them in
# software, so this needs no hardware counters, which hosted CI machines
# don't expose. A workload that runs more than PERF_INSN_LIMIT percent (2)
# more instructions an iteration than the base fails the job.
#
#   .github/perf-instructions.sh <base commit or directory>
#
# PERF_BENCH names the workloads (every one).
set -euo pipefail

base=${1:?usage: perf-instructions.sh <base commit or directory>}
limit=${PERF_INSN_LIMIT:-2}
names=${PERF_BENCH:-'Bytes Build Records Murmur2 Calls Parse While Json Floats Enums Forms'}
work=$(mktemp -d)
trap 'git worktree remove --force "$work/base" >/dev/null 2>&1 || true; rm -rf "$work"' EXIT

if [ -d "$base" ]; then
	basedir=$(cd "$base" && pwd)
else
	git worktree add --detach "$work/base" "$base" >/dev/null
	basedir=$work/base
fi
(cd "$basedir" && go test -c -o "$work/base.test" ./compiler/runtime)
go test -c -o "$work/head.test" ./compiler/runtime

# instructions prints the instructions one run of the test binary $1
# executes for benchmark $2 at $3 iterations, run from directory $4.
instructions() {
	(cd "$4" && GOGC=off GOMAXPROCS=1 valgrind --tool=cachegrind --cache-sim=no \
		--cachegrind-out-file=/dev/null "$1" -test.run '^$' -test.bench "^Benchmark$2\$" \
		-test.benchtime "$3x" 2>&1 >/dev/null) |
		awk '/I *refs:/ { gsub(",", "", $NF); print $NF }'
}

# perIteration is the instructions of one iteration: runs that differ only
# in their iterations, so setup (parsing, checking, the test binary's
# start) cancels out. A run varies by a few hundred thousand instructions
# (Go seeds map hashing at random), so the iterations are chosen to make
# the difference about a billion, which a small workload like `json` needs.
perIteration() {
	local one two n many
	one=$(instructions "$1" "$2" 1 "$3")
	two=$(instructions "$1" "$2" 2 "$3")
	n=$((1000000000 / (two - one + 1) + 1))
	[ "$n" -lt 2 ] && n=2
	[ "$n" -gt 2000 ] && n=2000
	if [ "$n" -eq 2 ]; then
		echo $((two - one))
		return
	fi
	many=$(instructions "$1" "$2" "$((n + 1))" "$3")
	echo $(((many - one) / n))
}

printf '%-10s %14s %14s %8s\n' workload base head change
slower=0
for name in $names; do
	b=$(perIteration "$work/base.test" "$name" "$basedir/compiler/runtime")
	h=$(perIteration "$work/head.test" "$name" compiler/runtime)
	change=$(awk -v b="$b" -v h="$h" 'BEGIN { printf "%+.2f", (h - b) * 100 / b }')
	printf '%-10s %14d %14d %7s%%\n' "$name" "$b" "$h" "$change"
	if awk -v c="$change" -v l="$limit" 'BEGIN { exit !(c > l) }'; then
		echo "$name runs $change% more instructions than the base" >&2
		slower=1
	fi
done
exit "$slower"
