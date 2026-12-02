//go:build windows

package hwdec

import (
	"encoding/binary"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	d3dDriverHardware = 1
	d3dVideoSupport   = 0x800
	d3dSDKVersion     = 7

	dxgiNV12 = 103
	dxgiP010 = 104

	d3dUsageStaging = 3
	d3dBindDecoder  = 0x200
	d3dCPURead      = 0x20000
	d3dMapRead      = 1

	d3dDecodeDimension2D = 1

	d3dBufferPicture = 0
	d3dBufferMatrix  = 4
	d3dBufferSlices  = 5
	d3dBufferStream  = 6

	ePending = 0x8000000a

	d3dHolds    = 12
	d3dMaxViews = 127
)

const (
	vtRelease = 2

	vtDeviceCreateTexture2D = 5
	vtDeviceGetImmediate    = 40
	vtDeviceRemovedReason   = 39

	vtContextMap                   = 14
	vtContextUnmap                 = 15
	vtContextCopySubresourceRegion = 46

	vtVideoCreateDecoder      = 3
	vtVideoCreateOutputView   = 7
	vtVideoGetProfileCount    = 11
	vtVideoGetProfile         = 12
	vtVideoCheckFormat        = 13
	vtVideoGetConfigCount     = 14
	vtVideoGetConfig          = 15
	vtVideoContextGetBuffer   = 7
	vtVideoContextReleaseBuf  = 8
	vtVideoContextBeginFrame  = 9
	vtVideoContextEndFrame    = 10
	vtVideoContextSubmit      = 11
	vtMultithreadEnter        = 3
	vtMultithreadLeave        = 4
	vtMultithreadSetProtected = 5
)

type d3dGUID struct {
	d1     uint32
	d2, d3 uint16
	d4     [8]byte
}

var (
	d3dCreateDevice = syscall.NewLazyDLL("d3d11.dll").NewProc("D3D11CreateDevice")

	iidVideoDevice  = d3dGUID{0x10ec4d5b, 0x975a, 0x4689, [8]byte{0xb9, 0xe4, 0xd0, 0xaa, 0xc3, 0x0f, 0xe3, 0x33}}
	iidVideoContext = d3dGUID{0x61f21c45, 0x3c0e, 0x4a74, [8]byte{0x9c, 0xea, 0x67, 0x10, 0x0d, 0x9a, 0xd5, 0xe4}}
	iidMultithread  = d3dGUID{0x9b7e4e00, 0x342c, 0x4106, [8]byte{0xa1, 0x9f, 0x4f, 0x27, 0x04, 0xf6, 0x89, 0xf0}}

	guidH264       = d3dGUID{0x1b81be68, 0xa0c7, 0x11d3, [8]byte{0xb9, 0x84, 0x00, 0xc0, 0x4f, 0x2e, 0x73, 0xc5}}
	guidHEVCMain   = d3dGUID{0x5b11d51b, 0x2f4c, 0x4452, [8]byte{0xbc, 0xc3, 0x09, 0xf2, 0xa1, 0x16, 0x0c, 0xc0}}
	guidVP9        = d3dGUID{0x463707f8, 0xa1d0, 0x4585, [8]byte{0x87, 0x6d, 0x83, 0xaa, 0x6d, 0x60, 0xb8, 0x9e}}
	guidVP9Ten     = d3dGUID{0xa4c749ef, 0x6ecf, 0x48aa, [8]byte{0x84, 0x48, 0x50, 0xa7, 0xa1, 0x16, 0x5f, 0xf7}}
	guidHEVCMain10 = d3dGUID{0x107af0e0, 0xef1a, 0x4d19, [8]byte{0xab, 0xa8, 0x67, 0xa1, 0x63, 0x07, 0x3d, 0x13}}
	guidAV1        = d3dGUID{0xb8be4ccb, 0xcf53, 0x46ba, [8]byte{0x8d, 0x59, 0xd6, 0xb8, 0xa6, 0xda, 0x5d, 0x2a}}
)

//go:uintptrescapes
func comCall(obj uintptr, method int, args ...uintptr) uintptr {
	vt := *(*uintptr)(pointer(obj))
	fn := *(*uintptr)(pointer(vt + uintptr(method)*unsafe.Sizeof(uintptr(0))))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{obj}, args...)...)

	return r
}

func comRelease(objs ...*uintptr) {
	for _, o := range objs {
		if *o != 0 {
			comCall(*o, vtRelease)
			*o = 0
		}
	}
}

func hrFailed(hr uintptr) bool { return int32(hr) < 0 }

func pointer(p uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&p))
}

type d3dTextureDesc struct {
	width, height, mips, array, format, samples, quality, usage, bind, cpu, misc uint32
}

type d3dDecoderDesc struct {
	guid          d3dGUID
	width, height uint32
	format        uint32
}

type d3dDecoderConfig struct {
	encryption [3]d3dGUID
	raw        uint32
	other      [11]uint32
	minBuffers uint16
	specific   uint16
}

type d3dOutputViewDesc struct {
	guid      d3dGUID
	dimension uint32
	slice     uint32
}

type d3dBufferDesc struct {
	kind, index, offset, size, firstMB, numMB, width, height, stride, reserved uint32
	iv                                                                         uintptr
	ivSize                                                                     uint32
	partial                                                                    int32
	block                                                                      [3]uint32
}

type d3dMapped struct {
	data             uintptr
	rowPitch, depthP uint32
}

type d3dDecoder struct {
	mu sync.Mutex

	codec  Codec
	depth  int
	format uint32
	width  int
	height int

	device, context, video, vcontext, decoder, texture, staging uintptr
	mt                                                          uintptr
	live                                                        int
	views                                                       []uintptr
	free                                                        []int
	short                                                       bool
	mbs                                                         int

	cur    *d3dSurface
	pic    []byte
	matrix []byte
	stream []byte
	slices []byte
	status uint32

	open, closed bool
}

