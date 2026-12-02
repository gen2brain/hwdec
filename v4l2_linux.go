//go:build amd64 || arm64 || riscv64 || loong64 || ppc64le

package hwdec

import (
	"errors"
	"syscall"
	"unsafe"
)

const (
	vidiocQueryCap       = 0x80685600
	vidiocEnumFmt        = 0xc0405602
	vidiocGFmt           = 0xc0d05604
	vidiocSFmt           = 0xc0d05605
	vidiocReqBufs        = 0xc0145608
	vidiocQueryBuf       = 0xc0585609
	vidiocQBuf           = 0xc058560f
	vidiocDQBuf          = 0xc0585611
	vidiocStreamOn       = 0x40045612
	vidiocStreamOff      = 0x40045613
	vidiocGCtrl          = 0xc008561b
	vidiocSubscribeEvent = 0x4020565a
	vidiocDQEvent        = 0x80885659
	vidiocDecoderCmd     = 0xc0485660

	bufCapture = 9
	bufOutput  = 10

	memoryMmap = 1

	capVideoM2MMplane = 0x00004000
	capStreaming      = 0x04000000
	capDeviceCaps     = 0x80000000

	flagKeyFrame = 0x00000008
	flagError    = 0x00000040
	flagLast     = 0x00100000

	eventEOS          = 2
	eventSourceChange = 5

	cidMinBuffersForCapture = 0x00980927

	decoderStop = 1

	fieldNone  = 1
	fieldSeqTB = 5
)

const (
	fourccH264 = 'H' | '2'<<8 | '6'<<16 | '4'<<24
	fourccHEVC = 'H' | 'E'<<8 | 'V'<<16 | 'C'<<24
	fourccVP80 = 'V' | 'P'<<8 | '8'<<16 | '0'<<24
	fourccVP90 = 'V' | 'P'<<8 | '9'<<16 | '0'<<24
	fourccNV12 = 'N' | 'V'<<8 | '1'<<16 | '2'<<24
	fourccP010 = 'P' | '0'<<8 | '1'<<16 | '0'<<24
)

type v4l2Capability struct {
	driver       [16]byte
	_            [68]byte
	capabilities uint32
	deviceCaps   uint32
	_            [3]uint32
}

type v4l2FmtDesc struct {
	index       uint32
	typ         uint32
	flags       uint32
	description [32]byte
	pixelFormat uint32
	mbusCode    uint32
	_           [3]uint32
}

type v4l2PlanePixFormat struct {
	sizeImage    uint32
	bytesPerLine uint32
	_            [6]uint16
}

type v4l2Format struct {
	typ         uint32
	_           uint32
	width       uint32
	height      uint32
	pixelFormat uint32
	field       uint32
	colorspace  uint32
	planes      [8]v4l2PlanePixFormat
	numPlanes   uint8
	_           [11]byte
	_           [8]byte
}

type v4l2RequestBuffers struct {
	count  uint32
	typ    uint32
	memory uint32
	_      [2]uint32
}

type v4l2Plane struct {
	bytesUsed  uint32
	length     uint32
	offset     uint64
	dataOffset uint32
	_          [11]uint32
}

type v4l2Buffer struct {
	index     uint32
	typ       uint32
	bytesUsed uint32
	flags     uint32
	field     uint32
	_         uint32
	sec, usec int64
	_         [16]byte
	sequence  uint32
	memory    uint32
	planes    *v4l2Plane
	length    uint32
	_         uint32
	requestFD int32
	_         uint32
}

type v4l2EventSubscription struct {
	typ uint32
	_   [7]uint32
}

type v4l2Event struct {
	typ      uint32
	_        uint32
	changes  uint32
	_        [60]byte
	pending  uint32
	sequence uint32
	_        [14]uint32
}

type v4l2Control struct {
	id    uint32
	value int32
}

type v4l2DecoderCmd struct {
	cmd   uint32
	flags uint32
	_     [16]uint32
}

func ioctl(fd int, req uintptr, arg unsafe.Pointer) error {
	for {
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(arg))

		switch errno {
		case 0:
			return nil
		case syscall.EINTR:
		default:
			return errno
		}
	}
}

const (
	pollIn  = 0x001
	pollPri = 0x002
	pollOut = 0x004
	pollErr = 0x008
)

type pollFd struct {
	fd      int32
	events  int16
	revents int16
}

func poll(fd int, events int16, ms int) (int16, error) {
	p := pollFd{fd: int32(fd), events: events}
	ts := syscall.NsecToTimespec(int64(ms) * 1e6)

	_, _, errno := syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&p)), 1, uintptr(unsafe.Pointer(&ts)), 0, 0, 0)
	if errno != 0 && !errors.Is(errno, syscall.EINTR) {
		return 0, errno
	}

	return p.revents, nil
}
