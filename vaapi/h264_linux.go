//go:build amd64 || arm64

package vaapi

import "github.com/gen2brain/hwdec"

const (
	picInvalid = 0x01
	picTop     = 0x02
	picBottom  = 0x04
	picShort   = 0x08
	picLong    = 0x10
)

type vaPictureH264 struct {
	id       uint32
	frameIdx uint32
	flags    uint32
	poc      [2]int32
	_        [4]uint32
}

type vaPictureParameterH264 struct {
	cur       vaPictureH264
	refs      [16]vaPictureH264
	width     uint16
	height    uint16
	depthLuma uint8
	depthC    uint8
	numRefs   uint8
	_         uint8
	seqFields uint32
	groups    uint8
	groupType uint8
	groupRate uint16
	initQp    int8
	initQs    int8
	chromaQp  int8
	chromaQp2 int8
	picFields uint32
	frameNum  uint16
	_         [34]byte
}

type vaIQMatrixH264 struct {
	l4 [6][16]uint8
	l8 [2][64]uint8
	_  [4]uint32
}

type vaSliceParameterH264 struct {
	size      uint32
	offset    uint32
	flag      uint32
	bitOffset uint16
	firstMb   uint16
	typ       uint8
	direct    uint8
	numRef    [2]uint8
	cabacInit uint8
	qpDelta   int8
	deblock   uint8
	alpha     int8
	beta      int8
	_         [3]byte
	lists     [2][32]vaPictureH264
	lumaDenom uint8
	chromaDen uint8
	weights   [2]vaWeightsH264
	_         [2]byte
	_         [4]uint32
}

type vaWeightsH264 struct {
	lumaFlag     uint8
	_            uint8
	lumaWeight   [32]int16
	lumaOffset   [32]int16
	chromaFlag   uint8
	_            uint8
	chromaWeight [32][2]int16
	chromaOffset [32][2]int16
}

var zigzag4x4 = [16]uint8{0, 1, 4, 8, 5, 2, 3, 6, 9, 12, 13, 10, 7, 11, 14, 15}

var zigzag8x8 = [64]uint8{
	0, 1, 8, 16, 9, 2, 3, 10, 17, 24, 32, 25, 18, 11, 4, 5,
	12, 19, 26, 33, 40, 48, 41, 34, 27, 20, 13, 6, 7, 14, 21, 28,
	35, 42, 49, 56, 57, 50, 43, 36, 29, 22, 15, 23, 30, 37, 44, 51,
	58, 59, 52, 45, 38, 31, 39, 46, 53, 60, 61, 54, 47, 55, 62, 63,
}

var missingH264 = vaPictureH264{id: invalidSurface, flags: picInvalid}

func pictureH264(d *decoder, r *hwdec.H264Ref) vaPictureH264 {
	s, ok := r.Surface.(*surface)
	if !ok || s == nil || s.d != d || s.released {
		return missingH264
	}

	p := vaPictureH264{id: s.id, frameIdx: uint32(r.FrameIdx), flags: picShort, poc: [2]int32{int32(r.POC[0]), int32(r.POC[1])}}
	if r.Long {
		p.flags = picLong
	}

	switch {
	case r.Field == 0, r.Field < 0 && r.Used == [2]bool{true, false}:
		p.flags |= picTop
	case r.Field == 1, r.Field < 0 && r.Used == [2]bool{false, true}:
		p.flags |= picBottom
	}

	return p
}

func bit(b bool, n uint) uint32 {
	if b {
		return 1 << n
	}

	return 0
}