type d3dSurface struct {
	d        *d3dDecoder
	index    int
	mu       sync.Mutex
	decoded  bool
	released bool
}

func newSliceDecoder(c Config) (SliceDecoder, error) {
	if c.Codec != H264 && c.Codec != HEVC && c.Codec != VP9 && c.Codec != AV1 || c.Layout != 0 && c.Layout != 420 || c.Width <= 0 || c.Height <= 0 || c.Width > 8192 || c.Height > 8192 {
		return nil, ErrUnsupported
	}

	depth := max(c.Depth, 8)
	if depth != 8 && (depth != 10 || c.Codec == H264) {
		return nil, ErrUnsupported
	}

	d := &d3dDecoder{codec: c.Codec, depth: depth, format: dxgiNV12, status: 1}
	if depth > 8 {
		d.format = dxgiP010
	}

	if err := d.setup(c); err != nil {
		d.release()

		return nil, err
	}

	for i := range d.views {
		d.free = append(d.free, len(d.views)-1-i)
	}

	return d, nil
}

func (d *d3dDecoder) setup(c Config) error {
	if c.Device != 0 {
		d.device = c.Device
		comCall(d.device, 1)
	} else {
		if err := d3dCreateDevice.Find(); err != nil {
			return fmt.Errorf("%w: %w", ErrUnsupported, err)
		}

		var level uint32
		hr, _, _ := d3dCreateDevice.Call(0, d3dDriverHardware, 0, d3dVideoSupport, 0, 0, d3dSDKVersion, uintptr(unsafe.Pointer(&d.device)), uintptr(unsafe.Pointer(&level)), 0)
		if hrFailed(hr) || d.device == 0 {
			d.device = 0

			return fmt.Errorf("%w: D3D11CreateDevice %#x", ErrUnsupported, uint32(hr))
		}
	}

	if !hrFailed(comCall(d.device, 0, uintptr(unsafe.Pointer(&iidMultithread)), uintptr(unsafe.Pointer(&d.mt)))) && d.mt != 0 {
		comCall(d.mt, vtMultithreadSetProtected, 1)
	}

	comCall(d.device, vtDeviceGetImmediate, uintptr(unsafe.Pointer(&d.context)))

	if hrFailed(comCall(d.device, 0, uintptr(unsafe.Pointer(&iidVideoDevice)), uintptr(unsafe.Pointer(&d.video)))) || d.video == 0 {
		return fmt.Errorf("%w: no video device", ErrUnsupported)
	}

	if hrFailed(comCall(d.context, 0, uintptr(unsafe.Pointer(&iidVideoContext)), uintptr(unsafe.Pointer(&d.vcontext)))) || d.vcontext == 0 {
		return fmt.Errorf("%w: no video context", ErrUnsupported)
	}

	profile := guidH264

	switch {
	case d.codec == HEVC && d.depth > 8:
		profile = guidHEVCMain10
	case d.codec == HEVC:
		profile = guidHEVCMain
	case d.codec == VP9 && d.depth > 8:
		profile = guidVP9Ten
	case d.codec == VP9:
		profile = guidVP9
	case d.codec == AV1:
		profile = guidAV1
	}

	if !d.hasProfile(profile) {
		return fmt.Errorf("%w: no %v decoder", ErrUnsupported, d.codec)
	}

	var supported int32
	if hrFailed(comCall(d.video, vtVideoCheckFormat, uintptr(unsafe.Pointer(&profile)), uintptr(d.format), uintptr(unsafe.Pointer(&supported)))) || supported == 0 {
		return fmt.Errorf("%w: output format", ErrUnsupported)
	}

	align := 16
	if d.codec != H264 {
		align = 128
	}

	d.width, d.height = (c.Width+align-1)&^(align-1), (c.Height+align-1)&^(align-1)
	desc := d3dDecoderDesc{guid: profile, width: uint32(c.Width), height: uint32(c.Height), format: d.format}

	config, err := d.pickConfig(&desc)
	if err != nil {
		return err
	}

	d.views = make([]uintptr, min(c.surfaces(d3dHolds), d3dMaxViews))
	tex := d3dTextureDesc{width: uint32(d.width), height: uint32(d.height), mips: 1, array: uint32(len(d.views)), format: d.format, samples: 1, bind: d3dBindDecoder}
	if hr := comCall(d.device, vtDeviceCreateTexture2D, uintptr(unsafe.Pointer(&tex)), 0, uintptr(unsafe.Pointer(&d.texture))); hrFailed(hr) {
		return fmt.Errorf("%w: CreateTexture2D %#x", ErrUnsupported, uint32(hr))
	}

	stage := d3dTextureDesc{width: uint32(d.width), height: uint32(d.height), mips: 1, array: 1, format: d.format, samples: 1, usage: d3dUsageStaging, cpu: d3dCPURead}
	if hr := comCall(d.device, vtDeviceCreateTexture2D, uintptr(unsafe.Pointer(&stage)), 0, uintptr(unsafe.Pointer(&d.staging))); hrFailed(hr) {
		return fmt.Errorf("%w: staging texture %#x", ErrUnsupported, uint32(hr))
	}

	for i := range d.views {
		v := d3dOutputViewDesc{guid: profile, dimension: d3dDecodeDimension2D, slice: uint32(i)}
		if hr := comCall(d.video, vtVideoCreateOutputView, d.texture, uintptr(unsafe.Pointer(&v)), uintptr(unsafe.Pointer(&d.views[i]))); hrFailed(hr) {
			return fmt.Errorf("%w: decoder output view %#x", ErrUnsupported, uint32(hr))
		}
	}

	if hr := comCall(d.video, vtVideoCreateDecoder, uintptr(unsafe.Pointer(&desc)), uintptr(unsafe.Pointer(config)), uintptr(unsafe.Pointer(&d.decoder))); hrFailed(hr) {
		return fmt.Errorf("%w: CreateVideoDecoder %#x", ErrUnsupported, uint32(hr))
	}

	return nil
}

