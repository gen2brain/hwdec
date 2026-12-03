//go:build darwin

package hwdec

import (
	"bytes"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"unsafe"
)

const (
	vtSlots = 64

	vtFrameDropped = 1 << 1

	vtInvalidSession  = -12903
	vtMalfunction     = -12911
	vtNotAvailableNow = -12913

	cvLockReadOnly = 1

	cvPixelFormat420v = 0x34323076
	cvPixelFormat420f = 0x34323066
	cvPixelFormatx420 = 0x78343230
	cvPixelFormatxf20 = 0x78663230

	cfNumberSInt32Type = 3
)

var fnoutput uintptr

type vtSlot struct {
	seq    int64
	image  uintptr
	status int32
	flags  uint32
	_      uintptr
}

type vtRing struct {
	lock    uint32
	_       uint32
	write   uint64
	read    uint64
	dropped uint64
	slots   [vtSlots]vtSlot
}

var (
	vtOnce sync.Once
	vtErr  error

	fnCFRelease, fnCFRetain, fnCFDictionaryCreateMutable, fnCFDictionarySetValue     uintptr
	fnCFNumberCreate                                                                 uintptr
	vtSessionCreate, vtDecodeFrame, vtWaitAsync, vtInvalidate, vtCanAccept           uintptr
	cmFormatH264, cmFormatHEVC, cmBlockCreate, cmBlockReplace, cmSampleCreate        uintptr
	cvLockBase, cvUnlockBase, cvPlaneBase, cvPlanePitch, cvPlaneHeight, cvPlaneWidth uintptr
	cvPixelFormat, cvExtended                                                        uintptr
	kPixelFormatType, kIOSurfaceProperties, kDictKeyCallBacks, kDictValueCallBacks   uintptr
)

func loadVT() error {
	vtOnce.Do(func() {
		libs := map[string]uintptr{}
		for _, name := range []string{"VideoToolbox", "CoreMedia", "CoreVideo", "CoreFoundation"} {
			if libs[name] = dlopen("/System/Library/Frameworks/" + name + ".framework/" + name); libs[name] == 0 {
				vtErr = fmt.Errorf("cannot load %s", name)

				return
			}
		}

		vt, cm, cv, cf := libs["VideoToolbox"], libs["CoreMedia"], libs["CoreVideo"], libs["CoreFoundation"]

		for _, s := range []struct {
			lib  uintptr
			name string
			out  *uintptr
			data bool
		}{
			{vt, "VTDecompressionSessionCreate", &vtSessionCreate, false},
			{vt, "VTDecompressionSessionDecodeFrame", &vtDecodeFrame, false},
			{vt, "VTDecompressionSessionWaitForAsynchronousFrames", &vtWaitAsync, false},
			{vt, "VTDecompressionSessionInvalidate", &vtInvalidate, false},
			{vt, "VTDecompressionSessionCanAcceptFormatDescription", &vtCanAccept, false},
			{cm, "CMVideoFormatDescriptionCreateFromH264ParameterSets", &cmFormatH264, false},
			{cm, "CMVideoFormatDescriptionCreateFromHEVCParameterSets", &cmFormatHEVC, false},
			{cm, "CMBlockBufferCreateWithMemoryBlock", &cmBlockCreate, false},
			{cm, "CMBlockBufferReplaceDataBytes", &cmBlockReplace, false},
			{cm, "CMSampleBufferCreateReady", &cmSampleCreate, false},
			{cv, "CVPixelBufferLockBaseAddress", &cvLockBase, false},
			{cv, "CVPixelBufferUnlockBaseAddress", &cvUnlockBase, false},
			{cv, "CVPixelBufferGetBaseAddressOfPlane", &cvPlaneBase, false},
			{cv, "CVPixelBufferGetBytesPerRowOfPlane", &cvPlanePitch, false},
			{cv, "CVPixelBufferGetHeightOfPlane", &cvPlaneHeight, false},
			{cv, "CVPixelBufferGetWidthOfPlane", &cvPlaneWidth, false},
			{cv, "CVPixelBufferGetPixelFormatType", &cvPixelFormat, false},
			{cv, "CVPixelBufferGetExtendedPixels", &cvExtended, false},
			{cv, "kCVPixelBufferPixelFormatTypeKey", &kPixelFormatType, true},
			{cv, "kCVPixelBufferIOSurfacePropertiesKey", &kIOSurfaceProperties, true},
			{cf, "CFRelease", &fnCFRelease, false},
			{cf, "CFRetain", &fnCFRetain, false},
			{cf, "CFDictionaryCreateMutable", &fnCFDictionaryCreateMutable, false},
			{cf, "CFDictionarySetValue", &fnCFDictionarySetValue, false},
			{cf, "CFNumberCreate", &fnCFNumberCreate, false},
			{cf, "kCFTypeDictionaryKeyCallBacks", &kDictKeyCallBacks, false},
			{cf, "kCFTypeDictionaryValueCallBacks", &kDictValueCallBacks, false},
		} {
			addr := dlsym(s.lib, s.name)
			if addr == 0 {
				vtErr = fmt.Errorf("cannot find %s", s.name)

				return
			}

			if s.data {
				addr = *(*uintptr)(pointer(addr))
			}

			*s.out = addr
		}
	})

	return vtErr
}

