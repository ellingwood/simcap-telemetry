package relay

import (
	"io"
	"sync"
	"sync/atomic"
)

// tapBuffer is the bridge between a byte pump and its out-of-band parser.
// Write never blocks and never errors: when the parser can't keep up the
// bytes are dropped and counted. That torn stream is fine — StreamDecoder
// resyncs on the next object boundary. Read blocks until bytes arrive or
// the buffer is closed.
type tapBuffer struct {
	ch      chan []byte
	rest    []byte
	dropped atomic.Int64

	closeOnce sync.Once
	done      chan struct{}
}

func newTapBuffer() *tapBuffer {
	return &tapBuffer{ch: make(chan []byte, 256), done: make(chan struct{})}
}

func (t *tapBuffer) Write(p []byte) (int, error) {
	cp := make([]byte, len(p))
	copy(cp, p)
	select {
	case t.ch <- cp:
	default:
		t.dropped.Add(int64(len(p)))
	}
	return len(p), nil
}

func (t *tapBuffer) Read(p []byte) (int, error) {
	if len(t.rest) == 0 {
		select {
		case b := <-t.ch:
			t.rest = b
		case <-t.done:
			// Drain anything already buffered before reporting EOF.
			select {
			case b := <-t.ch:
				t.rest = b
			default:
				return 0, io.EOF
			}
		}
	}
	n := copy(p, t.rest)
	t.rest = t.rest[n:]
	return n, nil
}

func (t *tapBuffer) Close() {
	t.closeOnce.Do(func() { close(t.done) })
}

func (t *tapBuffer) Dropped() int64 { return t.dropped.Load() }
