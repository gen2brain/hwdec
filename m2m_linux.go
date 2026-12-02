//go:build amd64 || arm64 || riscv64 || loong64 || ppc64le

package hwdec

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	inputBuffers = 6
	extraBuffers = 6
	maxBuffers   = 32
	maxSize      = 16384
	firstBuffers = 10
	stallTime    = 2 * time.Second
	changeTime   = time.Second
	ptsSlots     = 256
)

func fourccOf(c Codec) uint32 {
	switch c {
	case H264:
		return fourccH264
	case HEVC:
		return fourccHEVC
	case VP8:
		return fourccVP80
	case VP9:
		return fourccVP90
	}

	return 0
}

type capturePool struct {
	planes [][][]byte
	layout layout
	depth  int
	held   []bool
	refs   int
	done   bool
}

func (p *capturePool) unmap() {
	for _, b := range p.planes {
		for _, m := range b {
			_ = syscall.Munmap(m)
		}
	}

	p.planes = nil
}

func (p *capturePool) retire() {
	p.done = true

	if p.refs == 0 {
		p.unmap()
	}
}

func (p *capturePool) unref() {
	p.refs--

	if p.done && p.refs == 0 {
		p.unmap()
	}
}

type readyPicture struct {
	s   *m2mSurface
	pts time.Duration
	err error
}

type ptsSlot struct {
	seq    int64
	pts    time.Duration
	hidden bool
}

type m2mDecoder struct {
	mu      sync.Mutex
	fd      int
	format  uint32
	depth   int
	input   [][]byte
	inputs  int
	free    []int
	empty   []int
	pool    *capturePool
	ready   []readyPicture
	slots   [ptsSlots]ptsSlot
	seq     int64
	changed bool
	drain   bool
	eos     bool
	closed  bool
	codec   Codec
	err     error

	interleaved bool
	configured  bool
	stopped     bool
	queued      int
	last        bool
	changedAt   time.Time
	shown       bool
}

func newFrameDecoder(c Config) (FrameDecoder, error) {
	paths, _ := filepath.Glob("/dev/video*")
	slices.Sort(paths)

	failed := error(ErrUnsupported)

	for _, path := range paths {
		d, err := openM2M(path, c)
		if err == nil {
			return d, nil
		}

		if !errors.Is(err, ErrUnsupported) {
			failed = err
		}
	}

	return nil, failed
}

func hasFormat(fd int, typ, fourcc uint32) bool {
	for i := range uint32(128) {
		f := v4l2FmtDesc{index: i, typ: typ}
		if ioctl(fd, vidiocEnumFmt, unsafe.Pointer(&f)) != nil {
			return false
		}

		if f.pixelFormat == fourcc {
			return true
		}
	}

	return false
}

func openM2M(path string, c Config) (*m2mDecoder, error) {
	fourcc := fourccOf(c.Codec)
	if fourcc == 0 || c.Layout != 0 && c.Layout != 420 || c.Width < 0 || c.Height < 0 || c.Width > maxSize || c.Height > maxSize || c.Depth > 10 {
		return nil, ErrUnsupported
	}

	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrUnsupported
	}

	d := &m2mDecoder{fd: fd, codec: c.Codec, depth: max(c.Depth, 8), format: fourccNV12}
	if d.depth > 8 {
		d.format = fourccP010
	}

	var capability v4l2Capability
	if ioctl(fd, vidiocQueryCap, unsafe.Pointer(&capability)) != nil {
		syscall.Close(fd)

		return nil, ErrUnsupported
	}

	d.interleaved = string(bytes.TrimRight(capability.driver[:], "\x00")) == "mvx"

	caps := capability.capabilities
	if caps&capDeviceCaps != 0 {
		caps = capability.deviceCaps
	}

	if caps&capVideoM2MMplane == 0 || caps&capStreaming == 0 || !hasFormat(fd, bufOutput, fourcc) || !hasFormat(fd, bufCapture, d.format) {
		syscall.Close(fd)

		return nil, ErrUnsupported
	}

	if err := d.start(fourcc, c); err != nil {
		d.Close()

		return nil, err
	}

	return d, nil
}