type vtDecoder struct {
	mu sync.Mutex

	codec Codec
	depth int

	ring   *vtRing
	pinner runtime.Pinner
	record [2]uintptr

	session, format uintptr
	sets            [][]byte
	full            bool
	spsIn, spsOut   []byte

	cur         *vtSurface
	avcc        []byte
	open, sent  bool
	first, held bool
	missing     bool
	gen         int
	lead        bool
	leadSet     bool
	leadPOC     int
	refs        []Surface
	closed      bool
	seq         int64
}

func newSliceDecoder(c Config) (SliceDecoder, error) {
	if c.Codec != H264 && c.Codec != HEVC || c.Layout != 0 && c.Layout != 420 || c.Width < 0 || c.Height < 0 || c.Width > 16384 || c.Height > 16384 {
		return nil, ErrUnsupported
	}

	depth := max(c.Depth, 8)
	if depth != 8 && (depth != 10 || c.Codec != HEVC) {
		return nil, ErrUnsupported
	}

	if err := loadVT(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnsupported, err)
	}

	d := &vtDecoder{codec: c.Codec, depth: depth, ring: new(vtRing)}
	d.pinner.Pin(d.ring)
	d.record = [2]uintptr{fnoutput, uintptr(unsafe.Pointer(d.ring))}
	d.pinner.Pin(&d.record)

	return d, nil
}

func (d *vtDecoder) NewSurface() (Surface, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return nil, ErrClosed
	}

	return &vtSurface{d: d, depth: d.depth}, nil
}

