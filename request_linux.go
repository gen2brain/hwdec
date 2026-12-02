//go:build amd64 || arm64 || riscv64 || loong64 || ppc64le

package hwdec

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

const (
	vidiocSExtCtrls     = 0xc0205648
	mediaIocDeviceInfo  = 0xc1007c00
	mediaIocRequestNew  = 0x80047c05
	mediaRequestQueue   = 0x7c80
	mediaRequestReinit  = 0x7c81
	bufFlagRequestFD    = 0x800000
	pixHEVCSlice        = 0x35363253
	pixNV12Col128       = 0x3231434e
	pixNV12Col128Ten    = 0x3033434e
	vidiocExpBuf        = 0xc0405610
	drmFormatNV12       = 0x3231564e
	drmFormatP030       = 0x30333050
	modSand128          = 0x0700000000000004
	cidHEVCSPS          = 0xa40a90
	cidHEVCPPS          = cidHEVCSPS + 1
	cidHEVCSlices       = cidHEVCSPS + 2
	cidHEVCMatrix       = cidHEVCSPS + 3
	cidHEVCDecode       = cidHEVCSPS + 4
	cidHEVCMode         = cidHEVCSPS + 5
	cidHEVCStartCode    = cidHEVCSPS + 6
	requestHolds        = 12
	requestOutputs      = 4
	requestOutputSize   = 4 << 20
	hevcSliceParamsSize = 280
)

type reqBuffer struct {
	data    []byte
	request int
}

type reqDecoder struct {
	mu sync.Mutex

	fd, media int
	depth     int

	width, height int
	colHeight     int
	format        uint32

	outputs  []reqBuffer
	next     int
	captures [][]byte
	exported []int
	bufs     []*DMABuf
	free     []int
	live     int
	stamp    uint64

	cur                      *reqSurface
	sps, pps, matrix, decode []byte
	slices                   []byte
	stream                   []byte
	open, closed, streamOn   bool

	ctl [20]byte
	ext [32]byte
}

type reqSurface struct {
	d     *reqDecoder
	index int

	mu       sync.Mutex
	stamp    uint64
	decoded  bool
	released bool
}

func newSliceDecoder(c Config) (SliceDecoder, error) {
	if c.Codec != HEVC || c.Layout != 0 && c.Layout != 420 || c.Width <= 0 || c.Height <= 0 {
		return nil, ErrUnsupported
	}

	depth := max(c.Depth, 8)
	if depth != 8 && depth != 10 {
		return nil, ErrUnsupported
	}

	video, media, err := findRequestDevice()
	if err != nil {
		return nil, err
	}

	d := &reqDecoder{fd: -1, media: -1, depth: depth}

	if err := d.setup(video, media, c); err != nil {
		d.release()

		return nil, err
	}

	return d, nil
}

