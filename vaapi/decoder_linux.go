//go:build amd64 || arm64

package vaapi

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"unsafe"

	"github.com/gen2brain/hwdec"
)

type decoder struct {
	mu sync.Mutex

	dev           *os.File
	hasConfig     bool
	hasContext    bool
	dpy           uintptr
	config        uint32
	context       uint32
	width, height int
	codec         hwdec.Codec
	depth         int
	layout        int
	rext          bool
	format        uint32
	fourcc        uint32

	vpConfig, vpContext uint32
	vpReady             bool
	vpRect, vpOut       vaRectangle
	twins               map[twinKey]uint32
	converted           map[twinKey]bool

	slice     *vaSliceParameterHEVCExt
	sliceData uint32

	shared map[uint32]*hwdec.DMABuf
	live   int

	free   []uint32
	all    []uint32
	bufs   []uint32
	open   bool
	closed bool
}

type surface struct {
	d        *decoder
	id       uint32
	released bool
}

func open(c hwdec.Config) (hwdec.SliceDecoder, error) {
	if err := load(); err != nil {
		return nil, fmt.Errorf("%w: %w", hwdec.ErrUnsupported, err)
	}

	paths, _ := filepath.Glob("/dev/dri/renderD*")
	slices.Sort(paths)

	failed := error(hwdec.ErrUnsupported)

	for _, path := range paths {
		d, err := openDevice(path, c)
		if err == nil {
			return d, nil
		}

		failed = err
	}

	return nil, failed
}

func openDevice(path string, c hwdec.Config) (*decoder, error) {
	depth, layout := max(c.Depth, 8), c.Layout
	if layout == 0 {
		layout = 420
	}

	if format, _ := surfaceFormat(depth, layout); format == 0 || len(profiles(c.Codec, depth, layout)) == 0 || c.Width <= 0 || c.Height <= 0 || c.Width > 16384 || c.Height > 16384 {
		return nil, hwdec.ErrUnsupported
	}

	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", hwdec.ErrUnsupported, err)
	}

	d := &decoder{twins: map[twinKey]uint32{}, converted: map[twinKey]bool{}, dev: f, width: c.Width, height: c.Height, codec: c.Codec, depth: depth, layout: layout, shared: map[uint32]*hwdec.DMABuf{}}

	if err := d.start(c); err != nil {
		d.Close()

		return nil, fmt.Errorf("%w: %w", hwdec.ErrUnsupported, err)
	}

	return d, nil
}

func (d *decoder) start(c hwdec.Config) error {
	dpy := vaGetDisplayDRM(int32(d.dev.Fd()))
	if dpy == 0 {
		return errors.New("no display")
	}

	vaSetInfoCallback(dpy, 0, 0)
	vaSetErrorCallback(dpy, 0, 0)

	var major, minor int32
	if err := check("vaInitialize", vaInitialize(dpy, &major, &minor)); err != nil {
		vaTerminate(dpy)

		return err
	}

	d.dpy = dpy

	profile := int32(-1)

	list := make([]int32, max(vaMaxNumProfiles(dpy), 1))

	var n int32
	if err := check("vaQueryConfigProfiles", vaQueryConfigProfiles(dpy, &list[0], &n)); err != nil {
		return err
	}

	for _, p := range profiles(c.Codec, d.depth, d.layout) {
		if slices.Contains(list[:n], p) {
			profile = p
			d.rext = c.Codec == hwdec.HEVC && p != profileHEVCMain && p != profileHEVCMain10

			break
		}
	}

	if profile < 0 {
		return errors.New("no profile")
	}

	entries := make([]int32, max(vaMaxNumEntrypoints(dpy), 1))
	if err := check("vaQueryConfigEntrypoints", vaQueryEntrypoints(dpy, profile, &entries[0], &n)); err != nil {
		return err
	}

	if !slices.Contains(entries[:n], entrypointVLD) {
		return errors.New("no decoder")
	}

	format, fourccs := surfaceFormat(d.depth, d.layout)

	attrib := vaConfigAttrib{typ: attribRTFormat}
	if err := check("vaGetConfigAttributes", vaGetConfigAttributes(dpy, profile, entrypointVLD, &attrib, 1)); err != nil {
		return err
	}

	if attrib.value&format == 0 {
		return fmt.Errorf("no %d %d-bit", d.layout, d.depth)
	}

	attrib.value = format

	var config uint32
	if err := check("vaCreateConfig", vaCreateConfig(dpy, profile, entrypointVLD, &attrib, 1, &config)); err != nil {
		return err
	}

	d.config, d.hasConfig = config, true

	var count uint32
	if err := check("vaQuerySurfaceAttributes", vaQuerySurfaceAttribs(dpy, config, nil, &count)); err != nil {
		return err
	}

	attribs := make([]vaSurfaceAttrib, max(count, 1))
	if err := check("vaQuerySurfaceAttributes", vaQuerySurfaceAttribs(dpy, config, &attribs[0], &count)); err != nil {
		return err
	}

	for _, f := range fourccs {
		if slices.ContainsFunc(attribs[:min(int(count), len(attribs))], func(a vaSurfaceAttrib) bool {
			return a.typ == surfaceAttribPixelFormat && uint32(a.value) == f
		}) {
			d.format, d.fourcc = format, f

			break
		}
	}

	if d.fourcc == 0 {
		return fmt.Errorf("no %d %d-bit surface", d.layout, d.depth)
	}

	var context uint32
	if err := check("vaCreateContext", vaCreateContext(dpy, config, int32(d.width), int32(d.height), 1, nil, 0, &context)); err != nil {
		return err
	}

	d.context, d.hasContext = context, true

	return nil
}

