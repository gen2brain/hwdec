package hwdec

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"testing"
)

func TestNV12(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))

	for w := 1; w <= 40; w++ {
		for _, h := range []int{1, 2, 3, 8, 9} {
			for _, fields := range []bool{false, true} {
				cw, ch := (w+1)/2, (h+1)/2
				l := layout{width: w, height: h, strideY: w + 3, strideC: 2*cw + 5, fields: fields}
				y, c := make([]byte, l.strideY*h), make([]byte, l.strideC*ch)

				for i := range y {
					y[i] = byte(rnd.Uint32())
				}

				for i := range c {
					c[i] = byte(rnd.Uint32())
				}

				var m Image
				if !l.nv12(&m, y, c) {
					t.Fatalf("%dx%d refused", w, h)
				}

				src := func(r, n int) int {
					if !fields {
						return r
					}

					return r%2*((n+1)/2) + r/2
				}

				for r := range h {
					if !bytes.Equal(m.Y[r*m.StrideY:][:w], y[src(r, h)*l.strideY:][:w]) {
						t.Fatalf("%dx%d fields %v: luma row %d", w, h, fields, r)
					}
				}

				for r := range ch {
					for x := range cw {
						o := src(r, ch)*l.strideC + 2*x
						if m.Cb[r*m.StrideC+x] != c[o] || m.Cr[r*m.StrideC+x] != c[o+1] {
							t.Fatalf("%dx%d fields %v: chroma %d,%d", w, h, fields, x, r)
						}
					}
				}
			}
		}
	}
}

func TestP010(t *testing.T) {
	const w, h = 5, 3

	l := layout{width: w, height: h, strideY: 12, strideC: 16}
	y, c := make([]byte, l.strideY*h), make([]byte, l.strideC*2)

	for r := range h {
		for x := range w {
			binary.LittleEndian.PutUint16(y[r*l.strideY+2*x:], uint16(r*100+x)<<6)
		}
	}

	for r := range 2 {
		for x := range 3 {
			binary.LittleEndian.PutUint16(c[r*l.strideC+4*x:], uint16(r*10+x)<<6)
			binary.LittleEndian.PutUint16(c[r*l.strideC+4*x+2:], uint16(500+r*10+x)<<6)
		}
	}

	var m Image
	if !l.p010(&m, y, c, 10) || m.Depth != 10 {
		t.Fatal("refused")
	}

	for r := range h {
		for x := range w {
			if m.Y16[r*m.StrideY+x] != uint16(r*100+x) {
				t.Fatalf("luma %d,%d", x, r)
			}
		}
	}

	for r := range 2 {
		for x := range 3 {
			if m.Cb16[r*m.StrideC+x] != uint16(r*10+x) || m.Cr16[r*m.StrideC+x] != uint16(500+r*10+x) {
				t.Fatalf("chroma %d,%d", x, r)
			}
		}
	}
}

func TestLayoutBounds(t *testing.T) {
	l := layout{width: 16, height: 8, strideY: 16, strideC: 16}

	var m Image

	if l.nv12(&m, make([]byte, 127), make([]byte, 64)) || l.nv12(&m, make([]byte, 128), make([]byte, 63)) {
		t.Error("short plane accepted")
	}

	if !l.nv12(&m, make([]byte, 128), make([]byte, 64)) {
		t.Error("exact planes refused")
	}

	l.strideY = 15
	if l.nv12(&m, make([]byte, 128), make([]byte, 64)) {
		t.Error("short stride accepted")
	}
}

func TestSetNV12(t *testing.T) {
	y, c := make([]byte, 20*4), make([]byte, 20*2)
	y[20+3], c[2], c[3] = 7, 8, 9

	var m Image
	if !m.SetNV12(16, 4, y, c, 20, 20) || m.Width != 16 || m.Depth != 8 || m.Y[m.StrideY+3] != 7 || m.Cb[1] != 8 || m.Cr[1] != 9 {
		t.Errorf("image %+v", m)
	}

	if m.SetNV12(16, 4, y[:20*3], c, 20, 20) {
		t.Error("short plane accepted")
	}
}