func findRequestDevice() (string, string, error) {
	videos, _ := filepath.Glob("/dev/video*")
	medias, _ := filepath.Glob("/dev/media*")

	for _, v := range videos {
		fd, err := syscall.Open(v, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
		if err != nil {
			continue
		}

		var capability v4l2Capability

		ok := ioctl(fd, vidiocQueryCap, unsafe.Pointer(&capability)) == nil && hasFormat(fd, bufOutput, pixHEVCSlice)
		syscall.Close(fd)

		if !ok {
			continue
		}

		driver := cString(capability.driver[:])

		for _, m := range medias {
			mfd, err := syscall.Open(m, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
			if err != nil {
				continue
			}

			var info [256]byte

			same := ioctl(mfd, mediaIocDeviceInfo, unsafe.Pointer(&info)) == nil && cString(info[:16]) == driver
			syscall.Close(mfd)

			if same {
				return v, m, nil
			}
		}
	}

	return "", "", fmt.Errorf("%w: no V4L2 stateless HEVC decoder", ErrUnsupported)
}

func cString(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}

	return string(b)
}

func (d *reqDecoder) setup(video, media string, c Config) error {
	var err error

	if d.fd, err = syscall.Open(video, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0); err != nil {
		return fmt.Errorf("%w: %w", ErrUnsupported, err)
	}

	if d.media, err = syscall.Open(media, syscall.O_RDWR|syscall.O_CLOEXEC, 0); err != nil {
		return fmt.Errorf("%w: %w", ErrUnsupported, err)
	}

	out := v4l2Format{typ: bufOutput, width: uint32(c.Width), height: uint32(c.Height), pixelFormat: pixHEVCSlice, numPlanes: 1}
	out.planes[0].sizeImage = requestOutputSize

	if err := ioctl(d.fd, vidiocSFmt, unsafe.Pointer(&out)); err != nil {
		return fmt.Errorf("%w: output format: %w", ErrUnsupported, err)
	}

	if err := d.control(-1, cidHEVCMode, 1, nil); err != nil {
		return fmt.Errorf("%w: decode mode: %w", ErrUnsupported, err)
	}

	if err := d.control(-1, cidHEVCStartCode, 1, nil); err != nil {
		return fmt.Errorf("%w: start code: %w", ErrUnsupported, err)
	}

	d.sps = make([]byte, 40)
	sps := d.sps
	binary.LittleEndian.PutUint16(sps[2:], uint16(c.Width))
	binary.LittleEndian.PutUint16(sps[4:], uint16(c.Height))
	sps[6], sps[7] = byte(d.depth-8), byte(d.depth-8)
	sps[8] = 4
	sps[13], sps[15] = 3, 3
	sps[24] = 1

	if err := d.control(-1, cidHEVCSPS, 0, sps); err != nil {
		return fmt.Errorf("%w: sequence parameters: %w", ErrUnsupported, err)
	}

	d.format = pixNV12Col128
	if d.depth > 8 {
		d.format = pixNV12Col128Ten
	}

	capture := v4l2Format{typ: bufCapture, width: uint32(c.Width), height: uint32(c.Height), pixelFormat: d.format, numPlanes: 1}
	if err := ioctl(d.fd, vidiocSFmt, unsafe.Pointer(&capture)); err != nil || capture.pixelFormat != d.format {
		return fmt.Errorf("%w: capture format", ErrUnsupported)
	}

	d.width, d.height = int(capture.width), int(capture.height)
	d.colHeight = int(capture.planes[0].bytesPerLine)

	if d.colHeight < d.height+(d.height+1)/2 {
		return fmt.Errorf("%w: column height %d", ErrUnsupported, d.colHeight)
	}

	outs, err := d.mapBuffers(bufOutput, requestOutputs)
	for _, b := range outs {
		d.outputs = append(d.outputs, reqBuffer{data: b, request: -1})
	}

	if err != nil {
		return err
	}

	for i := range d.outputs {
		var fd int32
		if err := ioctl(d.media, mediaIocRequestNew, unsafe.Pointer(&fd)); err != nil {
			return fmt.Errorf("%w: media request: %w", ErrUnsupported, err)
		}

		d.outputs[i].request = int(fd)
	}

	if d.captures, err = d.mapBuffers(bufCapture, c.surfaces(requestHolds)); err != nil {
		return err
	}

	format := uint32(drmFormatNV12)
	if d.depth > 8 {
		format = drmFormatP030
	}

	for i := range d.captures {
		var e [64]byte

		le := binary.LittleEndian
		le.PutUint32(e[0:], bufCapture)
		le.PutUint32(e[4:], uint32(i))
		le.PutUint32(e[12:], syscall.O_CLOEXEC|syscall.O_RDONLY)

		if ioctl(d.fd, vidiocExpBuf, unsafe.Pointer(&e[0])) != nil {
			d.bufs = nil

			break
		}

		fd := int(int32(le.Uint32(e[16:])))
		d.exported = append(d.exported, fd)
		d.bufs = append(d.bufs, &DMABuf{Format: format, Modifier: modSand128, Width: d.width, Height: d.height,
			Planes: []DMABufPlane{{FD: fd, Pitch: d.colHeight}, {FD: fd, Offset: d.height * 128, Pitch: d.colHeight}}})
	}

	for i := range d.captures {
		d.free = append(d.free, len(d.captures)-1-i)
	}

	for _, t := range []uint32{bufOutput, bufCapture} {
		typ := t
		if err := ioctl(d.fd, vidiocStreamOn, unsafe.Pointer(&typ)); err != nil {
			return fmt.Errorf("%w: stream on: %w", ErrUnsupported, err)
		}
	}

	d.streamOn = true

	return nil
}

func (d *reqDecoder) mapBuffers(typ uint32, n int) ([][]byte, error) {
	req := v4l2RequestBuffers{count: uint32(n), typ: typ, memory: memoryMmap}
	if err := ioctl(d.fd, vidiocReqBufs, unsafe.Pointer(&req)); err != nil || req.count == 0 {
		return nil, fmt.Errorf("%w: buffers: %v", ErrUnsupported, err)
	}

	var out [][]byte

	for i := range req.count {
		var plane v4l2Plane

		b := v4l2Buffer{index: i, typ: typ, memory: memoryMmap, planes: &plane, length: 1}
		if err := ioctl(d.fd, vidiocQueryBuf, unsafe.Pointer(&b)); err != nil {
			return out, fmt.Errorf("%w: query buffer: %w", ErrUnsupported, err)
		}

		m, err := syscall.Mmap(d.fd, int64(plane.offset), int(plane.length), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
		if err != nil {
			return out, fmt.Errorf("%w: mmap: %w", ErrUnsupported, err)
		}

		out = append(out, m)
	}

	return out, nil
}

func (d *reqDecoder) control(request int, id uint32, value int32, payload []byte) error {
	c, e := &d.ctl, &d.ext
	*c, *e = [20]byte{}, [32]byte{}

	le := binary.LittleEndian
	le.PutUint32(c[0:], id)

	if payload != nil {
		le.PutUint32(c[4:], uint32(len(payload)))
		le.PutUint64(c[12:], uint64(uintptr(unsafe.Pointer(&payload[0]))))
	} else {
		le.PutUint32(c[12:], uint32(value))
	}

	le.PutUint32(e[4:], 1)

	if request >= 0 {
		le.PutUint32(e[0:], 0xf010000)
		le.PutUint32(e[12:], uint32(request))
	}

	le.PutUint64(e[24:], uint64(uintptr(unsafe.Pointer(&c[0]))))

	err := ioctl(d.fd, vidiocSExtCtrls, unsafe.Pointer(&e[0]))
	runtime.KeepAlive(payload)

	return err
}

func (d *reqDecoder) release() {
	if d.streamOn {
		for _, t := range []uint32{bufOutput, bufCapture} {
			typ := t
			_ = ioctl(d.fd, vidiocStreamOff, unsafe.Pointer(&typ))
		}

		d.streamOn = false
	}

	for _, b := range d.outputs {
		syscall.Munmap(b.data)

		if b.request >= 0 {
			syscall.Close(b.request)
		}
	}

	for _, b := range d.captures {
		syscall.Munmap(b)
	}

	for _, fd := range d.exported {
		syscall.Close(fd)
	}

	d.exported, d.bufs = nil, nil

	d.outputs, d.captures = nil, nil

	if d.fd >= 0 {
		syscall.Close(d.fd)
		d.fd = -1
	}

	if d.media >= 0 {
		syscall.Close(d.media)
		d.media = -1
	}
}

func (d *reqDecoder) NewSurface() (Surface, error) {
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

	return &reqSurface{d: d, index: i}, nil
}

func (d *reqDecoder) BeginH264(*H264Picture) error { return fmt.Errorf("%w: H.264", ErrUnsupported) }

func (d *reqDecoder) SliceH264(*H264Slice) error { return fmt.Errorf("%w: H.264", ErrUnsupported) }

func (d *reqDecoder) surface(s Surface) (*reqSurface, bool) {
	t, ok := s.(*reqSurface)
	if !ok || t == nil || t.d != d {
		return nil, false
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	return t, !t.released
}

func (d *reqDecoder) BeginHEVC(p *HEVCPicture) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return ErrClosed
	}

	q := &p.Params
	if q.ChromaFormatIDC != 1 || q.SeparatePlanes || q.rangeExtension() || q.BitDepth != q.BitDepthC || max(q.BitDepth, 8) != d.depth ||
		q.Width > d.width || q.Height > d.height {
		return fmt.Errorf("%w: picture format", ErrUnsupported)
	}

	if len(q.ColumnWidths) > 20 || len(q.RowHeights) > 22 || len(p.Refs) > 16 {
		return fmt.Errorf("%w: tiles or references", ErrUnsupported)
	}

	t, ok := d.surface(p.Surface)
	if !ok {
		return fmt.Errorf("%w: foreign surface", ErrUnsupported)
	}

	le := binary.LittleEndian

	sps := make([]byte, 40)
	le.PutUint16(sps[2:], uint16(q.Width))
	le.PutUint16(sps[4:], uint16(q.Height))
	sps[6], sps[7] = byte(q.BitDepth-8), byte(q.BitDepthC-8)
	sps[8] = byte(q.Log2MaxPOCLsb - 4)
	sps[9] = byte(q.MaxDecPicBuffering)
	sps[10] = byte(q.MaxNumReorder)
	sps[12] = byte(q.Log2MinCb - 3)
	sps[13] = byte(q.Log2Ctb - q.Log2MinCb)
	sps[14] = byte(q.Log2MinTb - 2)
	sps[15] = byte(q.Log2MaxTb - q.Log2MinTb)
	sps[16] = byte(q.MaxTrHierarchyInter)
	sps[17] = byte(q.MaxTrHierarchyIntra)

	if q.PCM {
		sps[18], sps[19] = byte(q.PCMBitDepth-1), byte(q.PCMBitDepthC-1)
		sps[20], sps[21] = byte(q.Log2MinPCM-3), byte(q.Log2MaxPCM-q.Log2MinPCM)
	}

	sps[22], sps[23] = byte(q.NumShortTermSets), byte(q.NumLongTermSPS)
	sps[24] = byte(q.ChromaFormatIDC)
	sps[25] = byte(max(q.MaxSubLayers-1, 0))
	le.PutUint64(sps[32:], flags64(q.SeparatePlanes, q.ScalingList, q.AMP, q.SAO, q.PCM, q.PCMLoopFilterDisabled,
		q.LongTermRefs, q.TemporalMVP, q.StrongIntraSmoothing))

	pps := make([]byte, 64)
	pps[1] = byte(q.NumExtraSliceHeaderBits)
	pps[2], pps[3] = byte(q.NumRefIdxDefault[0]-1), byte(q.NumRefIdxDefault[1]-1)
	pps[4] = byte(int8(q.InitQp - 26))
	pps[5] = byte(q.DiffCuQpDeltaDepth)
	pps[6], pps[7] = byte(int8(q.CbQpOffset)), byte(int8(q.CrQpOffset))

	if q.Tiles {
		pps[8], pps[9] = byte(len(q.ColumnWidths)-1), byte(len(q.RowHeights)-1)

		for i, v := range q.ColumnWidths[:max(len(q.ColumnWidths)-1, 0)] {
			pps[10+i] = byte(v - 1)
		}

		for i, v := range q.RowHeights[:max(len(q.RowHeights)-1, 0)] {
			pps[30+i] = byte(v - 1)
		}
	}

	pps[52], pps[53] = byte(int8(q.BetaOffsetDiv2)), byte(int8(q.TcOffsetDiv2))
	pps[54] = byte(q.Log2ParallelMerge - 2)
	le.PutUint64(pps[56:], flags64(q.DependentSlices, q.OutputFlag, q.SignDataHiding, q.CabacInit, q.ConstrainedIntra,
		q.TransformSkip, q.CuQpDelta, q.SliceChromaQpOffsets, q.WeightedPred, q.WeightedBipred, q.TransquantBypass,
		q.Tiles, q.EntropySync, q.LoopFilterTiles, q.LoopFilterSlices, q.DeblockingOverride, q.DeblockingDisabled,
		q.ListsModification, q.SliceHeaderExtension, true))

	dec := make([]byte, 328)
	le.PutUint32(dec[0:], uint32(int32(q.POC)))
	le.PutUint16(dec[4:], uint16(q.ShortTermSetBits))
	dec[60] = byte(q.NumDeltaPocsRef)

	var before, after, long []byte

	for i, r := range p.Refs {
		e := dec[64+16*i:]

		var stamp uint64
		if s, ok := d.surface(r.Surface); ok {
			stamp = s.timestamp()
		}

		le.PutUint64(e[0:], stamp)

		if r.Long {
			e[8] = 1
		}

		le.PutUint32(e[12:], uint32(int32(r.POC)))

		switch {
		case r.Before:
			before = append(before, byte(i))
		case r.After:
			after = append(after, byte(i))
		case r.LongCurr:
			long = append(long, byte(i))
		}
	}

	dec[8] = byte(len(p.Refs))
	dec[9], dec[10], dec[11] = byte(len(before)), byte(len(after)), byte(len(long))
	copy(dec[12:28], before)
	copy(dec[28:44], after)
	copy(dec[44:60], long)
	le.PutUint64(dec[320:], flags64(q.IRAP, q.IDR))

	d.matrix = nil
	if q.ScalingList {
		m := make([]byte, 1000)
		for i := range 6 {
			copy(m[16*i:], q.Scaling4x4[i][:])
			copy(m[96+64*i:], q.Scaling8x8[i][:])
			copy(m[480+64*i:], q.Scaling16x16[i][:])
		}

		for i := range 2 {
			copy(m[864+64*i:], q.Scaling32x32[i][:])
		}

		copy(m[992:], q.ScalingDC16[:])
		copy(m[998:], q.ScalingDC32[:])
		d.matrix = m
	}

	d.cur, d.sps, d.pps, d.decode = t, sps, pps, dec
	d.slices, d.stream, d.open = d.slices[:0], d.stream[:0], true

	return nil
}

func flags64(bits ...bool) uint64 {
	var f uint64

	for i, b := range bits {
		if b {
			f |= 1 << i
		}
	}

	return f
}

func (d *reqDecoder) SliceHEVC(s *HEVCSlice) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed || !d.open {
		return ErrClosed
	}

	p := &s.Params
	if len(s.Data) < 3 || p.HeaderSize+p.HeaderEPB > len(s.Data) || p.NumRefIdx[0] > 16 || p.NumRefIdx[1] > 16 {
		return fmt.Errorf("%w: slice", ErrCorrupt)
	}

	le := binary.LittleEndian
	b := make([]byte, hevcSliceParamsSize)

	at := len(d.stream) + 3
	le.PutUint32(b[0:], uint32(8*(at+len(s.Data))))
	le.PutUint32(b[4:], uint32(at+p.HeaderSize+p.HeaderEPB))
	le.PutUint32(b[8:], uint32(p.EntryPoints))
	b[12] = s.Data[0] >> 1 & 0x3f
	b[13] = s.Data[1] & 7
	b[14] = byte(p.Type)
	b[15] = byte(p.ColorPlane)
	le.PutUint32(b[16:], le.Uint32(d.decode[0:]))
	b[20], b[21] = byte(max(p.NumRefIdx[0]-1, 0)), byte(max(p.NumRefIdx[1]-1, 0))
	b[22] = byte(p.CollocatedRefIdx)
	b[23] = byte(5 - p.MaxNumMergeCand)
	b[24] = byte(int8(p.QpDelta))
	b[25], b[26] = byte(int8(p.CbQpOffset)), byte(int8(p.CrQpOffset))
	b[30], b[31] = byte(int8(p.BetaOffsetDiv2)), byte(int8(p.TcOffsetDiv2))
	le.PutUint32(b[36:], uint32(p.Address))

	for l := range 2 {
		for k := range min(p.NumRefIdx[l], 16) {
			v := byte(0xff)
			if k < len(s.List[l]) && s.List[l][k] >= 0 {
				v = byte(s.List[l][k])
			}

			b[40+16*l+k] = v
		}
	}

	le.PutUint16(b[72:], le.Uint16(d.decode[4:]))

	if p.Weighted {
		w := b[76:]

		for l := range 2 {
			base := 96 * l
			for k := range 16 {
				w[base+k] = byte(int8(int(p.LumaWeight[l][k]) - 1<<p.LumaLog2))
				w[base+16+k] = byte(int8(p.LumaOffset[l][k]))

				for c := range 2 {
					w[base+32+2*k+c] = byte(int8(int(p.ChromaWeight[l][k][c]) - 1<<p.ChromaLog2))
					w[base+64+2*k+c] = byte(int8(p.ChromaOffset[l][k][c]))
				}
			}
		}

		w[192] = byte(p.LumaLog2)
		w[193] = byte(int8(p.ChromaLog2 - p.LumaLog2))
	}

	le.PutUint64(b[272:], flags64(p.SAOLuma, p.SAOChroma, p.TemporalMVP, p.MVDL1Zero, p.CabacInit, p.CollocatedL0,
		false, p.DeblockingDisabled, p.LoopFilterAcross, p.Dependent))

	d.slices = append(d.slices, b...)
	d.stream = append(d.stream, 0, 0, 1)
	d.stream = append(d.stream, s.Data...)

	return nil
}