func (d *decoder) NewSurface() (hwdec.Surface, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return nil, hwdec.ErrClosed
	}

	if n := len(d.free); n > 0 {
		id := d.free[n-1]
		d.free = d.free[:n-1]
		d.live++

		return &surface{d: d, id: id}, nil
	}

	if len(d.all) >= 64 {
		return nil, hwdec.ErrHeld
	}

	var id uint32
	if err := check("vaCreateSurfaces", vaCreateSurfaces(d.dpy, d.format, uint32(d.width), uint32(d.height), &id, 1, &vaSurfaceAttrib{typ: surfaceAttribPixelFormat, flags: surfaceAttribSettable, valueType: genericInteger, value: uint64(d.fourcc)}, 1)); err != nil {
		return nil, fmt.Errorf("%w: %w", hwdec.ErrDevice, err)
	}

	d.all = append(d.all, id)
	d.live++

	return &surface{d: d, id: id}, nil
}

func (d *decoder) buffer(typ uint32, size uintptr, data unsafe.Pointer) error {
	return d.buffers(typ, size, 1, data)
}

func (d *decoder) buffers(typ uint32, size uintptr, n int, data unsafe.Pointer) error {
	var id uint32
	if err := check("vaCreateBuffer", vaCreateBuffer(d.dpy, d.context, typ, uint32(size), uint32(n), data, &id)); err != nil {
		return fmt.Errorf("%w: %w", hwdec.ErrDevice, err)
	}

	d.bufs = append(d.bufs, id)

	return nil
}

func (d *decoder) dropBuffers() {
	for _, id := range d.bufs {
		vaDestroyBuffer(d.dpy, id)
	}

	d.bufs = d.bufs[:0]

	if d.slice != nil {
		vaDestroyBuffer(d.dpy, d.sliceData)

		d.slice = nil
	}
}

func (d *decoder) abort() {
	if d.open {
		vaEndPicture(d.dpy, d.context)
		d.dropBuffers()
		d.open = false
	}
}

func (d *decoder) BeginH264(p *hwdec.H264Picture) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return hwdec.ErrClosed
	}

	target, ok := p.Surface.(*surface)
	if !ok || target == nil || target.d != d || target.released {
		return fmt.Errorf("%w: foreign surface", hwdec.ErrUnsupported)
	}

	if d.codec != hwdec.H264 || p.WidthMbs*16 != d.width || p.HeightMbs*16 != d.height || p.ChromaFormatIDC != 1 || p.BitDepth != 8 || p.BitDepthC != 8 || len(p.Refs) > 16 {
		return fmt.Errorf("%w: picture format", hwdec.ErrUnsupported)
	}

	d.abort()
	d.invalidate(target.id)

	if err := check("vaBeginPicture", vaBeginPicture(d.dpy, d.context, target.id)); err != nil {
		return fmt.Errorf("%w: %w", hwdec.ErrDevice, err)
	}

	d.open = true

	q, m := parametersH264(p, target)

	if err := d.buffer(bufPicture, unsafe.Sizeof(*q), unsafe.Pointer(q)); err != nil {
		return err
	}

	err := d.buffer(bufIQMatrix, unsafe.Sizeof(*m), unsafe.Pointer(m))

	runtime.KeepAlive(q)
	runtime.KeepAlive(m)

	return err
}