func (d *d3dDecoder) hasProfile(g d3dGUID) bool {
	n := int(uint32(comCall(d.video, vtVideoGetProfileCount)))
	for i := range n {
		var p d3dGUID
		if !hrFailed(comCall(d.video, vtVideoGetProfile, uintptr(i), uintptr(unsafe.Pointer(&p)))) && p == g {
			return true
		}
	}

	return false
}

func (d *d3dDecoder) pickConfig(desc *d3dDecoderDesc) (*d3dDecoderConfig, error) {
	var n uint32
	if hrFailed(comCall(d.video, vtVideoGetConfigCount, uintptr(unsafe.Pointer(desc)), uintptr(unsafe.Pointer(&n)))) || n == 0 {
		return nil, fmt.Errorf("%w: no decoder configuration", ErrUnsupported)
	}

	var best *d3dDecoderConfig

	for i := range n {
		c := new(d3dDecoderConfig)
		if hrFailed(comCall(d.video, vtVideoGetConfig, uintptr(unsafe.Pointer(desc)), uintptr(i), uintptr(unsafe.Pointer(c)))) {
			continue
		}

		if d.codec == H264 && c.raw == 2 {
			d.short = true

			return c, nil
		}

		if d.codec != H264 && c.raw == 1 && best == nil {
			best = c
		}
	}

	if best == nil {
		return nil, fmt.Errorf("%w: no short slice configuration", ErrUnsupported)
	}

	d.short = true

	return best, nil
}

func (d *d3dDecoder) release() {
	d.stopDecoding()
	comRelease(&d.staging, &d.texture, &d.context, &d.mt, &d.device)
}

func (d *d3dDecoder) stopDecoding() {
	for i := range d.views {
		comRelease(&d.views[i])
	}

	comRelease(&d.decoder, &d.vcontext, &d.video)
}

func (d *d3dDecoder) enter() {
	runtime.LockOSThread()

	if d.mt != 0 {
		comCall(d.mt, vtMultithreadEnter)
	}
}

func (d *d3dDecoder) leave() {
	if d.mt != 0 {
		comCall(d.mt, vtMultithreadLeave)
	}

	runtime.UnlockOSThread()
}

func (d *d3dDecoder) NewSurface() (Surface, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return nil, ErrClosed
	}

	n := len(d.free)
	if n == 0 {
		return nil, ErrHeld
	}

	i := d.free[n-1]
	d.free = d.free[:n-1]
	d.live++

	return &d3dSurface{d: d, index: i}, nil
}

func (d *d3dDecoder) target(s Surface) (*d3dSurface, error) {
	t, ok := s.(*d3dSurface)
	if !ok || t == nil || t.d != d || t.gone() {
		return nil, fmt.Errorf("%w: foreign surface", ErrUnsupported)
	}

	return t, nil
}

func (d *d3dDecoder) index(s Surface) (int, bool) {
	t, ok := s.(*d3dSurface)
	if !ok || t == nil || t.d != d || t.gone() {
		return 0, false
	}

	return t.index, true
}

func (d *d3dDecoder) BeginH264(p *H264Picture) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return ErrClosed
	}

	if d.codec != H264 || p.ChromaFormatIDC != 1 || p.BitDepth != 8 || p.BitDepthC != 8 {
		return fmt.Errorf("%w: picture format", ErrUnsupported)
	}

	t, err := d.target(p.Surface)
	if err != nil {
		return err
	}

	l0, l1, ok := ppsRefDefaults(p.PPSData)
	if !ok {
		return fmt.Errorf("%w: picture parameter set", ErrCorrupt)
	}

	b := make([]byte, 1040)
	le := binary.LittleEndian

	le.PutUint16(b[0:], uint16(p.WidthMbs-1))
	le.PutUint16(b[2:], uint16(p.HeightMbs-1))

	cur := byte(t.index)
	if p.Field && p.Bottom {
		cur |= 0x80
	}

	b[4] = cur
	b[5] = byte(p.MaxNumRefFrames)

	flags := bit16(p.Field, 0) | bit16(p.MBAFF, 1) | uint16(p.ChromaFormatIDC&3)<<4 | bit16(p.Reference, 6) |
		bit16(p.ConstrainedIntra, 7) | bit16(p.WeightedPred, 8) | uint16(p.WeightedBipredIDC&3)<<9 | 1<<11 |
		bit16(p.FrameMbsOnly, 12) | bit16(p.Transform8x8, 13) | bit16(p.MinLumaBiPred8x8, 14)
	le.PutUint16(b[6:], flags)

	b[8], b[9] = byte(p.BitDepth-8), byte(p.BitDepthC-8)
	le.PutUint32(b[12:], d.status)

	for i := range 16 {
		b[16+i] = 0xff
	}

	poc := p.POC
	le.PutUint32(b[32:], uint32(int32(poc[0])))
	le.PutUint32(b[36:], uint32(int32(poc[1])))

	var used uint32

	n := 0

	for _, r := range p.Refs {
		if n == 16 {
			break
		}

		i, ok := d.index(r.Surface)
		if !ok {
			continue
		}

		e := byte(i)
		if r.Long {
			e |= 0x80
		}

		b[16+n] = e
		le.PutUint32(b[40+8*n:], uint32(int32(r.POC[0])))
		le.PutUint32(b[44+8*n:], uint32(int32(r.POC[1])))
		le.PutUint16(b[176+2*n:], uint16(r.FrameIdx))

		if r.Used[0] {
			used |= 1 << (2 * n)
		}

		if r.Used[1] {
			used |= 2 << (2 * n)
		}

		n++
	}

	b[168] = byte(int8(p.PicInitQsMinus26))
	b[169] = byte(int8(p.ChromaQpOffset[0]))
	b[170] = byte(int8(p.ChromaQpOffset[1]))
	b[171] = 1
	b[172] = byte(int8(p.PicInitQpMinus26))
	b[173], b[174] = byte(l0), byte(l1)

	le.PutUint32(b[208:], used)
	le.PutUint16(b[214:], uint16(p.FrameNum))

	b[216] = byte(p.Log2MaxFrameNum - 4)
	b[217] = byte(p.PicOrderCntType)
	b[218] = byte(p.Log2MaxPicOrderCntLsb - 4)
	b[219] = bit8(p.DeltaPicOrderZero)
	b[220] = bit8(p.Direct8x8Inference)
	b[221] = bit8(p.CABAC)
	b[222] = bit8(p.BottomFieldPicOrder)
	b[225] = bit8(p.DeblockingControl)
	b[226] = bit8(p.Redundant)

	m := make([]byte, 6*16+2*64)
	for i := range 6 {
		for k, v := range p.Scaling4x4[i] {
			m[16*i+k] = v
		}
	}

	for i := range 2 {
		for k, v := range p.Scaling8x8[i] {
			m[96+64*i+k] = v
		}
	}

	d.mbs = p.WidthMbs * p.HeightMbs
	if p.Field {
		d.mbs /= 2
	}

	d.cur, d.pic, d.matrix, d.stream, d.slices, d.open = t, b, m, d.stream[:0], d.slices[:0], true

	return nil
}

