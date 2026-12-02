package hwdec

import "encoding/binary"

type layout struct {
	width, height    int
	strideY, strideC int
	fields           bool
}

func (l *layout) row(y, h int) int {
	if !l.fields {
		return y
	}

	if y&1 == 0 {
		return y / 2
	}

	return (h+1)/2 + y/2
}

func (l *layout) fits(y, c []byte, sample int) bool {
	w, h := l.width, l.height
	cw, ch := (w+1)/2, (h+1)/2

	if w <= 0 || h <= 0 || l.strideY < w*sample || l.strideC < 2*cw*sample {
		return false
	}

	return len(y) >= (h-1)*l.strideY+w*sample && len(c) >= (ch-1)*l.strideC+2*cw*sample
}

func (l *layout) nv12(dst *Image, y, c []byte) bool {
	if !l.fits(y, c, 1) {
		return false
	}

	w, h := l.width, l.height
	cw, ch := (w+1)/2, (h+1)/2
	dst.resize(w, h, 8)

	for i := range h {
		copy(dst.Y[i*w:][:w], y[l.row(i, h)*l.strideY:])
	}

	for i := range ch {
		deinterleave(dst.Cb[i*cw:][:cw], dst.Cr[i*cw:][:cw], c[l.row(i, ch)*l.strideC:][:2*cw])
	}

	return true
}

func deinterleave(cb, cr, src []byte) {
	const even = 0x00ff00ff00ff00ff

	i := 0

	for ; i+8 <= len(cb); i += 8 {
		a := binary.LittleEndian.Uint64(src[2*i:])
		b := binary.LittleEndian.Uint64(src[2*i+8:])
		binary.LittleEndian.PutUint64(cb[i:], pack(a&even)|pack(b&even)<<32)
		binary.LittleEndian.PutUint64(cr[i:], pack(a>>8&even)|pack(b>>8&even)<<32)
	}

	for ; i < len(cb); i++ {
		cb[i], cr[i] = src[2*i], src[2*i+1]
	}
}

func pack(v uint64) uint64 {
	v = (v | v>>8) & 0x0000ffff0000ffff

	return (v | v>>16) & 0xffffffff
}

func (l *layout) p010(dst *Image, y, c []byte, depth int) bool {
	if depth < 9 || depth > 16 || !l.fits(y, c, 2) {
		return false
	}

	w, h := l.width, l.height
	cw, ch := (w+1)/2, (h+1)/2
	shift := 16 - uint(depth)
	dst.resize(w, h, depth)

	for i := range h {
		src := y[l.row(i, h)*l.strideY:][:2*w]
		for x := range w {
			dst.Y16[i*w+x] = binary.LittleEndian.Uint16(src[2*x:]) >> shift
		}
	}

	for i := range ch {
		src := c[l.row(i, ch)*l.strideC:][:4*cw]
		for x := range cw {
			dst.Cb16[i*cw+x] = binary.LittleEndian.Uint16(src[4*x:]) >> shift
			dst.Cr16[i*cw+x] = binary.LittleEndian.Uint16(src[4*x+2:]) >> shift
		}
	}

	return true
}

// SetNV12 copies an NV12 picture into m, false when the planes are too short for it.
func (m *Image) SetNV12(width, height int, y, c []byte, strideY, strideC int) bool {
	l := layout{width: width, height: height, strideY: strideY, strideC: strideC}

	return l.nv12(m, y, c)
}

// SetP010 copies a P010 picture of the given depth into m, false when the planes are too short for it.
func (m *Image) SetP010(width, height, depth int, y, c []byte, strideY, strideC int) bool {
	l := layout{width: width, height: height, strideY: strideY, strideC: strideC}

	return l.p010(m, y, c, depth)
}

func packedFits(width, height, stride, bytes, n int) bool {
	return width > 0 && height > 0 && stride >= width*bytes && n >= (height-1)*stride+width*bytes
}