func (d *decoder) SliceH264(s *hwdec.H264Slice) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed || !d.open {
		return hwdec.ErrClosed
	}

	if s.FirstMb < 0 || s.FirstMb > 0xffff || s.NumRefIdx[0] > 32 || s.NumRefIdx[1] > 32 {
		return fmt.Errorf("%w: slice", hwdec.ErrUnsupported)
	}

	if len(s.Data) == 0 || s.HeaderBits < 0 || s.HeaderBits+8 > 0xffff || s.HeaderBits/8 >= len(s.Data) {
		return fmt.Errorf("%w: slice", hwdec.ErrUnsupported)
	}

	q := sliceH264(d, s)

	if err := d.buffer(bufSlice, unsafe.Sizeof(*q), unsafe.Pointer(q)); err != nil {
		return err
	}

	err := d.buffer(bufSliceData, uintptr(len(s.Data)), unsafe.Pointer(&s.Data[0]))

	runtime.KeepAlive(q)
	runtime.KeepAlive(s)

	return err
}

func (d *decoder) End() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed || !d.open || len(d.bufs) == 0 {
		return hwdec.ErrClosed
	}

	d.open = false

	if d.slice != nil {
		d.slice.base.flags |= 1

		if err := d.flushSlice(); err != nil {
			vaEndPicture(d.dpy, d.context)
			d.dropBuffers()

			return err
		}
	}

	err := check("vaRenderPicture", vaRenderPicture(d.dpy, d.context, &d.bufs[0], int32(len(d.bufs))))
	if end := check("vaEndPicture", vaEndPicture(d.dpy, d.context)); err == nil {
		err = end
	}

	d.dropBuffers()

	if err != nil {
		return fmt.Errorf("%w: %w", hwdec.ErrDevice, err)
	}

	return nil
}

func (d *decoder) Reset() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return hwdec.ErrClosed
	}

	return nil
}

func (d *decoder) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return nil
	}

	d.closed = true

	if d.dpy != 0 {
		d.abort()

		if d.hasContext {
			vaDestroyContext(d.dpy, d.context)
		}

		if d.vpReady {
			vaDestroyContext(d.dpy, d.vpContext)
			vaDestroyConfig(d.dpy, d.vpConfig)
		}

		for _, id := range d.twins {
			vaDestroySurfaces(d.dpy, &id, 1)
		}

		for i := range d.all {
			vaDestroySurfaces(d.dpy, &d.all[i], 1)
		}

		if d.hasConfig {
			vaDestroyConfig(d.dpy, d.config)
		}

		vaTerminate(d.dpy)
	}

	d.closeShared()

	return d.dev.Close()
}

func (d *decoder) closeShared() {
	if !d.closed || d.live > 0 {
		return
	}

	for _, b := range d.shared {
		closeDescriptors(b)
	}

	clear(d.shared)
}

func closeDescriptors(b *hwdec.DMABuf) {
	seen := map[int]bool{}

	for _, p := range b.Planes {
		if !seen[p.FD] {
			seen[p.FD] = true

			syscall.Close(p.FD)
		}
	}
}

func (s *surface) DMABuf() (*hwdec.DMABuf, error) {
	d := s.d

	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed || s.released {
		return nil, hwdec.ErrClosed
	}

	if err := s.sync(); err != nil {
		return nil, err
	}

	if b := d.shared[s.id]; b != nil {
		return b, nil
	}

	if d.fourcc != fourccNV12 && d.fourcc != fourccP010 && d.fourcc != fourccP012 {
		return nil, fmt.Errorf("%w: %d %d-bit export", hwdec.ErrUnsupported, d.layout, d.depth)
	}

	var desc vaPrimeDescriptor
	if err := check("vaExportSurfaceHandle", vaExportSurfaceHandle(d.dpy, s.id, memTypeDRMPrime2, exportReadOnly|exportComposed, unsafe.Pointer(&desc))); err != nil {
		return nil, fmt.Errorf("%w: %w", hwdec.ErrUnsupported, err)
	}

	b, err := sharedBuffer(&desc, d.fourcc, d.width, d.height)
	if err != nil {
		return nil, err
	}

	d.shared[s.id] = b

	return b, nil
}