func (d *vtDecoder) BeginH264(p *H264Picture) error {
	if p.ChromaFormatIDC != 1 || p.BitDepth != 8 || p.BitDepthC != 8 {
		return fmt.Errorf("%w: picture format", ErrUnsupported)
	}

	if p.Field || p.MBAFF {
		for _, r := range p.Refs {
			if r.Long {
				return fmt.Errorf("%w: long term reference of an interlaced picture", ErrUnsupported)
			}
		}
	}

	poc := p.POC[0]
	if p.Field && p.Bottom {
		poc = p.POC[1]
	}

	if err := d.begin(p.Surface, p.Field, p.Second, p.FullRange, [][]byte{d.uncrop(p.SPSData, uncropH264)}, p.PPSData); err != nil {
		return err
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	switch {
	case !d.lead || p.Second:
	case !d.leadSet:
		d.leadSet, d.leadPOC = true, poc
	case poc < d.leadPOC:
		d.missing = true
	default:
		d.lead = false
	}

	return nil
}

func (d *vtDecoder) BeginHEVC(p *HEVCPicture) error {
	if p.Params.ChromaFormatIDC != 1 || p.Params.rangeExtension() || p.Params.BitDepth != p.Params.BitDepthC || max(p.Params.BitDepth, 8) != d.depth {
		return fmt.Errorf("%w: picture format", ErrUnsupported)
	}

	d.refs = d.refs[:0]
	for _, r := range p.Refs {
		d.refs = append(d.refs, r.Surface)
	}

	return d.begin(p.Surface, false, false, p.Params.FullRange, [][]byte{p.VPSData, d.uncrop(p.SPSData, uncropHEVC)}, p.PPSData)
}

func (d *vtDecoder) uncrop(sps []byte, f func([]byte) []byte) []byte {
	d.mu.Lock()
	defer d.mu.Unlock()

	if !bytes.Equal(sps, d.spsIn) {
		d.spsIn, d.spsOut = slices.Clone(sps), f(slices.Clone(sps))
	}

	return d.spsOut
}

func (d *vtDecoder) begin(s Surface, field, second, full bool, head [][]byte, pps []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return ErrClosed
	}

	target, ok := s.(*vtSurface)
	if !ok || target == nil || target.d != d {
		return fmt.Errorf("%w: foreign surface", ErrUnsupported)
	}

	sets := slices.Concat(head, [][]byte{pps})
	if slices.ContainsFunc(sets, func(b []byte) bool { return len(b) == 0 }) {
		return fmt.Errorf("%w: parameter sets", ErrCorrupt)
	}

	if d.held && second && d.cur == target {
		d.held, d.open = false, true

		for _, b := range sets {
			d.unit(b)
		}

		return nil
	}

	if d.held {
		d.held = false
		d.decode()
	}

	d.first = field && !second

	if d.session == 0 || full != d.full || !slices.EqualFunc(head, d.sets[:len(d.sets)-1], bytes.Equal) {
		if full != d.full {
			d.stop()
			d.full = full
		}

		if err := d.configure(sets); err != nil {
			return err
		}
	}

	d.cur, d.avcc, d.open, d.missing = target, d.avcc[:0], true, false

	for _, b := range sets {
		d.unit(b)
	}

	return nil
}

func (d *vtDecoder) unit(n []byte) {
	d.avcc = append(d.avcc, byte(len(n)>>24), byte(len(n)>>16), byte(len(n)>>8), byte(len(n)))
	d.avcc = append(d.avcc, n...)
}

func (d *vtDecoder) decoded(s Surface) bool {
	if s == nil {
		return true
	}

	v, ok := s.(*vtSurface)
	if !ok || v == nil || v.d != d {
		return false
	}

	if v == d.cur {
		return true
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	return v.image != 0 && v.gen == d.gen
}

func (d *vtDecoder) SliceH264(s *H264Slice) error {
	return d.slice(s.Data, func() bool {
		for i := range 2 {
			for _, r := range s.List[i][:min(s.NumRefIdx[i], len(s.List[i]))] {
				if !d.decoded(r.Surface) {
					return true
				}
			}
		}

		return false
	})
}

func (d *vtDecoder) SliceHEVC(s *HEVCSlice) error {
	return d.slice(s.Data, func() bool {
		for _, l := range s.List {
			for _, i := range l {
				if i >= len(d.refs) || i >= 0 && !d.decoded(d.refs[i]) {
					return true
				}
			}
		}

		return false
	})
}

func (d *vtDecoder) slice(n []byte, missing func() bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed || !d.open {
		return ErrClosed
	}

	if len(n) < 2 {
		return fmt.Errorf("%w: slice", ErrCorrupt)
	}

	if d.lead && d.codec == H264 && n[0]&0x1f == 5 {
		d.lead, d.missing = false, false
	}

	d.missing = d.missing || missing()

	d.avcc = append(d.avcc, byte(len(n)>>24), byte(len(n)>>16), byte(len(n)>>8), byte(len(n)))
	d.avcc = append(d.avcc, n...)

	return nil
}

func (d *vtDecoder) End() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed || !d.open {
		return ErrClosed
	}

	d.open = false

	if d.first {
		d.first, d.held = false, true

		return nil
	}

	return d.decode()
}