func (d *d3dDecoder) SliceH264(s *H264Slice) error { return d.slice(s.Data) }

func (d *d3dDecoder) BeginHEVC(p *HEVCPicture) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return ErrClosed
	}

	q := &p.Params
	if d.codec != HEVC || q.ChromaFormatIDC != 1 || q.SeparatePlanes || q.rangeExtension() || q.BitDepth != q.BitDepthC || max(q.BitDepth, 8) != d.depth {
		return fmt.Errorf("%w: picture format", ErrUnsupported)
	}

	if len(q.ColumnWidths) > 20 || len(q.RowHeights) > 22 {
		return fmt.Errorf("%w: tiles", ErrUnsupported)
	}

	t, err := d.target(p.Surface)
	if err != nil {
		return err
	}

	b := make([]byte, 232)
	le := binary.LittleEndian

	le.PutUint16(b[0:], uint16(q.Width>>q.Log2MinCb))
	le.PutUint16(b[2:], uint16(q.Height>>q.Log2MinCb))
	le.PutUint16(b[4:], uint16(q.ChromaFormatIDC&3)|uint16(q.BitDepth-8)<<3|uint16(q.BitDepthC-8)<<6|
		uint16(q.Log2MaxPOCLsb-4)<<9|bit16(q.MaxNumReorder == 0, 13))

	b[6] = byte(t.index)
	b[7] = byte(q.MaxDecPicBuffering)
	b[8] = byte(q.Log2MinCb - 3)
	b[9] = byte(q.Log2Ctb - q.Log2MinCb)
	b[10] = byte(q.Log2MinTb - 2)
	b[11] = byte(q.Log2MaxTb - q.Log2MinTb)
	b[12] = byte(q.MaxTrHierarchyInter)
	b[13] = byte(q.MaxTrHierarchyIntra)
	b[14] = byte(q.NumShortTermSets)
	b[15] = byte(q.NumLongTermSPS)
	b[16] = byte(q.NumRefIdxDefault[0] - 1)
	b[17] = byte(q.NumRefIdxDefault[1] - 1)
	b[18] = byte(int8(q.InitQp - 26))
	b[19] = byte(q.NumDeltaPocsRef)
	le.PutUint16(b[20:], uint16(q.ShortTermSetBits))

	tools := bit32(q.ScalingList, 0) | bit32(q.AMP, 1) | bit32(q.SAO, 2) | bit32(q.PCM, 3) |
		bit32(q.LongTermRefs, 17) | bit32(q.TemporalMVP, 18) | bit32(q.StrongIntraSmoothing, 19) |
		bit32(q.DependentSlices, 20) | bit32(q.OutputFlag, 21) | uint32(q.NumExtraSliceHeaderBits&7)<<22 |
		bit32(q.SignDataHiding, 25) | bit32(q.CabacInit, 26)
	if q.PCM {
		tools |= uint32(q.PCMBitDepth-1)&15<<4 | uint32(q.PCMBitDepthC-1)&15<<8 |
			uint32(q.Log2MinPCM-3)&3<<12 | uint32(q.Log2MaxPCM-q.Log2MinPCM)&3<<14 | bit32(q.PCMLoopFilterDisabled, 16)
	}

	le.PutUint32(b[24:], tools)
	le.PutUint32(b[28:], bit32(q.ConstrainedIntra, 0)|bit32(q.TransformSkip, 1)|bit32(q.CuQpDelta, 2)|
		bit32(q.SliceChromaQpOffsets, 3)|bit32(q.WeightedPred, 4)|bit32(q.WeightedBipred, 5)|bit32(q.TransquantBypass, 6)|
		bit32(q.Tiles, 7)|bit32(q.EntropySync, 8)|bit32(q.LoopFilterTiles, 10)|bit32(q.LoopFilterSlices, 11)|
		bit32(q.DeblockingOverride, 12)|bit32(q.DeblockingDisabled, 13)|bit32(q.ListsModification, 14)|
		bit32(q.SliceHeaderExtension, 15)|bit32(q.IRAP, 16)|bit32(q.IDR, 17))

	b[32], b[33] = byte(int8(q.CbQpOffset)), byte(int8(q.CrQpOffset))

	if q.Tiles {
		b[34], b[35] = byte(len(q.ColumnWidths)-1), byte(len(q.RowHeights)-1)

		for i, v := range q.ColumnWidths[:max(len(q.ColumnWidths)-1, 0)] {
			le.PutUint16(b[36+2*i:], uint16(v-1))
		}

		for i, v := range q.RowHeights[:max(len(q.RowHeights)-1, 0)] {
			le.PutUint16(b[74+2*i:], uint16(v-1))
		}
	}

	b[116] = byte(q.DiffCuQpDeltaDepth)
	b[117], b[118] = byte(int8(q.BetaOffsetDiv2)), byte(int8(q.TcOffsetDiv2))
	b[119] = byte(q.Log2ParallelMerge - 2)
	le.PutUint32(b[120:], uint32(int32(q.POC)))

	for i := range 15 {
		b[124+i] = 0xff
	}

	for i := range 24 {
		b[200+i] = 0xff
	}

	var before, after, long []int

	n := 0

	for _, r := range p.Refs {
		if n == 15 {
			break
		}

		i, ok := d.index(r.Surface)
		if !ok {
			continue
		}

		e := byte(i)
		if r.Long {
			e |= 0x80
		}

		b[124+n] = e
		le.PutUint32(b[140+4*n:], uint32(int32(r.POC)))

		switch {
		case r.Before:
			before = append(before, n)
		case r.After:
			after = append(after, n)
		case r.LongCurr:
			long = append(long, n)
		}

		n++
	}

	for k, set := range [][]int{before, after, long} {
		for i, e := range set[:min(len(set), 8)] {
			b[200+8*k+i] = byte(e)
		}
	}

	le.PutUint32(b[228:], d.status)

	m := make([]byte, 6*16+6*64+6*64+2*64+6+2)
	d4, d8 := diagonal(4), diagonal(8)

	for i := range 6 {
		for k := range 16 {
			m[16*i+k] = q.Scaling4x4[i][d4[k]]
		}

		for k := range 64 {
			m[96+64*i+k] = q.Scaling8x8[i][d8[k]]
			m[480+64*i+k] = q.Scaling16x16[i][d8[k]]
		}
	}

	for i := range 2 {
		for k := range 64 {
			m[864+64*i+k] = q.Scaling32x32[i][d8[k]]
		}
	}

	copy(m[992:], q.ScalingDC16[:])
	copy(m[998:], q.ScalingDC32[:])

	if !q.ScalingList {
		m = nil
	}

	d.mbs = 0
	d.cur, d.pic, d.matrix, d.stream, d.slices, d.open = t, b, m, d.stream[:0], d.slices[:0], true

	return nil
}