func (d *m2mDecoder) start(fourcc uint32, c Config) error {
	w, h := uint32(c.Width), uint32(c.Height)
	if w == 0 || h == 0 {
		w, h = 1920, 1080
	}

	for _, typ := range []uint32{eventSourceChange, eventEOS} {
		sub := v4l2EventSubscription{typ: typ}
		if err := ioctl(d.fd, vidiocSubscribeEvent, unsafe.Pointer(&sub)); err != nil {
			return fmt.Errorf("%w: events: %w", ErrUnsupported, err)
		}
	}

	in := v4l2Format{typ: bufOutput, width: w, height: h, pixelFormat: fourcc, field: fieldNone, numPlanes: 1}
	in.planes[0].sizeImage = max(1<<20, w*h*3/2)

	if err := ioctl(d.fd, vidiocSFmt, unsafe.Pointer(&in)); err != nil || in.pixelFormat != fourcc {
		return fmt.Errorf("%w: input format: %w", ErrUnsupported, refusal(err))
	}

	out := v4l2Format{typ: bufCapture, width: w, height: h, pixelFormat: d.format, field: fieldNone, numPlanes: 1}

	if err := ioctl(d.fd, vidiocSFmt, unsafe.Pointer(&out)); err != nil || out.pixelFormat != d.format {
		return fmt.Errorf("%w: output format: %w", ErrUnsupported, refusal(err))
	}

	planes, err := d.allocate(bufOutput, inputBuffers)
	if err != nil {
		return err
	}

	for i, p := range planes {
		d.input = append(d.input, p[0])
		d.free = append(d.free, i)
		d.inputs = len(p)
	}

	if err := d.allocatePool(firstBuffers); err != nil {
		return err
	}

	if err := d.stream(vidiocStreamOn, bufOutput); err != nil {
		return err
	}

	return d.stream(vidiocStreamOn, bufCapture)
}

func refusal(err error) error {
	if err == nil {
		return errors.New("refused")
	}

	return err
}

func (d *m2mDecoder) fail(what string, err error) error {
	kind := ErrDevice
	if !d.shown && errors.Is(err, syscall.EIO) {
		kind = ErrUnsupported
	}

	d.err = fmt.Errorf("%w: %s: %w", kind, what, err)

	return d.err
}

func (d *m2mDecoder) stream(req uintptr, typ uint32) error {
	t := typ
	if err := ioctl(d.fd, req, unsafe.Pointer(&t)); err != nil {
		return d.fail("stream", err)
	}

	return nil
}

func (d *m2mDecoder) allocate(typ uint32, n int) ([][][]byte, error) {
	rb := v4l2RequestBuffers{count: uint32(n), typ: typ, memory: memoryMmap}
	if err := ioctl(d.fd, vidiocReqBufs, unsafe.Pointer(&rb)); err != nil {
		return nil, d.fail("request buffers", err)
	}

	bufs := make([][][]byte, 0, rb.count)

	for i := range rb.count {
		var planes [8]v4l2Plane

		b := v4l2Buffer{index: i, typ: typ, memory: memoryMmap, planes: &planes[0], length: 8}

		err := ioctl(d.fd, vidiocQueryBuf, unsafe.Pointer(&b))
		if err == nil && (b.length == 0 || b.length > 8) {
			err = errors.New("no planes")
		}

		var maps [][]byte

		for k := 0; err == nil && k < int(b.length); k++ {
			var m []byte

			if m, err = syscall.Mmap(d.fd, int64(planes[k].offset), int(planes[k].length), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED); err == nil {
				maps = append(maps, m)
			}
		}

		bufs = append(bufs, maps)

		if err != nil {
			(&capturePool{planes: bufs}).unmap()

			return nil, d.fail("map buffers", err)
		}
	}

	if len(bufs) == 0 {
		return nil, d.fail("request buffers", errors.New("none"))
	}

	return bufs, nil
}

func (d *m2mDecoder) allocatePool(n int) error {
	f := v4l2Format{typ: bufCapture}
	if err := ioctl(d.fd, vidiocGFmt, unsafe.Pointer(&f)); err != nil {
		return d.fail("format", err)
	}

	if f.pixelFormat != d.format {
		return fmt.Errorf("%w: picture format", ErrUnsupported)
	}

	planes, err := d.allocate(bufCapture, n)
	if err != nil {
		return err
	}

	l := layout{width: int(f.width), height: int(f.height), strideY: int(f.planes[0].bytesPerLine), fields: f.field == fieldSeqTB && !d.interleaved}

	l.strideC = l.strideY
	if len(planes[0]) > 1 && f.planes[1].bytesPerLine != 0 {
		l.strideC = int(f.planes[1].bytesPerLine)
	}

	d.pool = &capturePool{planes: planes, layout: l, depth: d.depth, held: make([]bool, len(planes))}

	return d.queuePool()
}