func (d *vtDecoder) complete(s *vtSurface) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.held && d.cur == s && !d.closed {
		d.held = false
		d.decode()
	}
}

func (d *vtDecoder) decode() error {
	target := d.cur
	d.cur = nil

	if d.missing {
		target.attach(0, d.gen)

		return nil
	}

	d.seq++

	var err error

	blocked(func() {
		if err = d.sample(d.avcc, d.seq); err == nil {
			call(vtWaitAsync, d.session)
		}
	})

	image, rerr := d.reap(d.seq)
	if err == nil {
		err = rerr
	}

	if errors.Is(err, ErrCorrupt) {
		target.attach(0, d.gen)

		return nil
	}

	if err != nil {
		return err
	}

	target.attach(image, d.gen)
	d.sent = true

	return nil
}

func (d *vtDecoder) sample(avcc []byte, seq int64) error {
	var block uintptr
	if s := int32(call(cmBlockCreate, 0, 0, uintptr(len(avcc)), 0, 0, 0, uintptr(len(avcc)), 0, uintptr(unsafe.Pointer(&block)))); s != 0 {
		return fmt.Errorf("%w: CMBlockBufferCreateWithMemoryBlock %d", ErrDevice, s)
	}
	defer call(fnCFRelease, block)

	if s := int32(call(cmBlockReplace, uintptr(unsafe.Pointer(&avcc[0])), block, 0, uintptr(len(avcc)))); s != 0 {
		return fmt.Errorf("%w: CMBlockBufferReplaceDataBytes %d", ErrDevice, s)
	}

	size := uintptr(len(avcc))

	var sample uintptr
	if s := int32(call(cmSampleCreate, 0, block, d.format, 1, 0, 0, 1, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&sample)))); s != 0 {
		return fmt.Errorf("%w: CMSampleBufferCreateReady %d", ErrDevice, s)
	}
	defer call(fnCFRelease, sample)

	var info uint32

	s := int32(call(vtDecodeFrame, d.session, sample, 0, uintptr(seq), uintptr(unsafe.Pointer(&info))))
	runtime.KeepAlive(avcc)

	if s != 0 {
		return fmt.Errorf("%w: VTDecompressionSessionDecodeFrame %d", vtStatus(s), s)
	}

	return nil
}

func vtStatus(s int32) error {
	switch s {
	case vtInvalidSession, vtMalfunction, vtNotAvailableNow:
		return ErrDevice
	}

	return ErrCorrupt
}

func (d *vtDecoder) reap(seq int64) (uintptr, error) {
	r := d.ring
	image := uintptr(0)
	err := fmt.Errorf("%w: no picture", ErrCorrupt)

	for {
		read := atomic.LoadUint64(&r.read)
		if read == atomic.LoadUint64(&r.write) {
			break
		}

		s := r.slots[read%vtSlots]
		atomic.StoreUint64(&r.read, read+1)

		if s.seq != seq || s.status != 0 || s.image == 0 || s.flags&vtFrameDropped != 0 || image != 0 {
			if s.image != 0 {
				call(fnCFRelease, s.image)
			}

			if s.seq == seq && s.status != 0 {
				err = fmt.Errorf("%w: status %d", vtStatus(s.status), s.status)
			}

			continue
		}

		image, err = s.image, nil
	}

	if n := atomic.SwapUint64(&r.dropped, 0); n != 0 {
		if image != 0 {
			call(fnCFRelease, image)
		}

		return 0, fmt.Errorf("%w: %d pictures lost", ErrDevice, n)
	}

	return image, err
}

