package logging

import (
	"io"
	"log"
	"sync"
	"time"
)

// FlushEvery and flushAt are when a buffered log writes what it holds: on
// a timer, or as soon as it holds this many bytes.
const (
	FlushEvery = 50 * time.Millisecond
	flushAt    = 32 << 10
)

// lineBuffer gathers whole lines and writes them in batches, so a request
// doesn't wait on a write to stdout or stderr, which in a container is a
// pipe the logging driver drains (fiig-bench G6). Lines keep their order:
// a flush takes the buffer and writes it under writing, and the next flush
// waits for that write.
type lineBuffer struct {
	w       io.Writer
	writing sync.Mutex
	mu      sync.Mutex
	buf     []byte
}

func (b *lineBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	b.buf = append(b.buf, p...)
	full := len(b.buf) >= flushAt
	b.mu.Unlock()
	if full {
		b.flush()
	}
	return len(p), nil
}

func (b *lineBuffer) flush() {
	b.writing.Lock()
	defer b.writing.Unlock()
	b.mu.Lock()
	out := b.buf
	b.buf = nil
	b.mu.Unlock()
	if len(out) > 0 {
		b.w.Write(out)
	}
}

// Buffer makes l write its lines in batches, every FlushEvery or every
// 32 KB, rather than one write per line (ADR 0150, amended). An error or a
// fault, and everything before it, is written at once, so a line that
// explains an exit is never lost. The standard log, which the text format
// and the runtime's own messages use, is buffered with it, so lines keep
// one order. The returned func writes what's left and stops the timer;
// call it before exiting. A nil l, or one that is already buffered, is
// returned unchanged with a func that does nothing.
func (l *Logger) Buffer() (flush func()) {
	if l == nil || l.flush != nil {
		return func() {}
	}
	var bufs []*lineBuffer
	if l.w != nil {
		out := &lineBuffer{w: l.w}
		l.w = out
		bufs = append(bufs, out)
	}
	errOut := &lineBuffer{w: log.Writer()}
	log.SetOutput(errOut)
	bufs = append(bufs, errOut)
	l.flush = func() {
		for _, b := range bufs {
			b.flush()
		}
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(FlushEvery)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				l.flush()
			case <-stop:
				return
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stop)
			<-done
			l.flush()
		})
	}
}
