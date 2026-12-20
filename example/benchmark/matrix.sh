#!/usr/bin/env bash
# Runs the benchmark over the combinations recorded in docs/perf/v3.md and
# prints one RESULT line per run. Before each run it waits, up to 5 minutes,
# until the machine has less than one CPU busy, and adds to the line how
# many were busy (busy_before; "NOT-QUIET" if it never got there).
#
#   example/benchmark/matrix.sh [repeats]   # from the repository root
set -euo pipefail

repeats=${1:-3}
bin=$(mktemp -d)/benchmark
(cd "$(dirname "$0")/.." && go build -o "$bin" ./benchmark)
cpus=$(nproc)

# busy prints how many CPUs were busy over one second.
busy() {
	local a b
	read -ra a </proc/stat
	sleep 1
	read -ra b </proc/stat
	awk -v cpus="$cpus" \
		-v total=$(((b[1] + b[2] + b[3] + b[4] + b[5] + b[6] + b[7] + b[8]) - (a[1] + a[2] + a[3] + a[4] + a[5] + a[6] + a[7] + a[8]))) \
		-v idle=$(((b[4] + b[5]) - (a[4] + a[5]))) \
		'BEGIN { printf "%.2f", cpus * (total - idle) / total }'
}

quiet() {
	local b
	for _ in $(seq 60); do
		b=$(busy)
		if awk -v b="$b" 'BEGIN { exit !(b < 1.0) }'; then
			echo "$b"
			return
		fi
		sleep 4
	done
	echo "$b(NOT-QUIET)"
}

run() {
	for _ in $(seq "$repeats"); do
		q=$(quiet)
		out=$("$bin" -warmup 4s -dur 10s "$@" 2>&1 | grep -E "RESULT|lost contact" | tr "\n" " ")
		echo "$out busy_before=$q"
	done
}

for p in 1 2 4 8 16; do run -procs $p -users 100; done
for u in 10 1000 10000; do
	run -procs 1 -users $u
	run -procs 16 -users $u
done
for p in 1 16; do run -procs $p -users 100 -counter vu; done
for p in 1 2 4 8 16; do run -procs $p -users 100 -counter shared; done
for p in 1 4 16; do
	run -procs $p -users 100 -raw
	run -procs $p -users 100 -raw -counter shared
done
for u in 20000 40000 80000; do run -procs 16 -users $u -sleep 100ms -counter vu; done
