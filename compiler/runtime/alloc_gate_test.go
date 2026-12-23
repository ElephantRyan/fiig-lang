//go:build !race

package runtime

import (
	"encoding/json"
	"flag"
	"os"
	goruntime "runtime"
	"runtime/debug"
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

var updateBench = flag.Bool("update-bench", false, "rewrite testdata/bench.json and testdata/copies.json with what was measured")

const (
	benchRecord  = "testdata/bench.json"
	copiesRecord = "testdata/copies.json"
)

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
	// A collection mid-run empties the runtime's sync.Pools, and refilling
	// them costs allocations the program's steady state doesn't pay, so
	// how much other tests allocated could move the count. With the
	// collector off the pools stay warm and the count is the same each run.
	// A pool also keeps an item per processor that no other processor can
	// take, so a run that moves processors midway allocates again; on one
	// processor it can't move (CI's forms read 20 over its record).
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	defer goruntime.GOMAXPROCS(goruntime.GOMAXPROCS(1))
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

// workloadCopies is a workload's buffer copies in one run: the times a
// growing list or bytes value had to move into a new buffer (ADR 0057 §5).
type workloadCopies struct {
	Bytes int64 `json:"bytes"`
	Lists int64 `json:"lists"`
}

// TestWorkloadCopies gates buffer copies as TestWorkloadAllocations gates
// allocations (PLAN §6 in fiig-bench: a gate on counts, which code layout
// doesn't move). A copy count doesn't depend on map seeding, so it has no
// slack: any change fails until it's recorded with -update-bench.
func TestWorkloadCopies(t *testing.T) {
	if testing.Short() {
		t.Skip("runs every workload")
	}
	want := map[string]workloadCopies{}
	if data, err := os.ReadFile(copiesRecord); err == nil {
		if err := json.Unmarshal(data, &want); err != nil {
			t.Fatalf("%s: %v", copiesRecord, err)
		}
	} else if !*updateBench {
		t.Fatalf("%s: %v", copiesRecord, err)
	}
	got := map[string]workloadCopies{}
	for _, w := range workloads {
		got[w.name] = measureCopies(t, w.build(t))
	}
	if *updateBench {
		data, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(copiesRecord, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, w := range workloads {
		recorded, ok := want[w.name]
		switch {
		case !ok:
			t.Errorf("%s: no copies recorded; run go test ./compiler/runtime -run TestWorkloadCopies -update-bench", w.name)
		case got[w.name] != recorded:
			t.Errorf("%s: %d bytes and %d list copies a run, recorded %d and %d. If the change is meant, record it with -update-bench",
				w.name, got[w.name].Bytes, got[w.name].Lists, recorded.Bytes, recorded.Lists)
		}
	}
}

// measureCopies runs w once to warm it, then counts one run's copies.
func measureCopies(t *testing.T, w workloadRun) workloadCopies {
	w.run(t)
	bytesBefore, listsBefore := bytesCopies.Load(), listCopies.Load()
	w.run(t)
	return workloadCopies{
		Bytes: bytesCopies.Load() - bytesBefore,
		Lists: listCopies.Load() - listsBefore,
	}
}