func (d *d3dDecoder) SliceHEVC(s *HEVCSlice) error { return d.slice(s.Data) }

func (d *d3dDecoder) slice(n []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed || !d.open {
		return ErrClosed
	}

	if len(n) == 0 {
		return fmt.Errorf("%w: slice", ErrCorrupt)
	}

	at := len(d.stream)
	d.stream = append(d.stream, 0, 0, 1)
	d.stream = append(d.stream, n...)

	var e [10]byte
	binary.LittleEndian.PutUint32(e[0:], uint32(at))
	binary.LittleEndian.PutUint32(e[4:], uint32(len(d.stream)-at))
	d.slices = append(d.slices, e[:]...)

	return nil
}

func (d *d3dDecoder) DecodeAV1(p *AV1Picture) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return ErrClosed
	}

	q := &p.Params
	if d.codec != AV1 || q.Layout != 1 || max(q.BitDepth, 8) != d.depth || q.Width > d.width || q.Height > d.height ||
		q.TileCols > 64 || q.TileRows > 64 || len(q.TileWidths) != q.TileCols || len(q.TileHeights) != q.TileRows {
		return fmt.Errorf("%w: frame format", ErrUnsupported)
	}

	if len(p.Tiles) != q.TileCols*q.TileRows || len(p.Data) == 0 {
		return fmt.Errorf("%w: tiles", ErrCorrupt)
	}

	t, err := d.target(p.Surface)
	if err != nil {
		return err
	}

	var display *d3dSurface
	if q.Grain {
		if display, err = d.target(p.Display); err != nil || display == t {
			return fmt.Errorf("%w: display surface", ErrUnsupported)
		}
	}

	slots := [8]byte{}
	for i := range slots {
		slots[i] = 0xff
		if j, ok := d.index(p.Refs[i]); ok {
			slots[i] = byte(j)
		}
	}

	d.cur, d.pic, d.matrix, d.mbs = t, parametersAV1(q, t.index, slots, d.status), nil, 0
	d.stream = append(d.stream[:0], p.Data...)
	d.slices = d.slices[:0]

	for _, tile := range p.Tiles {
		if tile.Offset < 0 || tile.Size <= 0 || tile.Offset+tile.Size > len(p.Data) {
			return fmt.Errorf("%w: tile", ErrCorrupt)
		}

		var e [16]byte
		binary.LittleEndian.PutUint32(e[0:], uint32(tile.Offset))
		binary.LittleEndian.PutUint32(e[4:], uint32(tile.Size))
		binary.LittleEndian.PutUint16(e[8:], uint16(tile.Row))
		binary.LittleEndian.PutUint16(e[10:], uint16(tile.Col))
		e[14] = 0xff
		d.slices = append(d.slices, e[:]...)
	}

	d.open = true

	if err := d.end(); err != nil || display == nil {
		return err
	}

	d.enter()
	comCall(d.context, vtContextCopySubresourceRegion, d.texture, uintptr(display.index), 0, 0, 0, d.texture, uintptr(t.index), 0)
	d.leave()

	display.mu.Lock()
	display.decoded = true
	display.mu.Unlock()

	return nil
}

