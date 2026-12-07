package logging

import (
	"bytes"
	"fmt"
	"log"
	"strings"
	"sync"
	"testing"
	"time"
)

// lockedBuffer is a bytes.Buffer the flush goroutine and the test can share.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// fiig-bench G6: a buffered log holds info lines for the next flush,
// writes an error with everything before it at once, keeps lines in order
// across goroutines, and the flush func writes what's left.
func TestABufferedLogWritesInBatches(t *testing.T) {
	restore := log.Writer()
	defer log.SetOutput(restore)
	var out lockedBuffer
	l := New(JSON, Info, "svc", "1").WithOutput(&out, nil, func() time.Time { return at })
	flush := l.Buffer()

	l.Log(Info, EventRequest, "fiig: one")
	if out.String() != "" {
		t.Fatalf("an info line was written at once: %q", out.String())
	}
	l.Log(Error, EventLifecycle, "fiig: two")
	if got := out.String(); !strings.Contains(got, `"msg":"one"`) || !strings.Contains(got, `"msg":"two"`) || strings.Index(got, "one") > strings.Index(got, "two") {
		t.Fatalf("an error didn't write itself and what came before, in order: %q", got)
	}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 200 {
				l.Log(Info, EventRequest, fmt.Sprintf("fiig: g%d-%d", g, i))
			}
		}()
	}
	wg.Wait()
	l.Log(Info, EventRequest, "fiig: last")
	flush()
	got := out.String()
	lines := strings.Split(strings.TrimSpace(got), "\n")
	if len(lines) != 2+8*200+1 || !strings.Contains(lines[len(lines)-1], `"msg":"last"`) {
		t.Fatalf("got %d lines ending %q, want %d ending with last", len(lines), lines[len(lines)-1], 2+8*200+1)
	}
	for g := range 8 {
		prev := -1
		for i, line := range lines {
			if strings.Contains(line, fmt.Sprintf(`"msg":"g%d-`, g)) {
				if i < prev {
					t.Fatalf("goroutine %d's lines are out of order", g)
				}
				prev = i
			}
		}
	}
	flush() // a second call does nothing
}

// The timer writes held lines without an error to push them.
func TestABufferedLogFlushesOnItsTimer(t *testing.T) {
	restore := log.Writer()
	defer log.SetOutput(restore)
	var out lockedBuffer
	l := New(JSON, Info, "svc", "1").WithOutput(&out, nil, func() time.Time { return at })
	flush := l.Buffer()
	defer flush()
	l.Log(Info, EventRequest, "fiig: waiting")
	deadline := time.Now().Add(20 * FlushEvery)
	for out.String() == "" && time.Now().Before(deadline) {
		time.Sleep(FlushEvery / 5)
	}
	if !strings.Contains(out.String(), "waiting") {
		t.Fatalf("the line wasn't written within %v", 20*FlushEvery)
	}
}

// The text format goes through the standard log, which Buffer buffers too.
func TestABufferedTextLog(t *testing.T) {
	restore := log.Writer()
	defer log.SetOutput(restore)
	var out lockedBuffer
	log.SetOutput(&out)
	l := New(Text, Info, "svc", "1")
	flush := l.Buffer()
	l.Log(Info, EventRequest, "fiig: held")
	if out.String() != "" {
		t.Fatalf("written at once: %q", out.String())
	}
	flush()
	if !strings.Contains(out.String(), "fiig: held") {
		t.Fatalf("got %q", out.String())
	}
}