func (d *reqDecoder) End() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed || !d.open {
		return ErrClosed
	}

	d.open = false
	t := d.cur
	d.cur = nil

	if len(d.slices) == 0 {
		return nil
	}

	slot := d.next
	out := &d.outputs[slot]
	d.next = (d.next + 1) % len(d.outputs)

	if len(d.stream) > len(out.data) {
		return fmt.Errorf("%w: picture of %d bytes", ErrUnsupported, len(d.stream))
	}

	copy(out.data, d.stream)

	req := out.request

	for _, c := range []struct {
		id      uint32
		payload []byte
	}{{cidHEVCSPS, d.sps}, {cidHEVCPPS, d.pps}, {cidHEVCDecode, d.decode}, {cidHEVCSlices, d.slices}, {cidHEVCMatrix, d.matrix}} {
		if c.payload == nil {
			continue
		}

		if err := d.control(req, c.id, 0, c.payload); err != nil {
			_ = ioctl(req, mediaRequestReinit, nil)

			return fmt.Errorf("%w: control %#x: %w", ErrDevice, c.id, err)
		}
	}

	var capPlane v4l2Plane

	capture := v4l2Buffer{index: uint32(t.index), typ: bufCapture, memory: memoryMmap, planes: &capPlane, length: 1}
	if err := ioctl(d.fd, vidiocQBuf, unsafe.Pointer(&capture)); err != nil {
		return d.recover(fmt.Errorf("%w: queue capture: %w", ErrDevice, err))
	}

	d.stamp++
	stamp := d.stamp

	outPlane := v4l2Plane{bytesUsed: uint32(len(d.stream))}
	output := v4l2Buffer{index: uint32(slot), typ: bufOutput, memory: memoryMmap,
		planes: &outPlane, length: 1, flags: bufFlagRequestFD, requestFD: int32(req)}
	output.sec, output.usec = int64(stamp/1000000), int64(stamp%1000000)

	if err := ioctl(d.fd, vidiocQBuf, unsafe.Pointer(&output)); err != nil {
		return d.recover(fmt.Errorf("%w: queue output: %w", ErrDevice, err))
	}

	if err := ioctl(req, mediaRequestQueue, nil); err != nil {
		return d.recover(fmt.Errorf("%w: queue request: %w", ErrDevice, err))
	}

	if err := d.wait(req); err != nil {
		return d.recover(err)
	}

	var dqOut v4l2Plane

	done := v4l2Buffer{typ: bufOutput, memory: memoryMmap, planes: &dqOut, length: 1}
	_ = ioctl(d.fd, vidiocDQBuf, unsafe.Pointer(&done))

	var dqCap v4l2Plane

	got := v4l2Buffer{typ: bufCapture, memory: memoryMmap, planes: &dqCap, length: 1}
	if err := ioctl(d.fd, vidiocDQBuf, unsafe.Pointer(&got)); err != nil {
		return d.recover(fmt.Errorf("%w: dequeue capture: %w", ErrDevice, err))
	}

	_ = ioctl(req, mediaRequestReinit, nil)

	t.mu.Lock()
	t.stamp = stamp * 1000
	t.decoded = got.flags&flagError == 0 && got.index == uint32(t.index)
	t.mu.Unlock()

	return nil
}