func parametersAV1(q *AV1Params, index int, slots [8]byte, status uint32) []byte {
	b := make([]byte, 912)
	le := binary.LittleEndian

	le.PutUint32(b[0:], uint32(q.Width))
	le.PutUint32(b[4:], uint32(q.Height))
	le.PutUint32(b[8:], uint32(q.MaxWidth))
	le.PutUint32(b[12:], uint32(q.MaxHeight))
	b[16], b[17], b[18], b[19] = byte(index), byte(q.SuperResDenom), byte(q.BitDepth), byte(q.Profile)

	b[20], b[21] = byte(q.TileCols), byte(q.TileRows)
	le.PutUint16(b[22:], uint16(q.ContextUpdateTileID))

	for i, w := range q.TileWidths {
		le.PutUint16(b[24+2*i:], uint16(w))
	}

	for i, h := range q.TileHeights {
		le.PutUint16(b[152+2*i:], uint16(h))
	}

	le.PutUint32(b[280:], bit32(q.SB128, 0)|bit32(q.IntraEdgeFilter, 1)|bit32(q.InterIntraCompound, 2)|bit32(q.MaskedCompound, 3)|
		bit32(q.WarpedMotion, 4)|bit32(q.DualFilter, 5)|bit32(q.JntComp, 6)|bit32(q.ScreenContentTools, 7)|
		bit32(q.ForceIntegerMV, 8)|bit32(q.CdefEnabled, 9)|bit32(q.RestorationEnabled, 10)|bit32(q.FilmGrainPresent, 11)|
		bit32(q.IntraBC, 12)|bit32(q.HighPrecisionMV, 13)|bit32(q.SwitchableMotionMode, 14)|bit32(q.FilterIntra, 15)|
		bit32(!q.RefreshContext, 16)|bit32(q.DisableCdfUpdate, 17)|bit32(q.ReferenceSelect, 18)|bit32(q.SkipMode, 19)|
		bit32(q.ReducedTxSet, 20)|bit32(q.SuperRes, 21)|uint32(q.TxMode&3)<<22|bit32(q.UseRefFrameMVs, 24)|
		bit32(q.RefFrameMVsEnabled, 25)|bit32(q.RefreshFlags != 0, 26))

	b[284] = byte(q.FrameType&3) | bit8(q.ShowFrame)<<2 | bit8(q.ShowableFrame)<<3 | bit8(q.Layout != 3)<<4 | bit8(q.Layout == 1)<<5 | bit8(q.Layout == 0)<<6
	b[285], b[286], b[287] = byte(q.PrimaryRefFrame), byte(q.OrderHint), byte(q.OrderHintBits)

	for i, r := range q.RefIdx {
		e := b[288+36*i:]
		le.PutUint32(e[0:], uint32(q.RefWidth[r&7]))
		le.PutUint32(e[4:], uint32(q.RefHeight[r&7]))

		for k, v := range q.GlobalMotion[i] {
			le.PutUint32(e[8+4*k:], uint32(v))
		}

		e[32] = bit8(q.GlobalMotionInvalid[i]) | byte(q.GlobalMotionType[i]&3)<<1
		e[33] = slots[r&7]
	}

	copy(b[540:548], slots[:])

	b[548], b[549], b[550], b[551] = byte(q.FilterLevel[0]), byte(q.FilterLevel[1]), byte(q.FilterLevelU), byte(q.FilterLevelV)
	b[552] = byte(q.Sharpness)
	b[553] = bit8(q.DeltaEnabled) | bit8(q.DeltaUpdate)<<1 | bit8(q.DeltaLFMulti)<<2 | bit8(q.DeltaLFPresent)<<3

	for i, v := range q.RefDeltas {
		b[554+i] = byte(int8(v))
	}

	b[562], b[563], b[564] = byte(int8(q.ModeDeltas[0])), byte(int8(q.ModeDeltas[1])), byte(q.DeltaLFResLog2)

	for i, v := range q.RestorationType {
		b[565+i] = byte(v)
	}

	le.PutUint16(b[568:], uint16(q.RestorationSize[0]))
	le.PutUint16(b[570:], uint16(q.RestorationSize[1]))
	le.PutUint16(b[572:], uint16(q.RestorationSize[1]))

	b[576] = bit8(q.DeltaQPresent) | byte(q.DeltaQResLog2&3)<<1
	b[577] = byte(q.BaseQIdx)
	b[578], b[579], b[580], b[581], b[582] = byte(int8(q.DeltaQYDC)), byte(int8(q.DeltaQUDC)), byte(int8(q.DeltaQVDC)), byte(int8(q.DeltaQUAC)), byte(int8(q.DeltaQVAC))
	b[583], b[584], b[585] = 0xff, 0xff, 0xff

	if q.QM {
		b[583], b[584], b[585] = byte(q.QMY), byte(q.QMU), byte(q.QMV)
	}

	b[588] = byte(max(q.CdefDamping-3, 0)&3) | byte(q.CdefBits&3)<<2

	for i := range 8 {
		b[589+i] = byte(q.CdefYStrengths[i]>>2) | byte(q.CdefYStrengths[i]&3)<<6
		b[597+i] = byte(q.CdefUVStrengths[i]>>2) | byte(q.CdefUVStrengths[i]&3)<<6
	}

	b[605] = byte(q.InterpFilter)

	b[606] = bit8(q.SegEnabled) | bit8(q.SegUpdateMap)<<1 | bit8(q.SegUpdateData)<<2 | bit8(q.SegTemporal)<<3
	copy(b[610:618], q.SegFeatureMask[:])

	for s := range 8 {
		for k := range 8 {
			le.PutUint16(b[618+16*s+2*k:], uint16(int16(q.SegFeatureData[s][k])))
		}
	}

	if q.Grain {
		le.PutUint16(b[746:], 1|uint16(q.GrainScalingShift-8)&3<<1|bit16(q.GrainChromaFromLuma, 3)|uint16(q.GrainARCoeffLag&3)<<4|
			uint16(q.GrainARCoeffShift-6)&3<<6|uint16(q.GrainScaleShift&3)<<8|bit16(q.GrainOverlap, 10)|
			bit16(q.GrainClipToRestrictedRange, 11)|bit16(q.MatrixCoefficients == 0, 12))
		le.PutUint16(b[748:], uint16(q.GrainSeed))

		for i := range 14 {
			b[750+2*i], b[751+2*i] = q.GrainY[i][0], q.GrainY[i][1]
		}

		for i := range 10 {
			b[779+2*i], b[780+2*i] = q.GrainCb[i][0], q.GrainCb[i][1]
			b[800+2*i], b[801+2*i] = q.GrainCr[i][0], q.GrainCr[i][1]
		}

		b[778], b[799], b[820] = byte(q.GrainNumY), byte(q.GrainNumCb), byte(q.GrainNumCr)

		for i, v := range q.GrainARY {
			b[821+i] = byte(int(v) + 128)
		}

		for i := range 25 {
			b[845+i], b[870+i] = byte(int(q.GrainARCb[i])+128), byte(int(q.GrainARCr[i])+128)
		}

		b[895], b[896], b[897], b[898] = byte(q.GrainCbMult), byte(q.GrainCbLumaMult), byte(q.GrainCrMult), byte(q.GrainCrLumaMult)
		le.PutUint16(b[900:], uint16(q.GrainCbOffset))
		le.PutUint16(b[902:], uint16(q.GrainCrOffset))
	}

	le.PutUint32(b[908:], status)

	return b
}

