package record

import (
	"bytes"
	"math"
	"slices"
	"testing"

	"github.com/moutend/go-wca/pkg/wca"
)

func newTestStream(size uint32) *AudioStream {
	s := NewAudioStream()
	s.Start(wca.WAVEFORMATEX{NAvgBytesPerSec: size})
	return s
}

func TestReadConsumesInOrder(t *testing.T) {
	s := newTestStream(16)
	s.Write([]byte{1, 2, 3})
	s.Write([]byte{4, 5})
	p := make([]byte, 2)
	for _, want := range [][]byte{{1, 2}, {3, 4}} {
		if !s.Read(p) || !bytes.Equal(p, want) {
			t.Fatalf("got %v, want %v", p, want)
		}
	}
	// One byte is left: a short read must neither touch p nor lose the byte.
	if s.Read(p) || !bytes.Equal(p, []byte{3, 4}) {
		t.Fatalf("short read changed p to %v", p)
	}
	s.Write([]byte{6})
	if !s.Read(p) || !bytes.Equal(p, []byte{5, 6}) {
		t.Fatalf("got %v, want [5 6]", p)
	}
}

func TestReadSkipsBacklog(t *testing.T) {
	s := newTestStream(16)
	s.Write([]byte{1, 2, 3, 4, 5, 6, 7, 8})
	p := make([]byte, 2)
	if !s.Read(p) || !bytes.Equal(p, []byte{5, 6}) {
		t.Fatalf("got %v, want [5 6]", p)
	}
}

func TestWriteStaysBounded(t *testing.T) {
	s := newTestStream(4)
	s.Write([]byte{1, 2, 3})
	s.Write([]byte{4, 5})
	p := make([]byte, 2)
	if !s.Read(p) || !bytes.Equal(p, []byte{4, 5}) {
		t.Fatalf("got %v, want [4 5]", p)
	}
	if cap(s.buf) != 4 {
		t.Fatalf("buffer grew to %d", cap(s.buf))
	}
}

func TestStreamDoesNotAllocate(t *testing.T) {
	s := newTestStream(4096)
	p := make([]byte, 864)
	if n := testing.AllocsPerRun(100, func() { s.Write(p); s.Read(p) }); n != 0 {
		t.Fatalf("%v allocations per period", n)
	}
}

func TestMixToAll(t *testing.T) {
	in := [][2][]int32{
		{nil, {5, 0, math.MaxInt32, math.MinInt32}},
		{nil, {0, -7, 1, -1}},
	}
	out := [][2][]int32{{nil, make([]int32, 4)}, {nil, make([]int32, 4)}}
	mixToAll(out, in, 1)
	want := []int32{5, -7, math.MaxInt32, math.MinInt32}
	for ch := range out {
		if !slices.Equal(out[ch][1], want) {
			t.Errorf("output %d: got %v, want %v", ch, out[ch][1], want)
		}
	}
}
