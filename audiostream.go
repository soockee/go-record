package record

import (
	"sync"

	"github.com/moutend/go-wca/pkg/wca"
)

// AudioStream carries live audio from one capture to one reader. It holds at
// most one second and drops old audio rather than letting latency build up.
type AudioStream struct {
	mu     sync.Mutex
	buf    []byte
	format wca.WAVEFORMATEX
	once   sync.Once
	done   chan struct{}
	ready  chan struct{}
}

// NewAudioStream creates a new AudioStream
func NewAudioStream() *AudioStream {
	return &AudioStream{
		ready: make(chan struct{}),
		done:  make(chan struct{}),
	}
}

// Start sets the format, allocates the buffer and signals that the stream is
// ready. It must be called once, before Write.
func (s *AudioStream) Start(format wca.WAVEFORMATEX) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.format = format
	s.buf = make([]byte, 0, format.NAvgBytesPerSec)
	close(s.ready)
}

// Format returns the audio format. It is valid once Ready is closed.
func (s *AudioStream) Format() wca.WAVEFORMATEX {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.format
}

// Write appends data, discarding what is buffered if there is no room left.
func (s *AudioStream) Write(data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.buf)+len(data) > cap(s.buf) {
		s.buf = s.buf[:0]
	}
	s.buf = append(s.buf, data...)
}

// Read fills p, whose length must be a whole number of frames, and removes that
// audio from the stream. If less is buffered it returns false and leaves both
// untouched. A reader that falls more than three reads behind skips ahead.
func (s *AudioStream) Read(p []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.buf) < len(p) {
		return false
	}
	start := 0
	if len(s.buf) > 3*len(p) {
		start = len(s.buf) - 2*len(p)
	}
	n := start + copy(p, s.buf[start:])
	s.buf = s.buf[:copy(s.buf, s.buf[n:])]
	return true
}

// Close closes the stream and signals that it is done
func (s *AudioStream) Close() {
	s.once.Do(func() {
		close(s.done)
	})
}

// Done returns a channel that is closed when the stream is closed
func (s *AudioStream) Done() <-chan struct{} {
	return s.done
}

// Ready returns a channel that is closed when the format is set
func (s *AudioStream) Ready() <-chan struct{} {
	return s.ready
}