func (d *m2mDecoder) queuePool() error {
	for i, held := range d.pool.held {
		if held {
			continue
		}

		if err := d.queueCapture(i); err != nil {
			return err
		}
	}

	return nil
}

func (d *m2mDecoder) queueCapture(i int) error {
	var planes [8]v4l2Plane

	b := v4l2Buffer{index: uint32(i), typ: bufCapture, memory: memoryMmap, planes: &planes[0], length: uint32(len(d.pool.planes[i]))}
	if err := ioctl(d.fd, vidiocQBuf, unsafe.Pointer(&b)); err != nil {
		return d.fail("queue picture", err)
	}

	d.queued++

	return nil
}

func (d *m2mDecoder) dequeue(typ uint32, planes *[8]v4l2Plane) (v4l2Buffer, bool, error) {
	b := v4l2Buffer{typ: typ, memory: memoryMmap, planes: &planes[0], length: 8}

	err := ioctl(d.fd, vidiocDQBuf, unsafe.Pointer(&b))

	switch {
	case err == nil:
		return b, true, nil
	case errors.Is(err, syscall.EAGAIN), errors.Is(err, syscall.EPIPE):
		return b, false, nil
	}

	return b, false, d.fail("dequeue", err)
}

func (d *m2mDecoder) reapInput() (bool, error) {
	moved := false

	for {
		var planes [8]v4l2Plane

		b, ok, err := d.dequeue(bufOutput, &planes)
		if err != nil || !ok {
			return moved, err
		}

		if int(b.index) >= len(d.input) {
			return moved, d.fail("dequeue", errors.New("bad index"))
		}

		d.free = append(d.free, int(b.index))
		moved = true
	}
}

func (d *m2mDecoder) reapCapture() (bool, error) {
	moved := false

	for !d.eos {
		var planes [8]v4l2Plane

		b, ok, err := d.dequeue(bufCapture, &planes)
		if err != nil || !ok {
			return moved, err
		}

		i := int(b.index)

		if i >= len(d.pool.held) {
			return moved, d.fail("dequeue", errors.New("bad index"))
		}

		d.queued--

		last := b.flags&flagLast != 0
		d.last = d.last || last

		at, hidden, known := d.take(b.sec*1e6 + b.usec)

		switch {
		case b.flags&flagError != 0, planes[0].bytesUsed != 0 && !known:
			moved = true
			d.ready = append(d.ready, readyPicture{pts: at, err: ErrCorrupt})
		case planes[0].bytesUsed != 0 && hidden:
			moved, d.shown = true, true
		case planes[0].bytesUsed != 0:
			moved, d.shown = true, true
			d.pool.held[i] = true
			d.pool.refs++
			s := &m2mSurface{d: d, pool: d.pool, index: i}

			for k := range d.pool.planes[i] {
				s.offset[k] = int(planes[k].dataOffset)
			}

			d.ready = append(d.ready, readyPicture{s: s, pts: at})
		}

		if last && d.stopped {
			d.eos = true

			break
		}

		if !d.pool.held[i] {
			d.empty = append(d.empty, i)
		}
	}

	return moved, nil
}

func (d *m2mDecoder) requeue() error {
	for _, i := range d.empty {
		if err := d.queueCapture(i); err != nil {
			return err
		}
	}

	d.empty = d.empty[:0]

	return nil
}

func (d *m2mDecoder) take(seq int64) (pts time.Duration, hidden, known bool) {
	s := &d.slots[uint64(seq)%ptsSlots]

	return s.pts, s.hidden, seq != 0 && s.seq == seq
}

func (d *m2mDecoder) reapEvents() (bool, error) {
	moved := false

	for {
		var e v4l2Event

		if err := ioctl(d.fd, vidiocDQEvent, unsafe.Pointer(&e)); err != nil {
			return moved, nil
		}

		moved = true

		switch e.typ {
		case eventSourceChange:
			if !d.changed {
				d.changed, d.changedAt = true, time.Now()
			}
		case eventEOS:
			if d.stopped && !d.changed {
				if _, err := d.reapCapture(); err != nil {
					return moved, err
				}

				d.eos = true
			}
		}
	}
}

