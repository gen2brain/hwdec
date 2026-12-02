//go:build amd64 || arm64

package vaapi

import (
	"encoding/binary"
	"fmt"
	"runtime"
	"unsafe"

	"github.com/gen2brain/hwdec"
)

const (
	av1PictureSize = 1160
	av1SliceSize   = 40
	av1MaxTiles    = 63
	av1Key         = 0
	av1MinSize     = 16
)

func (d *decoder) av1Surface(s hwdec.Surface) (*surface, bool) {
	t, ok := s.(*surface)

	return t, ok && t != nil && t.d == d && !t.released
}

func (d *decoder) DecodeAV1(p *hwdec.AV1Picture) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return hwdec.ErrClosed
	}

	target, ok := d.av1Surface(p.Surface)
	if !ok {
		return fmt.Errorf("%w: foreign surface", hwdec.ErrUnsupported)
	}

	display := target
	if q := &p.Params; q.Grain {
		if display, ok = d.av1Surface(p.Display); !ok || display == target {
			return fmt.Errorf("%w: foreign display surface", hwdec.ErrUnsupported)
		}
	}

	q := &p.Params
	if d.codec != hwdec.AV1 || av1Layout(q.Layout) != d.layout || max(q.BitDepth, 8) != d.depth || q.Width > d.width || q.Height > d.height || q.Width < av1MinSize || q.Height < av1MinSize ||
		q.TileCols > av1MaxTiles || q.TileRows > av1MaxTiles || len(q.TileWidths) != q.TileCols || len(q.TileHeights) != q.TileRows {
		return fmt.Errorf("%w: frame format", hwdec.ErrUnsupported)
	}

	if len(p.Tiles) != q.TileCols*q.TileRows || len(p.Data) == 0 {
		return fmt.Errorf("%w: tiles", hwdec.ErrCorrupt)
	}

	for _, t := range p.Tiles {
		if t.Offset < 0 || t.Size <= 0 || t.Offset+t.Size > len(p.Data) {
			return fmt.Errorf("%w: tile", hwdec.ErrCorrupt)
		}
	}

	pic := parametersAV1(d, p, target, display)

	slices := make([]byte, av1SliceSize*len(p.Tiles))
	for i, t := range p.Tiles {
		e := slices[av1SliceSize*i:]
		binary.LittleEndian.PutUint32(e[0:], uint32(t.Size))
		binary.LittleEndian.PutUint32(e[4:], uint32(t.Offset))
		binary.LittleEndian.PutUint16(e[12:], uint16(t.Row))
		binary.LittleEndian.PutUint16(e[14:], uint16(t.Col))
	}

	d.abort()
	d.invalidate(target.id)
	d.invalidate(display.id)

	if err := check("vaBeginPicture", vaBeginPicture(d.dpy, d.context, target.id)); err != nil {
		return fmt.Errorf("%w: %w", hwdec.ErrDevice, err)
	}

	err := d.buffer(bufPicture, uintptr(len(pic)), unsafe.Pointer(&pic[0]))
	if err == nil {
		err = d.buffers(bufSlice, av1SliceSize, len(p.Tiles), unsafe.Pointer(&slices[0]))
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
	runtime.KeepAlive(slices)
	runtime.KeepAlive(p.Data)

	if err != nil {
		return fmt.Errorf("%w: %w", hwdec.ErrDevice, err)
	}

	if display != target {
		return display.sync()
	}

	return nil
}

func av1Layout(l int) int {
	switch l {
	case 1:
		return 420
	case 2:
		return 422
	case 3:
		return 444
	}

	return 0
}

