package hwdec

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"slices"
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

func TestPackedLayouts(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	le := binary.LittleEndian

	for _, w := range []int{1, 2, 7, 16} {
		h := 3
		cw := (w + 1) / 2

		y16 := make([]uint16, w*h)
		cb16 := make([]uint16, w*h)
		cr16 := make([]uint16, w*h)

		for i := range y16 {
			y16[i], cb16[i], cr16[i] = uint16(rng.IntN(1024)), uint16(rng.IntN(1024)), uint16(rng.IntN(1024))
		}

		var m Image

		yuy2 := make([]byte, h*(4*cw+3))
		y210 := make([]byte, h*(8*cw+5))
		for i := range h {
			for x := range cw {
				yuy2[i*(4*cw+3)+4*x] = byte(y16[i*w+2*x])
				yuy2[i*(4*cw+3)+4*x+1] = byte(cb16[i*w+x])
				yuy2[i*(4*cw+3)+4*x+3] = byte(cr16[i*w+x])
				le.PutUint16(y210[i*(8*cw+5)+8*x:], y16[i*w+2*x]<<6)
				le.PutUint16(y210[i*(8*cw+5)+8*x+2:], cb16[i*w+x]<<6)
				le.PutUint16(y210[i*(8*cw+5)+8*x+6:], cr16[i*w+x]<<6)
				if 2*x+1 < w {
					yuy2[i*(4*cw+3)+4*x+2] = byte(y16[i*w+2*x+1])
					le.PutUint16(y210[i*(8*cw+5)+8*x+4:], y16[i*w+2*x+1]<<6)
				}
			}
		}

		if !m.SetYUY2(w, h, yuy2, 4*cw+3) || m.Layout != 422 || m.StrideC != cw {
			t.Fatalf("w %d: YUY2 refused or layout %d", w, m.Layout)
		}
		for i := range h {
			for x := range w {
				if m.Y[i*w+x] != byte(y16[i*w+x]) {
					t.Errorf("w %d: YUY2 luma %d,%d", w, x, i)
				}
			}
			for x := range cw {
				if m.Cb[i*cw+x] != byte(cb16[i*w+x]) || m.Cr[i*cw+x] != byte(cr16[i*w+x]) {
					t.Errorf("w %d: YUY2 chroma %d,%d", w, x, i)
				}
			}
		}

		if !m.SetY210(w, h, 10, y210, 8*cw+5) || m.Layout != 422 {
			t.Fatalf("w %d: Y210 refused", w)
		}
		for i := range h {
			for x := range w {
				if m.Y16[i*w+x] != y16[i*w+x] {
					t.Errorf("w %d: Y210 luma %d,%d", w, x, i)
				}
			}
			for x := range cw {
				if m.Cb16[i*cw+x] != cb16[i*w+x] || m.Cr16[i*cw+x] != cr16[i*w+x] {
					t.Errorf("w %d: Y210 chroma %d,%d", w, x, i)
				}
			}
		}

		y410 := make([]byte, h*4*w)
		y412 := make([]byte, h*8*w)
		ayuv := make([]byte, h*4*w)
		for i := range w * h {
			le.PutUint32(y410[4*i:], uint32(cb16[i])|uint32(y16[i])<<10|uint32(cr16[i])<<20|3<<30)
			le.PutUint16(y412[8*i:], cb16[i]<<6)
			le.PutUint16(y412[8*i+2:], y16[i]<<6)
			le.PutUint16(y412[8*i+4:], cr16[i]<<6)
			le.PutUint16(y412[8*i+6:], 0xffff)
			ayuv[4*i], ayuv[4*i+1], ayuv[4*i+2], ayuv[4*i+3] = byte(cr16[i]), byte(cb16[i]), byte(y16[i]), 0xff
		}

		if !m.SetY410(w, h, y410, 4*w) || m.Layout != 444 || m.Depth != 10 {
			t.Fatalf("w %d: Y410 refused", w)
		}
		if !slices.Equal(m.Y16, y16) || !slices.Equal(m.Cb16, cb16) || !slices.Equal(m.Cr16, cr16) {
			t.Errorf("w %d: Y410 planes differ", w)
		}

		if !m.SetY412(w, h, 10, y412, 8*w) || m.Layout != 444 {
			t.Fatalf("w %d: Y412 refused", w)
		}
		if !slices.Equal(m.Y16, y16) || !slices.Equal(m.Cb16, cb16) || !slices.Equal(m.Cr16, cr16) {
			t.Errorf("w %d: Y412 planes differ", w)
		}

		if !m.SetAYUV(w, h, ayuv, 4*w) || m.Layout != 444 || m.Depth != 8 || len(m.Y16) != 0 {
			t.Fatalf("w %d: AYUV refused", w)
		}
		for i := range w * h {
			if m.Y[i] != byte(y16[i]) || m.Cb[i] != byte(cb16[i]) || m.Cr[i] != byte(cr16[i]) {
				t.Errorf("w %d: AYUV sample %d", w, i)
			}
		}

		if m.SetYUY2(w, h, yuy2[:len(yuy2)-4-3], 4*cw+3) || m.SetY410(w, h, y410[:len(y410)-1], 4*w) || m.SetY412(w, h, 7, y412, 8*w) || m.SetAYUV(w, h, ayuv[:len(ayuv)-1], 4*w) {
			t.Errorf("w %d: short or bad input accepted", w)
		}
	}
}