func (d *reqDecoder) wait(req int) error {
	for range 100 {
		ev, err := poll(req, pollPri, 50)
		if err != nil {
			return fmt.Errorf("%w: wait: %w", ErrDevice, err)
		}

		if ev&pollPri != 0 {
			return nil
		}
	}

	return fmt.Errorf("%w: picture not decoded in 5 s", ErrDevice)
}

func (d *reqDecoder) recover(err error) error {
	for _, t := range []uint32{bufOutput, bufCapture} {
		typ := t
		_ = ioctl(d.fd, vidiocStreamOff, unsafe.Pointer(&typ))
	}

	for _, b := range d.outputs {
		_ = ioctl(b.request, mediaRequestReinit, nil)
	}

	for _, t := range []uint32{bufOutput, bufCapture} {
		typ := t
		_ = ioctl(d.fd, vidiocStreamOn, unsafe.Pointer(&typ))
	}

	return err
}

func (d *reqDecoder) Reset() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return ErrClosed
	}

	return nil
}

func (d *reqDecoder) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return nil
	}

	d.closed = true

	if d.live == 0 {
		d.release()
	}

	return nil
}

func (s *reqSurface) timestamp() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.decoded {
		return 0
	}

	return s.stamp
}

func (s *reqSurface) Size() (int, int) { return s.d.width, s.d.height }