func (d *d3dDecoder) DecodeVP9(p *VP9Picture) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return ErrClosed
	}

	q := &p.Params
	if d.codec != VP9 || q.SubsamplingX != 1 || q.SubsamplingY != 1 || max(q.BitDepth, 8) != d.depth || q.Width > d.width || q.Height > d.height {
		return fmt.Errorf("%w: frame format", ErrUnsupported)
	}

	if q.HeaderSize+q.CompressedSize > len(p.Data) {
		return fmt.Errorf("%w: frame", ErrCorrupt)
	}

	t, err := d.target(p.Surface)
	if err != nil {
		return err
	}

	b := make([]byte, 208)
	le := binary.LittleEndian

	b[0] = byte(t.index)
	b[1] = byte(q.Profile)
	le.PutUint16(b[2:], bit16(!q.KeyFrame, 0)|bit16(q.ShowFrame, 1)|bit16(q.ErrorResilient, 2)|uint16(q.SubsamplingX&1)<<3|
		uint16(q.SubsamplingY&1)<<4|bit16(q.RefreshContext, 6)|bit16(q.ParallelMode, 7)|bit16(q.IntraOnly, 8)|
		uint16(q.ContextIdx&3)<<9|uint16(q.ResetContext&3)<<11|bit16(q.AllowHP, 13))
	le.PutUint32(b[4:], uint32(q.Width))
	le.PutUint32(b[8:], uint32(q.Height))
	b[12], b[13] = byte(q.BitDepth-8), byte(q.BitDepth-8)
	b[14] = byte(q.InterpFilter)

	slot := [8]byte{}
	for i := range 8 {
		slot[i] = 0xff

		if j, ok := d.index(p.Refs[i]); ok {
			slot[i] = byte(j)
		}

		b[16+i] = slot[i]
		le.PutUint32(b[24+4*i:], uint32(q.RefWidth[i]))
		le.PutUint32(b[56+4*i:], uint32(q.RefHeight[i]))
	}

	for i, r := range q.RefIdx {
		b[88+i] = slot[r&7]

		if !q.KeyFrame && !q.IntraOnly && b[88+i] == 0xff {
			return fmt.Errorf("%w: reference %d is not in this decoder", ErrUnsupported, r)
		}
	}

	for i, v := range q.SignBias {
		b[91+i] = bit8(v)
	}

	b[95], b[96] = byte(q.FilterLevel), byte(q.Sharpness)
	b[97] = bit8(q.DeltaEnabled) | bit8(q.UsePrevMVs)<<2

	for i, v := range q.RefDeltas {
		b[98+i] = byte(int8(v))
	}

	for i, v := range q.ModeDeltas {
		b[102+i] = byte(int8(v))
	}

	le.PutUint16(b[104:], uint16(int16(q.BaseQ)))
	b[106], b[107], b[108] = byte(int8(q.DeltaQYDC)), byte(int8(q.DeltaQUVDC)), byte(int8(q.DeltaQUVAC))
	b[109] = bit8(q.SegEnabled) | bit8(q.SegUpdateMap)<<1 | bit8(q.SegTemporal)<<2 | bit8(q.SegAbsDelta)<<3
	copy(b[110:117], q.SegTreeProbs[:])
	copy(b[117:120], q.SegPredProbs[:])

	for s := range 8 {
		for k := range 4 {
			le.PutUint16(b[120+8*s+2*k:], uint16(q.SegFeatureData[s][k]))
		}

		b[184+s] = q.SegFeatureMask[s]
	}

	b[192], b[193] = byte(q.TileColsLog2), byte(q.TileRowsLog2)
	le.PutUint16(b[194:], uint16(q.HeaderSize))
	le.PutUint16(b[196:], uint16(q.CompressedSize))
	le.PutUint32(b[204:], d.status)

	var e [10]byte
	le.PutUint32(e[4:], uint32(len(p.Data)))

	d.cur, d.pic, d.matrix, d.mbs = t, b, nil, 0
	d.stream = append(d.stream[:0], p.Data...)
	d.slices = append(d.slices[:0], e[:]...)
	d.open = true

	return d.end()
}

func (d *d3dDecoder) End() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.end()
}

