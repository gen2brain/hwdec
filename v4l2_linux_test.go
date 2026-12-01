//go:build amd64 || arm64 || riscv64 || loong64 || ppc64le

package hwdec

import (
	"errors"
	"syscall"
	"testing"
	"unsafe"
)

func TestStructures(t *testing.T) {
	for _, c := range []struct {
		name      string
		got, want uintptr
	}{
		{"capability", unsafe.Sizeof(v4l2Capability{}), 104},
		{"fmtdesc", unsafe.Sizeof(v4l2FmtDesc{}), 64},
		{"format", unsafe.Sizeof(v4l2Format{}), 208},
		{"plane format", unsafe.Sizeof(v4l2PlanePixFormat{}), 20},
		{"requestbuffers", unsafe.Sizeof(v4l2RequestBuffers{}), 20},
		{"plane", unsafe.Sizeof(v4l2Plane{}), 64},
		{"buffer", unsafe.Sizeof(v4l2Buffer{}), 88},
		{"subscription", unsafe.Sizeof(v4l2EventSubscription{}), 32},
		{"event", unsafe.Sizeof(v4l2Event{}), 136},
		{"control", unsafe.Sizeof(v4l2Control{}), 8},
		{"decoder command", unsafe.Sizeof(v4l2DecoderCmd{}), 72},
		{"format.planes", unsafe.Offsetof(v4l2Format{}.planes), 28},
		{"format.numPlanes", unsafe.Offsetof(v4l2Format{}.numPlanes), 188},
		{"plane.offset", unsafe.Offsetof(v4l2Plane{}.offset), 8},
		{"plane.dataOffset", unsafe.Offsetof(v4l2Plane{}.dataOffset), 16},
		{"buffer.flags", unsafe.Offsetof(v4l2Buffer{}.flags), 12},
		{"buffer.sec", unsafe.Offsetof(v4l2Buffer{}.sec), 24},
		{"buffer.planes", unsafe.Offsetof(v4l2Buffer{}.planes), 64},
		{"buffer.length", unsafe.Offsetof(v4l2Buffer{}.length), 72},
		{"event.changes", unsafe.Offsetof(v4l2Event{}.changes), 8},
		{"capability.capabilities", unsafe.Offsetof(v4l2Capability{}.capabilities), 84},
	} {
		if c.got != c.want {
			t.Errorf("%s: %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestOpenNotADevice(t *testing.T) {
	for _, path := range []string{"/dev/null", "/nonexistent"} {
		if _, err := openM2M(path, Config{Codec: H264}); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: %v", path, err)
		}
	}

	if _, err := openM2M("/dev/null", Config{}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("no codec: %v", err)
	}
}

func TestRefusedConfig(t *testing.T) {
	for _, c := range []Config{
		{Codec: H264, Width: -1, Height: 16},
		{Codec: H264, Width: 16, Height: maxSize + 1},
		{Codec: HEVC, Width: 16, Height: 16, Depth: 12},
	} {
		if _, err := openM2M("/dev/null", c); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

func TestPoolOutlivesMap(t *testing.T) {
	m, err := syscall.Mmap(-1, 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		t.Fatal(err)
	}

	p := &capturePool{planes: [][][]byte{{m}}, refs: 2, held: make([]bool, 1)}
	p.retire()

	p.unref()

	if p.planes == nil {
		t.Fatal("unmapped while referenced")
	}

	p.unref()

	if p.planes != nil {
		t.Fatal("still mapped")
	}
}

func TestTimes(t *testing.T) {
	d := &m2mDecoder{}
	d.slots[5] = ptsSlot{seq: 5, pts: 7}

	if at, hidden, ok := d.take(5); !ok || hidden || at != 7 {
		t.Errorf("known: %v %v %v", at, hidden, ok)
	}

	for _, seq := range []int64{0, 4, 5 + ptsSlots, -5} {
		if _, _, ok := d.take(seq); ok {
			t.Errorf("%d is known", seq)
		}
	}
}