func sharedBuffer(desc *vaPrimeDescriptor, fourcc uint32, width, height int) (*hwdec.DMABuf, error) {
	objects := desc.objects[:min(desc.numObjects, 4)]
	used := map[int32]bool{}
	ok := desc.fourcc == fourcc && desc.numLayers == 1 && desc.layers[0].planes == 2 && len(objects) > 0

	b := &hwdec.DMABuf{Format: desc.fourcc, Width: width, Height: height}

	for i := 0; ok && i < 2; i++ {
		k := desc.layers[0].object[i]
		if int(k) >= len(objects) || objects[k].modifier != objects[0].modifier {
			ok = false

			break
		}

		b.Modifier = objects[k].modifier
		used[objects[k].fd] = true
		b.Planes = append(b.Planes, hwdec.DMABufPlane{
			FD: int(objects[k].fd), Offset: int(desc.layers[0].offset[i]), Pitch: int(desc.layers[0].pitch[i]),
		})
	}

	for _, o := range objects {
		if !ok || !used[o.fd] {
			syscall.Close(int(o.fd))
		}
	}

	if !ok {
		return nil, fmt.Errorf("%w: surface layout", hwdec.ErrUnsupported)
	}

	return b, nil
}

type twinKey struct {
	id                    uint32
	x, y, w, h, out, outH int
}

func (s *surface) NV12() (*hwdec.DMABuf, error) {
	return s.twin(twinKey{id: s.id, w: s.d.width, h: s.d.height, out: s.d.width, outH: s.d.height})
}

func (s *surface) Scaled(x, y, w, h, width, height int) (*hwdec.DMABuf, error) {
	if x < 0 || y < 0 || w <= 0 || h <= 0 || x+w > s.d.width || y+h > s.d.height || width <= 0 || height <= 0 || width > 16384 || height > 16384 {
		return nil, fmt.Errorf("%w: area", hwdec.ErrUnsupported)
	}

	return s.twin(twinKey{id: s.id, x: x, y: y, w: w, h: h, out: width, outH: height})
}

func (s *surface) twin(k twinKey) (*hwdec.DMABuf, error) {
	d := s.d

	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed || s.released {
		return nil, hwdec.ErrClosed
	}

	if d.fourcc == fourccNV12 && k.x == 0 && k.y == 0 && k.w == k.out && k.h == k.outH && k.w == d.width && k.h == d.height {
		d.mu.Unlock()
		b, err := s.DMABuf()
		d.mu.Lock()

		return b, err
	}

	if err := s.sync(); err != nil {
		return nil, err
	}

	twin, err := d.twin(k)
	if err != nil {
		return nil, err
	}

	if !d.converted[k] {
		if err := d.convert(s.id, twin, k); err != nil {
			return nil, err
		}

		d.converted[k] = true
	}

	if b := d.shared[twin]; b != nil {
		return b, nil
	}

	var desc vaPrimeDescriptor
	if err := check("vaExportSurfaceHandle", vaExportSurfaceHandle(d.dpy, twin, memTypeDRMPrime2, exportReadOnly|exportComposed, unsafe.Pointer(&desc))); err != nil {
		return nil, fmt.Errorf("%w: %w", hwdec.ErrUnsupported, err)
	}

	b, err := sharedBuffer(&desc, fourccNV12, k.out, k.outH)
	if err != nil {
		return nil, err
	}

	d.shared[twin] = b

	return b, nil
}

func (d *decoder) invalidate(id uint32) {
	for k := range d.converted {
		if k.id == id {
			delete(d.converted, k)
		}
	}
}