func (d *vtDecoder) configure(sets [][]byte) error {
	ptrs := make([]uintptr, len(sets))
	sizes := make([]uintptr, len(sets))

	for i, s := range sets {
		ptrs[i], sizes[i] = uintptr(unsafe.Pointer(&s[0])), uintptr(len(s))
	}

	var (
		format uintptr
		s      int32
	)

	blocked(func() {
		if d.codec == HEVC {
			s = int32(call(cmFormatHEVC, 0, uintptr(len(sets)), uintptr(unsafe.Pointer(&ptrs[0])), uintptr(unsafe.Pointer(&sizes[0])), 4, 0, uintptr(unsafe.Pointer(&format))))
		} else {
			s = int32(call(cmFormatH264, 0, uintptr(len(sets)), uintptr(unsafe.Pointer(&ptrs[0])), uintptr(unsafe.Pointer(&sizes[0])), 4, uintptr(unsafe.Pointer(&format))))
		}
	})

	runtime.KeepAlive(sets)
	runtime.KeepAlive(ptrs)
	runtime.KeepAlive(sizes)

	if s != 0 || format == 0 {
		if !d.sent {
			return fmt.Errorf("%w: format description %d", ErrUnsupported, s)
		}

		return fmt.Errorf("%w: format description %d", ErrCorrupt, s)
	}

	if d.session != 0 && boolean(call(vtCanAccept, d.session, format)) {
		call(fnCFRelease, d.format)
		d.format = format
		d.sets = cloneSets(sets)

		return nil
	}

	d.stop()

	if d.format != 0 {
		call(fnCFRelease, d.format)
	}

	d.format = format
	d.sets = cloneSets(sets)

	err := d.start()
	if err != nil && !d.sent {
		return fmt.Errorf("%w: %w", ErrUnsupported, err)
	}

	return err
}

func cloneSets(sets [][]byte) [][]byte {
	out := make([][]byte, len(sets))
	for i, s := range sets {
		out[i] = slices.Clone(s)
	}

	return out
}

func boolean(r uintptr) bool { return r&0xff != 0 }

func (d *vtDecoder) start() error {
	pixel := int32(cvPixelFormat420v)

	switch {
	case d.depth > 8 && d.full:
		pixel = cvPixelFormatxf20
	case d.depth > 8:
		pixel = cvPixelFormatx420
	case d.full:
		pixel = cvPixelFormat420f
	}

	var s int32

	blocked(func() {
		attrs := call(fnCFDictionaryCreateMutable, 0, 0, kDictKeyCallBacks, kDictValueCallBacks)
		defer call(fnCFRelease, attrs)

		n := call(fnCFNumberCreate, 0, cfNumberSInt32Type, uintptr(unsafe.Pointer(&pixel)))
		call(fnCFDictionarySetValue, attrs, kPixelFormatType, n)
		call(fnCFRelease, n)

		surface := call(fnCFDictionaryCreateMutable, 0, 0, kDictKeyCallBacks, kDictValueCallBacks)
		call(fnCFDictionarySetValue, attrs, kIOSurfaceProperties, surface)
		call(fnCFRelease, surface)

		s = int32(call(vtSessionCreate, 0, d.format, 0, attrs, uintptr(unsafe.Pointer(&d.record)), uintptr(unsafe.Pointer(&d.session))))
	})

	if s != 0 || d.session == 0 {
		d.session = 0

		return fmt.Errorf("%w: VTDecompressionSessionCreate %d", ErrDevice, s)
	}

	d.gen++
	d.lead, d.leadSet = true, false

	return nil
}

func (d *vtDecoder) stop() {
	if d.session == 0 {
		return
	}

	blocked(func() {
		call(vtWaitAsync, d.session)
		call(vtInvalidate, d.session)
		call(fnCFRelease, d.session)
	})

	d.session = 0
	d.reap(0)
}

