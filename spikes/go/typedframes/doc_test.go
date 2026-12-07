// Package typedframes is ADR 0161's spike: the shapes a compiled `while`
// loop could take, timed on ADR 0154's `while` workload (10 million
// iterations of `sum = sum + i % 7; i = i + 1`) with its overflow and
// division faults kept. Compare with compiler/runtime's BenchmarkWhile,
// today's engine:
//
//	go test -bench . -benchtime 20x -count 3
//	go test ../../../compiler/runtime -run XXX -bench While -benchtime 10x -count 3
package typedframes