func (d *decoder) twin(k twinKey) (uint32, error) {
	if t, ok := d.twins[k]; ok {
		return t, nil
	}

	if !d.vpReady {
		if err := check("vaCreateConfig", vaCreateConfig(d.dpy, profileNone, entrypointVideoProc, nil, 0, &d.vpConfig)); err != nil {
			return 0, fmt.Errorf("%w: %w", hwdec.ErrUnsupported, err)
		}

		if err := check("vaCreateContext", vaCreateContext(d.dpy, d.vpConfig, int32(d.width), int32(d.height), 1, nil, 0, &d.vpContext)); err != nil {
			vaDestroyConfig(d.dpy, d.vpConfig)

			return 0, fmt.Errorf("%w: %w", hwdec.ErrUnsupported, err)
		}

		d.vpReady = true
	}

	var t uint32
	if err := check("vaCreateSurfaces", vaCreateSurfaces(d.dpy, rtFormatYUV420, uint32(k.out), uint32(k.outH), &t, 1, nil, 0)); err != nil {
		return 0, fmt.Errorf("%w: %w", hwdec.ErrDevice, err)
	}

	d.twins[k] = t

	return t, nil
}

func (d *decoder) convert(from, to uint32, k twinKey) error {
	d.vpRect = vaRectangle{x: int16(k.x), y: int16(k.y), width: uint16(k.w), height: uint16(k.h)}
	d.vpOut = vaRectangle{width: uint16(k.out), height: uint16(k.outH)}
	p := vaPipeline{
		surface: from, region: uintptr(unsafe.Pointer(&d.vpRect)), outputRegion: uintptr(unsafe.Pointer(&d.vpOut)),
		inputStandard: colorStandardBT709, outputStd: colorStandardBT709,
	}

	var id uint32
	if err := check("vaCreateBuffer", vaCreateBuffer(d.dpy, d.vpContext, bufPipeline, uint32(unsafe.Sizeof(p)), 1, unsafe.Pointer(&p), &id)); err != nil {
		return fmt.Errorf("%w: %w", hwdec.ErrDevice, err)
	}
	defer vaDestroyBuffer(d.dpy, id)

	if err := check("vaBeginPicture", vaBeginPicture(d.dpy, d.vpContext, to)); err != nil {
		return fmt.Errorf("%w: %w", hwdec.ErrDevice, err)
	}

	err := check("vaRenderPicture", vaRenderPicture(d.dpy, d.vpContext, &id, 1))
	if end := check("vaEndPicture", vaEndPicture(d.dpy, d.vpContext)); err == nil {
		err = end
	}

	if err == nil {
		err = check("vaSyncSurface", vaSyncSurface(d.dpy, to))
	}

	if err != nil {
		return fmt.Errorf("%w: %w", hwdec.ErrDevice, err)
	}

	return nil
}

func (s *surface) sync() error {
	if status := vaSyncSurface(s.d.dpy, s.id); status == statusDecoding {
		return hwdec.ErrCorrupt
	} else if err := check("vaSyncSurface", status); err != nil {
		return fmt.Errorf("%w: %w", hwdec.ErrDevice, err)
	}

	return nil
}

func (s *surface) Size() (int, int) { return s.d.width, s.d.height }

func (s *surface) Release() {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()

	if s.released {
		return
	}

	s.released = true
	s.d.live--
	s.d.free = append(s.d.free, s.id)
	s.d.closeShared()
}

