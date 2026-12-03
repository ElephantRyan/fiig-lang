//go:build !race

package runtime

import (
	"encoding/json"
	"flag"
	"os"
	"testing"
)

// ADR 0154 §4: a workload's allocations hardly vary between runs, so they
// are a hard gate, not a trend. testdata/bench.json records each workload's
// allocations per run; a change that raises one fails here, and so does
// one that lowers one, so the gain is recorded and can't be lost later.
// Go seeds map hashing at random, so a workload that builds maps can move
// by an allocation or two between runs: a change within benchSlack of the
// record passes. Either way, rerun with -update-bench and the new number shows in the
// diff. The race detector allocates on its own, so this doesn't run
// under it.

var updateBench = flag.Bool("update-bench", false, "rewrite testdata/bench.json with the allocations measured")

const benchRecord = "testdata/bench.json"

// benchSlack is how far a workload's allocations may move from the record
// and still pass: 0.1% of it, and at least 2.
func benchSlack(recorded int64) int64 {
	return max(2, recorded/1000)
}

func TestWorkloadAllocations(t *testing.T) {
	if testing.Short() {
		t.Skip("runs every workload")
	}
	want := map[string]int64{}
	if data, err := os.ReadFile(benchRecord); err == nil {
		if err := json.Unmarshal(data, &want); err != nil {
			t.Fatalf("%s: %v", benchRecord, err)
		}
	} else if !*updateBench {
		t.Fatalf("%s: %v", benchRecord, err)
	}
	got := map[string]int64{}
	for _, w := range workloads {
		run := w.build(t)
		got[w.name] = int64(testing.AllocsPerRun(1, func() { run.run(t) }))
	}
	if *updateBench {
		data, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(benchRecord, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, w := range workloads {
		recorded, ok := want[w.name]
		switch {
		case !ok:
			t.Errorf("%s: no allocations recorded; run go test ./compiler/runtime -run TestWorkloadAllocations -update-bench", w.name)
		case got[w.name] > recorded+benchSlack(recorded):
			t.Errorf("%s: %d allocations a run, up from %d. If the increase is meant, record it with -update-bench", w.name, got[w.name], recorded)
		case got[w.name] < recorded-benchSlack(recorded):
			t.Errorf("%s: %d allocations a run, down from %d. Record the gain with -update-bench", w.name, got[w.name], recorded)
		}
	}
}
