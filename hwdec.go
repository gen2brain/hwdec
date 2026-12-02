// Package hwdec decodes video with the hardware, through the interfaces of the operating system.
package hwdec

import (
	"errors"
	"time"
)

// Codec is a compressed video format.
type Codec int

// The codecs.
const (
	H264 Codec = iota + 1
	HEVC
	VP8
	VP9
	AV1
)

func (c Codec) String() string {
	switch c {
	case H264:
		return "H.264"
	case HEVC:
		return "HEVC"
	case VP8:
		return "VP8"
	case VP9:
		return "VP9"
	case AV1:
		return "AV1"
	}

	return "unknown"
}

var (
	// ErrUnsupported is returned when no hardware decodes the stream.
	ErrUnsupported = errors.New("hwdec: not supported by the hardware")
	// ErrAgain is returned by Send when a picture has to be received first and by Receive when more input is needed.
	ErrAgain = errors.New("hwdec: try again")
	// ErrCorrupt is returned for a picture the hardware could not decode correctly, decoding can go on.
	ErrCorrupt = errors.New("hwdec: corrupt picture")
	// ErrHeld is returned by Receive when every picture buffer is held by the caller.
	ErrHeld = errors.New("hwdec: all surfaces are held")
	// ErrDevice is returned when the hardware failed, the decoder has to be closed.
	ErrDevice = errors.New("hwdec: device failed")
	// ErrClosed is returned when the decoder is closed or the surface released.
	ErrClosed = errors.New("hwdec: closed")
)

// Config describes the stream to decode.
type Config struct {
	Codec Codec
	// Width and Height are the coded size, a hint where the stream carries it.
	Width, Height int
	// Depth is the bit depth, 8 when zero.
	Depth int
	// Layout is the chroma layout, 420, 422 or 444, 420 when zero.
	Layout int
	// Device is the ID3D11Device to decode on, Windows only; when zero the decoder creates its own.
	Device uintptr
	// Surfaces is how many surfaces the caller holds at most, references included, a default when zero.
	Surfaces int
}

// Image is a picture in memory, in Y, Cb and Cr for 8 bits or in the 16-bit planes for more.
type Image struct {
	Width, Height int
	Depth         int
	// Layout is the chroma layout, 420, 422 or 444.
	Layout int

	Y, Cb, Cr       []uint8
	Y16, Cb16, Cr16 []uint16

	StrideY, StrideC int
}

func (m *Image) resize(w, h, depth int) {
	m.resizeLayout(w, h, depth, 420)
}

func (m *Image) resizeLayout(w, h, depth, layout int) {
	cw, ch := (w+1)/2, (h+1)/2

	switch layout {
	case 422:
		ch = h
	case 444:
		cw, ch = w, h
	}

	ny, nc := w*h, cw*ch

	m.Width, m.Height, m.Depth, m.Layout = w, h, depth, layout
	m.StrideY, m.StrideC = w, cw

	if depth > 8 {
		m.Y, m.Cb, m.Cr = nil, nil, nil
		m.Y16, m.Cb16, m.Cr16 = grow(m.Y16, ny), grow(m.Cb16, nc), grow(m.Cr16, nc)

		return
	}

	m.Y16, m.Cb16, m.Cr16 = nil, nil, nil
	m.Y, m.Cb, m.Cr = grow(m.Y, ny), grow(m.Cb, nc), grow(m.Cr, nc)
}

func grow[T uint8 | uint16](s []T, n int) []T {
	if cap(s) < n {
		return make([]T, n)
	}

	return s[:n]
}

// Surface is a decoded picture in the decoder's memory.
type Surface interface {
	// Size is the size of the decoded picture, which the hardware may have cropped.
	Size() (width, height int)
	// Map copies the picture to memory, reusing the planes of dst.
	Map(dst *Image) error
	// Release gives the picture back to the decoder.
	Release()
}

// FrameDecoder decodes whole access units. Its methods are not safe for concurrent use, those of its surfaces are.
type FrameDecoder interface {
	// Send queues one access unit, Annex B with the parameter sets in band for H.264 and HEVC.
	Send(unit []byte, pts time.Duration) error
	// Receive is the next picture in display order and the time of its access unit, io.EOF after Flush and the last.
	Receive() (Surface, time.Duration, error)
	// Flush ends the stream.
	Flush() error
	// Reset drops everything queued, the next unit has to be a key frame.
	Reset() error
	// Close stops the decoder, surfaces still held stay valid.
	Close() error
}

// NewFrameDecoder opens a decoder for c, ErrUnsupported without hardware for it.
func NewFrameDecoder(c Config) (FrameDecoder, error) {
	return newFrameDecoder(c)
}

func (c Config) surfaces(holds int) int {
	if c.Surfaces > 0 {
		return c.Surfaces
	}

	refs := 16
	if c.Codec == VP9 || c.Codec == AV1 {
		refs = 8
	}

	return refs + 1 + holds
}