// DMABuf returns the memory of the picture, NV12 or P030 in 128-byte columns.
func (s *reqSurface) DMABuf() (*DMABuf, error) {
	s.mu.Lock()
	released, decoded := s.released, s.decoded
	s.mu.Unlock()

	if released {
		return nil, ErrClosed
	}

	if !decoded {
		return nil, ErrCorrupt
	}

	d := s.d
	d.mu.Lock()
	defer d.mu.Unlock()

	if s.index >= len(d.bufs) {
		return nil, ErrUnsupported
	}

	return d.bufs[s.index], nil
}

func (s *reqSurface) Release() {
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

func (s *reqSurface) Map(dst *Image) error {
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

	if s.index >= len(d.captures) {
		return ErrClosed
	}

	src := d.captures[s.index]
	w, h, ch := d.width, d.height, d.colHeight

	if d.depth > 8 {
		return col128Ten(dst, src, w, h, ch)
	}

	return col128(dst, src, w, h, ch)
}

func col128(dst *Image, src []byte, w, h, ch int) error {
	cols := (w + 127) / 128
	if len(src) < cols*128*ch {
		return ErrCorrupt
	}

	dst.resize(w, h, 8)

	for y := range h {
		row := dst.Y[y*dst.StrideY:][:w]
		for c := range cols {
			n := min(128, w-128*c)
			copy(row[128*c:][:n], src[c*128*ch+y*128:][:n])
		}
	}

	cw := (w + 1) / 2
	for y := range (h + 1) / 2 {
		cb, cr := dst.Cb[y*dst.StrideC:][:cw], dst.Cr[y*dst.StrideC:][:cw]
		for x := range cw {
			o := (2*x)/128*128*ch + (h+y)*128 + (2*x)%128
			cb[x], cr[x] = src[o], src[o+1]
		}
	}

	return nil
}

func col128Ten(dst *Image, src []byte, w, h, ch int) error {
	cols := (w + 95) / 96
	if len(src) < cols*128*ch {
		return ErrCorrupt
	}

	dst.resize(w, h, 10)

	sample := func(line, x int) uint16 {
		o := x/96*128*ch + line*128 + x%96/3*4
		word := binary.LittleEndian.Uint32(src[o:])

		return uint16(word >> (10 * uint(x%3)) & 0x3ff)
	}

	for y := range h {
		row := dst.Y16[y*dst.StrideY:][:w]
		for x := range w {
			row[x] = sample(y, x)
		}
	}

	cw := (w + 1) / 2
	for y := range (h + 1) / 2 {
		cb, cr := dst.Cb16[y*dst.StrideC:][:cw], dst.Cr16[y*dst.StrideC:][:cw]
		for x := range cw {
			cb[x], cr[x] = sample(h+y, 2*x), sample(h+y, 2*x+1)
		}
	}

	return nil
}

func (d *reqDecoder) DecodeVP9(*VP9Picture) error { return fmt.Errorf("%w: VP9", ErrUnsupported) }

func (d *reqDecoder) DecodeAV1(*AV1Picture) error { return fmt.Errorf("%w: AV1", ErrUnsupported) }