func (s *surface) Map(dst *hwdec.Image) error {
	d := s.d

	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed || s.released {
		return hwdec.ErrClosed
	}

	if err := s.sync(); err != nil {
		return err
	}

	var img vaImage
	if err := check("vaDeriveImage", vaDeriveImage(d.dpy, s.id, &img)); err != nil {
		return fmt.Errorf("%w: %w", hwdec.ErrDevice, err)
	}
	defer vaDestroyImage(d.dpy, img.id)

	if img.format.fourcc != d.fourcc || img.planes == 0 || img.planes > 3 || slices.ContainsFunc(img.offsets[:img.planes], func(o uint32) bool { return o > img.dataSize }) {
		return fmt.Errorf("%w: image format", hwdec.ErrUnsupported)
	}

	var p unsafe.Pointer
	if err := check("vaMapBuffer", vaMapBuffer(d.dpy, img.buf, &p)); err != nil {
		return fmt.Errorf("%w: %w", hwdec.ErrDevice, err)
	}
	defer vaUnmapBuffer(d.dpy, img.buf)

	b := unsafe.Slice((*byte)(p), img.dataSize)

	var planes [3][]byte
	for i := range img.planes {
		planes[i] = b[img.offsets[i]:]
	}

	w, h, pitch := d.width, d.height, int(img.pitches[0])
	ok := false

	switch d.fourcc {
	case fourccNV12:
		ok = img.planes == 2 && dst.SetNV12(w, h, planes[0], planes[1], pitch, int(img.pitches[1]))
	case fourccP010, fourccP012:
		ok = img.planes == 2 && dst.SetP010(w, h, d.depth, planes[0], planes[1], pitch, int(img.pitches[1]))
	case fourccYUY2:
		ok = dst.SetYUY2(w, h, planes[0], pitch)
	case fourccY210, fourccY212:
		ok = dst.SetY210(w, h, d.depth, planes[0], pitch)
	case fourccY410:
		ok = dst.SetY410(w, h, planes[0], pitch)
	case fourccY412:
		ok = dst.SetY412(w, h, d.depth, planes[0], pitch)
	case fourccAYUV, fourccXYUV:
		ok = dst.SetAYUV(w, h, planes[0], pitch)
	}

	if !ok {
		return hwdec.ErrCorrupt
	}

	return nil
}

func surfaceFormat(depth, layout int) (uint32, []uint32) {
	switch [2]int{layout, depth} {
	case [2]int{420, 8}:
		return rtFormatYUV420, []uint32{fourccNV12}
	case [2]int{420, 10}:
		return rtFormatYUV42010, []uint32{fourccP010}
	case [2]int{420, 12}:
		return rtFormatYUV42012, []uint32{fourccP012}
	case [2]int{422, 8}:
		return rtFormatYUV422, []uint32{fourccYUY2}
	case [2]int{422, 10}:
		return rtFormatYUV42210, []uint32{fourccY210}
	case [2]int{422, 12}:
		return rtFormatYUV42212, []uint32{fourccY212}
	case [2]int{444, 8}:
		return rtFormatYUV444, []uint32{fourccAYUV, fourccXYUV}
	case [2]int{444, 10}:
		return rtFormatYUV44410, []uint32{fourccY410}
	case [2]int{444, 12}:
		return rtFormatYUV44412, []uint32{fourccY412}
	}

	return 0, nil
}

func profiles(c hwdec.Codec, depth, layout int) []int32 {
	switch {
	case c == hwdec.H264 && depth == 8 && layout == 420:
		return []int32{profileH264High, profileH264Main, profileH264ConstrainedBaseline}
	case c == hwdec.HEVC && depth == 8 && layout == 420:
		return []int32{profileHEVCMain}
	case c == hwdec.HEVC && depth == 10 && layout == 420:
		return []int32{profileHEVCMain10}
	case c == hwdec.HEVC && depth == 12 && layout == 420:
		return []int32{profileHEVCMain12}
	case c == hwdec.HEVC && depth <= 10 && layout == 422:
		return []int32{profileHEVCMain422_10}
	case c == hwdec.HEVC && depth == 12 && layout == 422:
		return []int32{profileHEVCMain422_12}
	case c == hwdec.HEVC && depth == 8 && layout == 444:
		return []int32{profileHEVCMain444}
	case c == hwdec.HEVC && depth == 10 && layout == 444:
		return []int32{profileHEVCMain444_10}
	case c == hwdec.HEVC && depth == 12 && layout == 444:
		return []int32{profileHEVCMain444_12}
	case c == hwdec.VP9 && depth == 8 && layout == 420:
		return []int32{profileVP9Profile0}
	case c == hwdec.VP9 && depth == 8 && (layout == 422 || layout == 444):
		return []int32{profileVP9Profile1}
	case c == hwdec.VP9 && depth > 8 && layout == 420:
		return []int32{profileVP9Profile2}
	case c == hwdec.VP9 && depth > 8 && (layout == 422 || layout == 444):
		return []int32{profileVP9Profile3}
	case c == hwdec.AV1 && depth <= 10 && layout == 420:
		return []int32{profileAV1Profile0}
	case c == hwdec.AV1 && depth <= 10 && layout == 444:
		return []int32{profileAV1Profile1}
	}

	return nil
}