func parametersH264(p *hwdec.H264Picture, target *surface) (*vaPictureParameterH264, *vaIQMatrixH264) {
	q := &vaPictureParameterH264{
		width: uint16(p.WidthMbs - 1), height: uint16(p.HeightMbs - 1),
		depthLuma: uint8(p.BitDepth - 8), depthC: uint8(p.BitDepthC - 8), numRefs: uint8(p.MaxNumRefFrames),
		initQp: int8(p.PicInitQpMinus26), initQs: int8(p.PicInitQsMinus26),
		chromaQp: int8(p.ChromaQpOffset[0]), chromaQp2: int8(p.ChromaQpOffset[1]), frameNum: uint16(p.FrameNum),
	}

	q.cur = vaPictureH264{id: target.id, frameIdx: uint32(p.FrameNum), poc: [2]int32{int32(p.POC[0]), int32(p.POC[1])}}

	if p.Field && !p.Bottom {
		q.cur.flags |= picTop

		if !p.Second {
			q.cur.poc[1] = 0
		}
	}

	if p.Field && p.Bottom {
		q.cur.flags |= picBottom

		if !p.Second {
			q.cur.poc[0] = 0
		}
	}

	if p.Reference {
		q.cur.flags |= picShort
	}

	for i := range q.refs {
		q.refs[i] = missingH264
		if i < len(p.Refs) {
			q.refs[i] = pictureH264(target.d, &p.Refs[i])
		}
	}

	q.seqFields = uint32(p.ChromaFormatIDC)&3 | bit(p.GapsInFrameNumAllowed, 3) | bit(p.FrameMbsOnly, 4) |
		bit(p.MbAdaptiveFrameField, 5) | bit(p.Direct8x8Inference, 6) | bit(p.MinLumaBiPred8x8, 7) |
		uint32(p.Log2MaxFrameNum-4)&15<<8 | uint32(p.PicOrderCntType)&3<<12 | uint32(p.Log2MaxPicOrderCntLsb-4)&15<<14 |
		bit(p.DeltaPicOrderZero, 18)

	q.picFields = bit(p.CABAC, 0) | bit(p.WeightedPred, 1) | uint32(p.WeightedBipredIDC)&3<<2 | bit(p.Transform8x8, 4) |
		bit(p.Field, 5) | bit(p.ConstrainedIntra, 6) | bit(p.BottomFieldPicOrder, 7) | bit(p.DeblockingControl, 8) |
		bit(p.Redundant, 9) | bit(p.Reference, 10)

	m := &vaIQMatrixH264{}

	for i := range m.l4 {
		for k, v := range p.Scaling4x4[i] {
			m.l4[i][zigzag4x4[k]] = v
		}
	}

	for i := range m.l8 {
		for k, v := range p.Scaling8x8[i] {
			m.l8[i][zigzag8x8[k]] = v
		}
	}

	return q, m
}

func sliceH264(d *decoder, s *hwdec.H264Slice) *vaSliceParameterH264 {
	q := &vaSliceParameterH264{
		size: uint32(len(s.Data)), bitOffset: uint16(8 + s.HeaderBits), firstMb: uint16(s.FirstMb), typ: uint8(s.Type),
		cabacInit: uint8(s.CabacInitIDC), qpDelta: int8(s.QpDelta),
		deblock: uint8(s.DisableDeblocking), alpha: int8(s.AlphaC0OffsetDiv2), beta: int8(s.BetaOffsetDiv2),
		lumaDenom: uint8(s.LumaLog2Denom), chromaDen: uint8(s.ChromaLog2Denom),
		direct: uint8(bit(s.DirectSpatial, 0)),
	}

	for i := range q.lists {
		if n := s.NumRefIdx[i]; n > 0 {
			q.numRef[i] = uint8(n - 1)
		}

		for k := range q.lists[i] {
			q.lists[i][k] = missingH264
			if k < len(s.List[i]) {
				q.lists[i][k] = pictureH264(d, &s.List[i][k])
			}
		}

		w := &q.weights[i]
		if len(s.Weights[i]) == 0 {
			continue
		}

		w.lumaFlag, w.chromaFlag = 1, 1

		for k, v := range s.Weights[i][:min(len(s.Weights[i]), 32)] {
			w.lumaWeight[k], w.lumaOffset[k] = int16(v.LumaWeight), int16(v.LumaOffset)

			for c := range 2 {
				w.chromaWeight[k][c], w.chromaOffset[k][c] = int16(v.ChromaWeight[c]), int16(v.ChromaOffset[c])
			}
		}
	}

	return q
}