// SetYUY2 copies a packed 4:2:2 YUY2 picture into m, false when src is too short for it.
func (m *Image) SetYUY2(width, height int, src []byte, stride int) bool {
	cw := (width + 1) / 2
	if !packedFits(2*cw, height, stride, 2, len(src)) {
		return false
	}

	m.resizeLayout(width, height, 8, 422)

	for i := range height {
		row := src[i*stride:]
		for x := range cw {
			m.Y[i*width+2*x] = row[4*x]
			if 2*x+1 < width {
				m.Y[i*width+2*x+1] = row[4*x+2]
			}

			m.Cb[i*cw+x], m.Cr[i*cw+x] = row[4*x+1], row[4*x+3]
		}
	}

	return true
}

// SetY210 copies a packed 4:2:2 Y210 or Y212 picture of the given depth into m, false when src is too short for it.
func (m *Image) SetY210(width, height, depth int, src []byte, stride int) bool {
	cw := (width + 1) / 2
	if depth < 9 || depth > 16 || !packedFits(2*cw, height, stride, 4, len(src)) {
		return false
	}

	m.resizeLayout(width, height, depth, 422)
	shift := 16 - uint(depth)

	for i := range height {
		row := src[i*stride:]
		for x := range cw {
			m.Y16[i*width+2*x] = binary.LittleEndian.Uint16(row[8*x:]) >> shift
			if 2*x+1 < width {
				m.Y16[i*width+2*x+1] = binary.LittleEndian.Uint16(row[8*x+4:]) >> shift
			}

			m.Cb16[i*cw+x] = binary.LittleEndian.Uint16(row[8*x+2:]) >> shift
			m.Cr16[i*cw+x] = binary.LittleEndian.Uint16(row[8*x+6:]) >> shift
		}
	}

	return true
}

// SetY410 copies a packed 10-bit 4:4:4 Y410 picture into m, false when src is too short for it.
func (m *Image) SetY410(width, height int, src []byte, stride int) bool {
	if !packedFits(width, height, stride, 4, len(src)) {
		return false
	}

	m.resizeLayout(width, height, 10, 444)

	for i := range height {
		row := src[i*stride:]
		for x := range width {
			v := binary.LittleEndian.Uint32(row[4*x:])
			m.Cb16[i*width+x], m.Y16[i*width+x], m.Cr16[i*width+x] = uint16(v&0x3ff), uint16(v>>10&0x3ff), uint16(v>>20&0x3ff)
		}
	}

	return true
}

// SetY412 copies a packed 4:4:4 Y412 or Y416 picture of the given depth into m, false when src is too short for it.
func (m *Image) SetY412(width, height, depth int, src []byte, stride int) bool {
	if depth < 9 || depth > 16 || !packedFits(width, height, stride, 8, len(src)) {
		return false
	}

	m.resizeLayout(width, height, depth, 444)
	shift := 16 - uint(depth)

	for i := range height {
		row := src[i*stride:]
		for x := range width {
			p := row[8*x:]
			m.Cb16[i*width+x] = binary.LittleEndian.Uint16(p[0:]) >> shift
			m.Y16[i*width+x] = binary.LittleEndian.Uint16(p[2:]) >> shift
			m.Cr16[i*width+x] = binary.LittleEndian.Uint16(p[4:]) >> shift
		}
	}

	return true
}

// SetAYUV copies a packed 8-bit 4:4:4 AYUV or XYUV picture into m, false when src is too short for it.
func (m *Image) SetAYUV(width, height int, src []byte, stride int) bool {
	if !packedFits(width, height, stride, 4, len(src)) {
		return false
	}

	m.resizeLayout(width, height, 8, 444)

	for i := range height {
		row := src[i*stride:]
		for x := range width {
			m.Cr[i*width+x], m.Cb[i*width+x], m.Y[i*width+x] = row[4*x], row[4*x+1], row[4*x+2]
		}
	}

	return true
}