func (d *m2mDecoder) reconfigure() error {
	if _, err := d.reapCapture(); err != nil {
		return err
	}

	if d.eos || d.queued > 0 && !d.last && time.Since(d.changedAt) < changeTime {
		return nil
	}

	if err := d.stream(vidiocStreamOff, bufCapture); err != nil {
		return err
	}

	d.pool.retire()
	d.pool, d.empty, d.queued, d.last = nil, d.empty[:0], 0, false

	rb := v4l2RequestBuffers{typ: bufCapture, memory: memoryMmap}
	if err := ioctl(d.fd, vidiocReqBufs, unsafe.Pointer(&rb)); err != nil {
		return d.fail("free buffers", err)
	}

	n := 8
	c := v4l2Control{id: cidMinBuffersForCapture}

	if ioctl(d.fd, vidiocGCtrl, unsafe.Pointer(&c)) == nil && c.value > 0 {
		n = int(c.value)
	}

	if err := d.allocatePool(min(n+extraBuffers, maxBuffers)); err != nil {
		d.err = err

		return err
	}

	d.changed, d.configured = false, true

	return d.stream(vidiocStreamOn, bufCapture)
}

func (d *m2mDecoder) pump() (bool, error) {
	events, err := d.reapEvents()
	if err != nil {
		return false, err
	}

	if d.changed {
		if err := d.reconfigure(); err != nil {
			return false, err
		}
	}

	in, err := d.reapInput()
	if err != nil {
		return false, err
	}

	out, err := d.reapCapture()
	if err != nil || d.eos {
		return events || in || out, err
	}

	late, err := d.reapEvents()
	if err != nil {
		return false, err
	}

	if !d.changed {
		err = d.requeue()
	}

	return events || late || in || out, err
}

func (d *m2mDecoder) usable() error {
	if d.closed {
		return ErrClosed
	}

	return d.err
}

func (d *m2mDecoder) Send(unit []byte, pts time.Duration) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if err := d.usable(); err != nil {
		return err
	}

	if d.drain {
		return fmt.Errorf("%w: flushed", ErrClosed)
	}

	if len(unit) == 0 {
		return nil
	}

	if len(d.free) == 0 {
		if _, err := d.pump(); err != nil {
			return err
		}
	}

	if len(d.free) == 0 {
		return ErrAgain
	}

	i := d.free[len(d.free)-1]
	if len(unit) > len(d.input[i]) {
		return fmt.Errorf("%w: access unit of %d bytes", ErrUnsupported, len(unit))
	}

	d.seq++
	d.slots[uint64(d.seq)%ptsSlots] = ptsSlot{seq: d.seq, pts: pts, hidden: d.codec == VP8 && unit[0]&0x10 == 0}

	copy(d.input[i], unit)

	var planes [8]v4l2Plane

	planes[0].bytesUsed = uint32(len(unit))

	b := v4l2Buffer{
		index: uint32(i), typ: bufOutput, flags: flagKeyFrame, field: fieldNone, sec: d.seq / 1e6, usec: d.seq % 1e6,
		memory: memoryMmap, planes: &planes[0], length: uint32(d.inputs),
	}

	if err := ioctl(d.fd, vidiocQBuf, unsafe.Pointer(&b)); err != nil {
		return d.fail("queue input", err)
	}

	d.free = d.free[:len(d.free)-1]

	return nil
}

func (d *m2mDecoder) Receive() (Surface, time.Duration, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	deadline := time.Now().Add(stallTime)

	for {
		if err := d.usable(); err != nil {
			return nil, 0, err
		}

		progress, err := d.pump()

		if len(d.ready) > 0 {
			r := d.ready[0]
			d.ready = d.ready[1:]

			if r.err != nil {
				return nil, r.pts, r.err
			}

			return r.s, r.pts, nil
		}

		if err != nil {
			return nil, 0, err
		}

		if d.eos {
			if d.seq != 0 && !d.shown {
				return nil, 0, d.fail("end", errors.New("no pictures"))
			}

			return nil, 0, io.EOF
		}

		if !d.drain && len(d.free) > 0 {
			return nil, 0, ErrAgain
		}

		if d.drain && !d.stopped && d.configured && !d.changed && len(d.free) == len(d.input) {
			if err := d.stop(); err != nil {
				return nil, 0, err
			}

			progress = true
		}

		if progress {
			deadline = time.Now().Add(stallTime)

			continue
		}

		if !slices.Contains(d.pool.held, false) {
			return nil, 0, ErrHeld
		}

		if time.Now().After(deadline) {
			return nil, 0, d.fail("wait", errors.New("no progress"))
		}

		if err := d.wait(); err != nil {
			return nil, 0, err
		}
	}
}