func (d *vtDecoder) Reset() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return ErrClosed
	}

	d.stop()
	d.cur, d.open, d.first, d.held = nil, false, false, false

	return nil
}

func (d *vtDecoder) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return nil
	}

	d.stop()

	if d.format != 0 {
		call(fnCFRelease, d.format)
		d.format = 0
	}

	d.closed = true
	d.pinner.Unpin()

	return nil
}

type vtSurface struct {
	d        *vtDecoder
	mu       sync.Mutex
	image    uintptr
	gen      int
	depth    int
	released bool
}

func (s *vtSurface) attach(image uintptr, gen int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.gen = gen

	if s.image != 0 {
		call(fnCFRelease, s.image)
	}

	s.image = image

	if s.released {
		call(fnCFRelease, s.image)
		s.image = 0
	}
}

func (s *vtSurface) Size() (int, int) {
	s.d.complete(s)
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.released || s.image == 0 {
		return 0, 0
	}

	w, h, _, _ := s.extent()

	return w, h
}

func (s *vtSurface) extent() (w, h, left, top int) {
	var e [4]uintptr

	call(cvExtended, s.image, uintptr(unsafe.Pointer(&e[0])), uintptr(unsafe.Pointer(&e[1])), uintptr(unsafe.Pointer(&e[2])), uintptr(unsafe.Pointer(&e[3])))

	w = int(call(cvPlaneWidth, s.image, 0)) + int(e[0]+e[1])
	h = int(call(cvPlaneHeight, s.image, 0)) + int(e[2]+e[3])

	return w, h, int(e[0]), int(e[2])
}

func (s *vtSurface) Release() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.released {
		return
	}

	s.released = true

	if s.image != 0 {
		call(fnCFRelease, s.image)
		s.image = 0
	}
}

// Image returns the CVPixelBuffer that holds the picture.
func (s *vtSurface) Image() uintptr {
	s.d.complete(s)
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.image
}

func (s *vtSurface) Map(dst *Image) error {
	s.d.complete(s)
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.released {
		return ErrClosed
	}

	if s.image == 0 {
		return ErrCorrupt
	}

	if r := int32(call(cvLockBase, s.image, cvLockReadOnly)); r != 0 {
		return fmt.Errorf("%w: CVPixelBufferLockBaseAddress %d", ErrDevice, r)
	}
	defer call(cvUnlockBase, s.image, cvLockReadOnly)

	format := call(cvPixelFormat, s.image)

	size := 1
	switch format {
	case cvPixelFormat420v, cvPixelFormat420f:
	case cvPixelFormatx420, cvPixelFormatxf20:
		size = 2
	default:
		return errors.New("hwdec: unknown picture format")
	}

	w, h, left, top := s.extent()

	plane := func(i, shift int) ([]byte, int) {
		base, pitch := call(cvPlaneBase, s.image, uintptr(i)), int(call(cvPlanePitch, s.image, uintptr(i)))
		if base == 0 {
			return nil, 0
		}

		return unsafe.Slice((*byte)(pointer(base-uintptr(top>>shift*pitch+left*size))), pitch*((h+shift)>>shift)), pitch
	}

	y, py := plane(0, 0)
	c, pc := plane(1, 1)

	ok := false

	if size == 1 {
		ok = dst.SetNV12(w, h, y, c, py, pc)
	} else {
		ok = dst.SetP010(w, h, s.depth, y, c, py, pc)
	}

	if !ok {
		return ErrCorrupt
	}

	return nil
}

func (d *vtDecoder) DecodeVP9(*VP9Picture) error { return fmt.Errorf("%w: VP9", ErrUnsupported) }

func (d *vtDecoder) DecodeAV1(*AV1Picture) error { return fmt.Errorf("%w: AV1", ErrUnsupported) }
