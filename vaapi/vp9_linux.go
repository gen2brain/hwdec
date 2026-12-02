//go:build amd64 || arm64

package vaapi

import (
	"encoding/binary"
	"fmt"
	"runtime"
	"unsafe"

	"github.com/gen2brain/hwdec"
)

const vaInvalidSurface = 0xffffffff

func (d *decoder) DecodeVP9(p *hwdec.VP9Picture) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return hwdec.ErrClosed
	}

	target, ok := p.Surface.(*surface)
	if !ok || target == nil || target.d != d || target.released {
		return fmt.Errorf("%w: foreign surface", hwdec.ErrUnsupported)
	}

	q := &p.Params
	sx, sy := 1, 1
	switch d.layout {
	case 422:
		sy = 0
	case 444:
		sx, sy = 0, 0
	}

	if d.codec != hwdec.VP9 || q.SubsamplingX != sx || q.SubsamplingY != sy || max(q.BitDepth, 8) != d.depth || q.Width > d.width || q.Height > d.height {
		return fmt.Errorf("%w: frame format", hwdec.ErrUnsupported)
	}

	if len(p.Data) == 0 || q.HeaderSize+q.CompressedSize > len(p.Data) {
		return fmt.Errorf("%w: frame", hwdec.ErrCorrupt)
	}

	le := binary.LittleEndian
	pic := make([]byte, 92)

	le.PutUint16(pic[0:], uint16(q.Width))
	le.PutUint16(pic[2:], uint16(q.Height))

	for i, r := range p.Refs {
		id := uint32(vaInvalidSurface)
		if s, ok := r.(*surface); ok && s != nil && s.d == d && !s.released {
			id = s.id
		}

		le.PutUint32(pic[4+4*i:], id)
	}

	if !q.KeyFrame && !q.IntraOnly {
		for _, r := range q.RefIdx {
			if le.Uint32(pic[4+4*(r&7):]) == vaInvalidSurface {
				return fmt.Errorf("%w: reference %d is not in this decoder", hwdec.ErrUnsupported, r)
			}
		}
	}

	lossless := q.BaseQ == 0 && q.DeltaQYDC == 0 && q.DeltaQUVDC == 0 && q.DeltaQUVAC == 0
	fields := uint32(q.SubsamplingX&1) | uint32(q.SubsamplingY&1)<<1 | bit(!q.KeyFrame, 2) | bit(q.ShowFrame, 3) |
		bit(q.ErrorResilient, 4) | bit(q.IntraOnly, 5) | bit(q.AllowHP, 6) | uint32(q.InterpFilter&7)<<7 |
		bit(q.ParallelMode, 10) | uint32(q.ResetContext&3)<<11 | bit(q.RefreshContext, 13) | uint32(q.ContextIdx&3)<<14 |
		bit(q.SegEnabled, 16) | bit(q.SegTemporal, 17) | bit(q.SegUpdateMap, 18) |
		uint32(q.RefIdx[0]&7)<<19 | bit(q.SignBias[1], 22) | uint32(q.RefIdx[1]&7)<<23 | bit(q.SignBias[2], 26) |
		uint32(q.RefIdx[2]&7)<<27 | bit(q.SignBias[3], 30) | bit(lossless, 31)
	le.PutUint32(pic[36:], fields)

	pic[40], pic[41] = byte(q.FilterLevel), byte(q.Sharpness)
	pic[42], pic[43] = byte(q.TileRowsLog2), byte(q.TileColsLog2)
	le.PutUint16(pic[44:], uint16(q.HeaderSize))
	le.PutUint16(pic[46:], uint16(q.CompressedSize))
	copy(pic[48:55], q.SegTreeProbs[:])
	copy(pic[55:58], q.SegPredProbs[:])
	pic[58], pic[59] = byte(q.Profile), byte(q.BitDepth)

	slice := make([]byte, 316)
	le.PutUint32(slice[0:], uint32(len(p.Data)))

	for s := range 8 {
		e := slice[12+36*s:]

		var flags uint16
		if q.SegEnabled && q.SegFeatureMask[s]&(1<<2) != 0 {
			flags |= 1 | uint16(q.SegFeatureData[s][2]&3)<<1
		}

		if q.SegEnabled && q.SegFeatureMask[s]&(1<<3) != 0 {
			flags |= 1 << 3
		}

		le.PutUint16(e[0:], flags)

		for r := range 4 {
			e[2+2*r], e[3+2*r] = byte(q.SegFilterLevel[s][r][0]), byte(q.SegFilterLevel[s][r][1])
		}

		le.PutUint16(e[10:], uint16(int16(q.SegQuant[s][0][1])))
		le.PutUint16(e[12:], uint16(int16(q.SegQuant[s][0][0])))
		le.PutUint16(e[14:], uint16(int16(q.SegQuant[s][1][1])))
		le.PutUint16(e[16:], uint16(int16(q.SegQuant[s][1][0])))
	}

	d.abort()
	d.invalidate(target.id)

	if err := check("vaBeginPicture", vaBeginPicture(d.dpy, d.context, target.id)); err != nil {
		return fmt.Errorf("%w: %w", hwdec.ErrDevice, err)
	}

	err := d.buffer(bufPicture, uintptr(len(pic)), unsafe.Pointer(&pic[0]))
	if err == nil {
		err = d.buffer(bufSlice, uintptr(len(slice)), unsafe.Pointer(&slice[0]))
	}

	if err == nil {
		err = d.buffer(bufSliceData, uintptr(len(p.Data)), unsafe.Pointer(&p.Data[0]))
	}

	if err == nil {
		err = check("vaRenderPicture", vaRenderPicture(d.dpy, d.context, &d.bufs[0], int32(len(d.bufs))))
	}

	if end := check("vaEndPicture", vaEndPicture(d.dpy, d.context)); err == nil {
		err = end
	}

	d.dropBuffers()
	runtime.KeepAlive(pic)
	runtime.KeepAlive(slice)
	runtime.KeepAlive(p.Data)

	if err != nil {
		return fmt.Errorf("%w: %w", hwdec.ErrDevice, err)
	}

	return nil
}