func parametersAV1(d *decoder, p *hwdec.AV1Picture, target, display *surface) []byte {
	q := &p.Params
	le := binary.LittleEndian
	b := make([]byte, av1PictureSize)

	b[0], b[1], b[2], b[3] = byte(q.Profile), byte(max(q.OrderHintBits-1, 0)), byte((q.BitDepth-8)/2), byte(q.MatrixCoefficients)

	sx, sy := q.Layout != 3, q.Layout == 1
	le.PutUint32(b[4:], bit(q.StillPicture, 0)|bit(q.SB128, 1)|bit(q.FilterIntra, 2)|bit(q.IntraEdgeFilter, 3)|
		bit(q.InterIntraCompound, 4)|bit(q.MaskedCompound, 5)|bit(q.DualFilter, 6)|bit(q.OrderHintEnabled, 7)|
		bit(q.JntComp, 8)|bit(q.CdefEnabled, 9)|bit(q.Layout == 0, 10)|bit(q.FullRange, 11)|bit(sx, 12)|bit(sy, 13)|
		bit(q.FilmGrainPresent, 15))

	le.PutUint32(b[8:], target.id)
	le.PutUint32(b[12:], display.id)
	le.PutUint16(b[32:], uint16(q.Width-1))
	le.PutUint16(b[34:], uint16(q.Height-1))

	for i, r := range p.Refs {
		id := uint32(invalidSurface)
		if s, ok := d.av1Surface(r); ok && (q.FrameType != av1Key || !q.ShowFrame) {
			id = s.id
		}

		le.PutUint32(b[40+4*i:], id)
	}

	for i, r := range q.RefIdx {
		b[72+i] = byte(r)
	}

	b[79], b[80] = byte(q.PrimaryRefFrame), byte(q.OrderHint)

	seg := b[84:]
	le.PutUint32(seg[0:], bit(q.SegEnabled, 0)|bit(q.SegUpdateMap, 1)|bit(q.SegTemporal, 2)|bit(q.SegUpdateData, 3))

	for s := range 8 {
		for f := range 8 {
			le.PutUint16(seg[4+16*s+2*f:], uint16(int16(q.SegFeatureData[s][f])))
		}

		seg[132+s] = q.SegFeatureMask[s]
	}

	if q.Grain {
		g := b[240:]
		le.PutUint32(g[0:], 1|bit(q.GrainChromaFromLuma, 1)|uint32(q.GrainScalingShift-8)&3<<2|uint32(q.GrainARCoeffLag)&3<<4|
			uint32(q.GrainARCoeffShift-6)&3<<6|uint32(q.GrainScaleShift)&3<<8|bit(q.GrainOverlap, 10)|bit(q.GrainClipToRestrictedRange, 11))
		le.PutUint16(g[4:], uint16(q.GrainSeed))

		g[6] = byte(q.GrainNumY)
		for i := range 14 {
			g[7+i], g[21+i] = q.GrainY[i][0], q.GrainY[i][1]
		}

		g[35] = byte(q.GrainNumCb)
		g[56] = byte(q.GrainNumCr)
		for i := range 10 {
			g[36+i], g[46+i] = q.GrainCb[i][0], q.GrainCb[i][1]
			g[57+i], g[67+i] = q.GrainCr[i][0], q.GrainCr[i][1]
		}

		for i, v := range q.GrainARY {
			g[77+i] = byte(v)
		}

		for i := range 25 {
			g[101+i], g[126+i] = byte(q.GrainARCb[i]), byte(q.GrainARCr[i])
		}

		g[151], g[152] = byte(q.GrainCbMult), byte(q.GrainCbLumaMult)
		le.PutUint16(g[154:], uint16(q.GrainCbOffset))
		g[156], g[157] = byte(q.GrainCrMult), byte(q.GrainCrLumaMult)
		le.PutUint16(g[158:], uint16(q.GrainCrOffset))
	}

	b[416], b[417] = byte(q.TileCols), byte(q.TileRows)

	for i, w := range q.TileWidths {
		le.PutUint16(b[418+2*i:], uint16(w-1))
	}

	for i, h := range q.TileHeights {
		le.PutUint16(b[544+2*i:], uint16(h-1))
	}

	le.PutUint16(b[670:], uint16(q.TileCols*q.TileRows-1))
	le.PutUint16(b[672:], uint16(q.ContextUpdateTileID))

	le.PutUint32(b[676:], uint32(q.FrameType)&3|bit(q.ShowFrame, 2)|bit(q.ShowableFrame, 3)|bit(q.ErrorResilient, 4)|
		bit(q.DisableCdfUpdate, 5)|bit(q.ScreenContentTools, 6)|bit(q.ForceIntegerMV, 7)|bit(q.IntraBC, 8)|
		bit(q.SuperRes, 9)|bit(q.HighPrecisionMV, 10)|bit(q.SwitchableMotionMode, 11)|bit(q.UseRefFrameMVs, 12)|
		bit(!q.RefreshContext, 13)|bit(q.UniformTileSpacing, 14)|bit(q.WarpedMotion, 15))

	b[680], b[681] = byte(q.SuperResDenom), byte(q.InterpFilter)
	b[682], b[683], b[684], b[685] = byte(q.FilterLevel[0]), byte(q.FilterLevel[1]), byte(q.FilterLevelU), byte(q.FilterLevelV)
	b[686] = byte(q.Sharpness&7) | byte(bit(q.DeltaEnabled, 3)|bit(q.DeltaUpdate, 4))

	for i, v := range q.RefDeltas {
		b[687+i] = byte(int8(v))
	}

	b[695], b[696] = byte(int8(q.ModeDeltas[0])), byte(int8(q.ModeDeltas[1]))
	b[697] = byte(q.BaseQIdx)
	b[698], b[699], b[700], b[701], b[702] = byte(int8(q.DeltaQYDC)), byte(int8(q.DeltaQUDC)), byte(int8(q.DeltaQUAC)), byte(int8(q.DeltaQVDC)), byte(int8(q.DeltaQVAC))

	if q.QM {
		le.PutUint16(b[704:], 1|uint16(q.QMY&15)<<1|uint16(q.QMU&15)<<5|uint16(q.QMV&15)<<9)
	}

	le.PutUint32(b[708:], bit(q.DeltaQPresent, 0)|uint32(q.DeltaQResLog2&3)<<1|bit(q.DeltaLFPresent, 3)|uint32(q.DeltaLFResLog2&3)<<4|
		bit(q.DeltaLFMulti, 6)|uint32(q.TxMode&3)<<7|bit(q.ReferenceSelect, 9)|bit(q.ReducedTxSet, 10)|bit(q.SkipMode, 11))

	b[712], b[713] = byte(max(q.CdefDamping-3, 0)), byte(q.CdefBits)
	for i := range 8 {
		b[714+i], b[722+i] = byte(q.CdefYStrengths[i]), byte(q.CdefUVStrengths[i])
	}

	lr := uint16(q.RestorationType[0]&3) | uint16(q.RestorationType[1]&3)<<2 | uint16(q.RestorationType[2]&3)<<4
	if lr != 0 {
		lr |= uint16(q.RestorationSize[0]-6)&3<<6 | uint16(q.RestorationSize[0]-q.RestorationSize[1])&1<<8
	}

	le.PutUint16(b[730:], lr)

	for i := range 7 {
		w := b[732+56*i:]
		le.PutUint32(w[0:], uint32(q.GlobalMotionType[i]))

		for k, v := range q.GlobalMotion[i] {
			le.PutUint32(w[4+4*k:], uint32(v))
		}

		w[36] = byte(bit(q.GlobalMotionInvalid[i], 0))
	}

	return b
}