func (d *d3dDecoder) end() error {
	if d.closed || !d.open {
		return ErrClosed
	}

	d.open = false
	t := d.cur
	d.cur = nil

	if len(d.slices) == 0 {
		return fmt.Errorf("%w: no slices", ErrCorrupt)
	}

	for len(d.stream)%128 != 0 {
		d.stream = append(d.stream, 0)
	}

	view := d.views[t.index]

	d.enter()
	defer d.leave()

	var hr uintptr

	for range 200 {
		if hr = comCall(d.vcontext, vtVideoContextBeginFrame, d.decoder, view, 0, 0); uint32(hr) != ePending {
			break
		}

		time.Sleep(time.Millisecond)
	}

	if hrFailed(hr) {
		return fmt.Errorf("%w: DecoderBeginFrame %#x", ErrDevice, uint32(hr))
	}

	bufs := []struct {
		kind uint32
		data []byte
	}{{d3dBufferPicture, d.pic}, {d3dBufferMatrix, d.matrix}, {d3dBufferSlices, d.slices}, {d3dBufferStream, d.stream}}

	if d.matrix == nil {
		bufs = slices.Delete(bufs, 1, 2)
	}

	descs := make([]d3dBufferDesc, len(bufs))

	var err error

	for i, b := range bufs {
		if err = d.fill(b.kind, b.data); err != nil {
			break
		}

		descs[i] = d3dBufferDesc{kind: b.kind, size: uint32(len(b.data))}
		if b.kind == d3dBufferSlices || b.kind == d3dBufferStream {
			descs[i].numMB = uint32(d.mbs)
		}
	}

	if err == nil {
		if hr := comCall(d.vcontext, vtVideoContextSubmit, d.decoder, uintptr(len(descs)), uintptr(unsafe.Pointer(&descs[0]))); hrFailed(hr) {
			err = fmt.Errorf("%w: SubmitDecoderBuffers %#x", ErrCorrupt, uint32(hr))
		}
	}

	runtime.KeepAlive(descs)

	if hr := comCall(d.vcontext, vtVideoContextEndFrame, d.decoder); hrFailed(hr) && err == nil {
		err = fmt.Errorf("%w: DecoderEndFrame %#x", ErrDevice, uint32(hr))
	}

	d.status++

	if err != nil {
		return err
	}

	t.mu.Lock()
	t.decoded = true
	t.mu.Unlock()

	return nil
}

func (d *d3dDecoder) fill(kind uint32, data []byte) error {
	var (
		size uint32
		ptr  uintptr
	)

	if hr := comCall(d.vcontext, vtVideoContextGetBuffer, d.decoder, uintptr(kind), uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&ptr))); hrFailed(hr) || ptr == 0 {
		return fmt.Errorf("%w: GetDecoderBuffer %#x", ErrDevice, uint32(hr))
	}

	if int(size) < len(data) {
		comCall(d.vcontext, vtVideoContextReleaseBuf, d.decoder, uintptr(kind))

		return fmt.Errorf("%w: buffer %d too small", ErrCorrupt, kind)
	}

	copy(unsafe.Slice((*byte)(pointer(ptr)), size), data)
	comCall(d.vcontext, vtVideoContextReleaseBuf, d.decoder, uintptr(kind))

	return nil
}

func (d *d3dDecoder) Reset() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return ErrClosed
	}

	return nil
}

func (d *d3dDecoder) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return nil
	}

	d.closed = true
	d.stopDecoding()

	if d.live == 0 {
		d.release()
	}

	return nil
}

func (s *d3dSurface) gone() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.released
}

func (s *d3dSurface) Size() (int, int) {
	return s.d.width, s.d.height
}

func (s *d3dSurface) Release() {
	s.mu.Lock()
	if s.released {
		s.mu.Unlock()

		return
	}

	s.released, s.decoded = true, false
	s.mu.Unlock()

	d := s.d
	d.mu.Lock()
	defer d.mu.Unlock()

	d.free = append(d.free, s.index)
	d.live--

	if d.closed && d.live == 0 {
		d.release()
	}
}

func (s *d3dSurface) Map(dst *Image) error {
	s.mu.Lock()
	released, decoded := s.released, s.decoded
	s.mu.Unlock()

	if released {
		return ErrClosed
	}

	if !decoded {
		return ErrCorrupt
	}

	d := s.d
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.texture == 0 {
		return ErrClosed
	}

	d.enter()
	defer d.leave()

	comCall(d.context, vtContextCopySubresourceRegion, d.staging, 0, 0, 0, 0, d.texture, uintptr(s.index), 0)

	var m d3dMapped
	if hr := comCall(d.context, vtContextMap, d.staging, 0, d3dMapRead, 0, uintptr(unsafe.Pointer(&m))); hrFailed(hr) {
		return fmt.Errorf("%w: Map %#x", ErrDevice, uint32(hr))
	}
	defer comCall(d.context, vtContextUnmap, d.staging, 0)

	pitch := int(m.rowPitch)
	all := unsafe.Slice((*byte)(pointer(m.data)), pitch*d.height*3/2)
	y, c := all[:pitch*d.height], all[pitch*d.height:]

	ok := false
	if d.format == dxgiP010 {
		ok = dst.SetP010(d.width, d.height, d.depth, y, c, pitch, pitch)
	} else {
		ok = dst.SetNV12(d.width, d.height, y, c, pitch, pitch)
	}

	if !ok {
		return fmt.Errorf("%w: mapped pitch %d, device %#x", ErrDevice, pitch, uint32(comCall(d.device, vtDeviceRemovedReason)))
	}

	return nil
}

// Texture returns the ID3D11Texture2D array and the slice that hold the picture.
func (s *d3dSurface) Texture() (uintptr, int) {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()

	return s.d.texture, s.index
}

func bit16(b bool, n uint) uint16 {
	if b {
		return 1 << n
	}

	return 0
}

func diagonal(n int) []int {
	out := make([]int, 0, n*n)

	for x, y := 0, 0; len(out) < n*n; {
		for y >= 0 {
			if x < n && y < n {
				out = append(out, y*n+x)
			}

			y--
			x++
		}

		y, x = x, 0
	}

	return out
}

func bit32(b bool, n uint) uint32 {
	if b {
		return 1 << n
	}

	return 0
}

func bit8(b bool) byte {
	if b {
		return 1
	}

	return 0
}

func ppsRefDefaults(pps []byte) (int, int, bool) {
	if len(pps) < 2 {
		return 0, 0, false
	}

	r := &rbspReader{b: unescape(pps[1:]), ok: true}
	r.ue()
	r.ue()
	r.bit()
	r.bit()

	if r.ue() != 0 {
		return 0, 0, false
	}

	l0, l1 := r.ue(), r.ue()

	return int(l0), int(l1), r.ok && l0 < 32 && l1 < 32
}