func (d *m2mDecoder) wait() error {
	fd := d.fd

	d.mu.Unlock()
	ev, err := poll(fd, pollIn|pollOut|pollPri, 100)

	if err == nil && ev&pollErr != 0 {
		time.Sleep(time.Millisecond)
	}

	d.mu.Lock()

	if err != nil {
		return d.fail("poll", err)
	}

	return nil
}

func (d *m2mDecoder) Flush() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if err := d.usable(); err != nil || d.drain {
		return err
	}

	if d.seq == 0 {
		d.drain, d.eos = true, true

		return nil
	}

	d.drain = true

	return nil
}

func (d *m2mDecoder) stop() error {
	d.stopped = true

	c := v4l2DecoderCmd{cmd: decoderStop}
	if err := ioctl(d.fd, vidiocDecoderCmd, unsafe.Pointer(&c)); err != nil {
		return d.fail("stop", err)
	}

	return nil
}

func (d *m2mDecoder) Reset() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if err := d.usable(); err != nil {
		return err
	}

	for _, r := range d.ready {
		if r.s != nil {
			r.s.drop()
		}
	}

	d.ready = nil

	for _, typ := range []uint32{bufOutput, bufCapture} {
		if err := d.stream(vidiocStreamOff, typ); err != nil {
			return err
		}
	}

	if _, err := d.reapEvents(); err != nil {
		return err
	}

	d.free = d.free[:0]
	for i := range d.input {
		d.free = append(d.free, i)
	}

	d.drain, d.stopped, d.eos, d.empty, d.queued, d.last = false, false, false, d.empty[:0], 0, false
	clear(d.slots[:])
	d.seq += ptsSlots

	if err := d.queuePool(); err != nil {
		return err
	}

	if err := d.stream(vidiocStreamOn, bufOutput); err != nil {
		return err
	}

	return d.stream(vidiocStreamOn, bufCapture)
}

func (d *m2mDecoder) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return nil
	}

	d.closed = true

	for _, r := range d.ready {
		if r.s != nil {
			r.s.drop()
		}
	}

	d.ready = nil

	for _, m := range d.input {
		_ = syscall.Munmap(m)
	}

	d.input = nil

	if d.pool != nil {
		d.pool.retire()
	}

	return syscall.Close(d.fd)
}

type m2mSurface struct {
	d        *m2mDecoder
	pool     *capturePool
	index    int
	offset   [8]int
	released bool
}

func (s *m2mSurface) drop() {
	if s.released {
		return
	}

	s.released = true
	s.pool.held[s.index] = false
	s.pool.unref()
}

func (s *m2mSurface) Release() {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()

	if s.released {
		return
	}

	s.drop()

	if s.d.pool == s.pool && !s.d.closed && s.d.err == nil && !s.d.eos && !s.d.changed {
		_ = s.d.queueCapture(s.index)
	}
}

func (s *m2mSurface) Size() (int, int) { return s.pool.layout.width, s.pool.layout.height }

func (s *m2mSurface) Map(dst *Image) error {
	s.d.mu.Lock()
	if s.released {
		s.d.mu.Unlock()

		return ErrClosed
	}

	planes := s.pool.planes[s.index]
	s.pool.refs++
	s.d.mu.Unlock()

	defer func() {
		s.d.mu.Lock()
		s.pool.unref()
		s.d.mu.Unlock()
	}()

	l := &s.pool.layout

	y := planes[0]
	if s.offset[0] > len(y) {
		return ErrCorrupt
	}

	y = y[s.offset[0]:]

	var c []byte

	if len(planes) > 1 {
		if s.offset[1] > len(planes[1]) {
			return ErrCorrupt
		}

		c = planes[1][s.offset[1]:]
	} else if n := l.strideY * l.height; n <= len(y) {
		c = y[n:]
	}

	ok := false

	if s.pool.depth > 8 {
		ok = l.p010(dst, y, c, s.pool.depth)
	} else {
		ok = l.nv12(dst, y, c)
	}

	if !ok {
		return ErrCorrupt
	}

	return nil
}
