//go:build amd64 || arm64

package vaapi

import (
	"fmt"
	"runtime"
	"unsafe"

	"github.com/gen2brain/hwdec"
)

const (
	hevcInvalid  = 0x01
	hevcLong     = 0x08
	hevcBefore   = 0x10
	hevcAfter    = 0x20
	hevcLongCurr = 0x40

	hevcRefs = 15
)

type vaPictureHEVC struct {
	id    uint32
	poc   int32
	flags uint32
	_     [4]uint32
}

type vaPictureParameterHEVC struct {
	cur       vaPictureHEVC
	refs      [hevcRefs]vaPictureHEVC
	width     uint16
	height    uint16
	picFields uint32

	maxDecPicBuffering uint8
	depthLuma, depthC  uint8
	pcmLuma, pcmC      uint8
	log2MinCb          uint8
	log2DiffCb         uint8
	log2MinTb          uint8
	log2DiffTb         uint8
	log2MinPCM         uint8
	log2DiffPCM        uint8
	trIntra, trInter   uint8
	initQp             int8
	cuQpDeltaDepth     uint8
	cbQp, crQp         int8
	parallelMerge      uint8
	tileCols, tileRows uint8
	columns            [19]uint16
	rows               [21]uint16

	sliceFields uint32

	log2POCLsb      uint8
	shortTermSets   uint8
	longTermSPS     uint8
	numRef          [2]uint8
	beta, tc        int8
	extraHeaderBits uint8
	shortTermBits   uint32
	_               [8]uint32
}

type vaIQMatrixHEVC struct {
	l4   [6][16]uint8
	l8   [6][64]uint8
	l16  [6][64]uint8
	l32  [2][64]uint8
	dc16 [6]uint8
	dc32 [2]uint8
	_    [4]uint32
}

type vaWeightsHEVC struct {
	luma         [hevcRefs]int8
	lumaOffset   [hevcRefs]int8
	chroma       [hevcRefs][2]int8
	chromaOffset [hevcRefs][2]int8
}

type vaSliceParameterHEVC struct {
	size       uint32
	offset     uint32
	flag       uint32
	byteOffset uint32
	address    uint32
	lists      [2][hevcRefs]uint8
	flags      uint32
	collocated uint8
	numRef     [2]uint8
	qpDelta    int8
	cbQp, crQp int8
	beta, tc   int8
	lumaLog2   uint8
	deltaLog2C int8
	weights    [2]vaWeightsHEVC
	mergeCand  uint8
	entries    uint16
	subset     uint16
	emulation  uint16
	_          [2]uint32
}

type vaPictureParameterHEVCRext struct {
	fields          uint32
	cuChromaQpDepth uint8
	chromaQpListLen uint8
	saoScaleLuma    uint8
	saoScaleChroma  uint8
	log2MaxTSkip    uint8
	cbQpList        [6]int8
	crQpList        [6]int8
	_               [3]uint8
}

type vaPictureParameterHEVCExt struct {
	base vaPictureParameterHEVC
	rext vaPictureParameterHEVCRext
	_    [780]uint8
}

type vaSliceOffsetsHEVC struct {
	luma   [hevcRefs]int16
	chroma [hevcRefs][2]int16
}

type vaSliceParameterHEVCRext struct {
	offsets [2]vaSliceOffsetsHEVC
	flags   uint32
	actQp   [3]int8
	_       uint8
}

type vaSliceParameterHEVCExt struct {
	base vaSliceParameterHEVC
	rext vaSliceParameterHEVCRext
}

func rangeExtensionHEVC(p *hwdec.HEVCParams) bool {
	return p.TransformSkipRotation || p.TransformSkipContext || p.ImplicitRdpcm || p.ExplicitRdpcm || p.ExtendedPrecision ||
		p.IntraSmoothingDisabled || p.HighPrecisionOffsets || p.PersistentRice || p.CabacBypassAlignment ||
		p.CrossComponentPrediction || p.ChromaQpOffsetList || p.Log2MaxTransformSkipSize > 2 ||
		p.Log2SaoOffsetScaleLuma != 0 || p.Log2SaoOffsetScaleChroma != 0
}

func pictureHEVC(d *decoder, r *hwdec.HEVCRef) vaPictureHEVC {
	s, ok := r.Surface.(*surface)
	if !ok || s == nil || s.d != d || s.released {
		return vaPictureHEVC{id: invalidSurface, flags: hevcInvalid}
	}

	return vaPictureHEVC{id: s.id, poc: int32(r.POC), flags: bit(r.Long, 3) | bit(r.Before, 4) | bit(r.After, 5) | bit(r.LongCurr, 6)}
}

func parametersHEVC(pic *hwdec.HEVCPicture, target *surface) (*vaPictureParameterHEVCExt, *vaIQMatrixHEVC) {
	p := &pic.Params

	x := &vaPictureParameterHEVCExt{base: vaPictureParameterHEVC{
		cur:   vaPictureHEVC{id: target.id, poc: int32(p.POC)},
		width: uint16(p.Width), height: uint16(p.Height),

		maxDecPicBuffering: uint8(p.MaxDecPicBuffering),
		depthLuma:          uint8(p.BitDepth - 8),
		depthC:             uint8(p.BitDepthC - 8),
		log2MinCb:          uint8(p.Log2MinCb - 3),
		log2DiffCb:         uint8(p.Log2Ctb - p.Log2MinCb),
		log2MinTb:          uint8(p.Log2MinTb - 2),
		log2DiffTb:         uint8(p.Log2MaxTb - p.Log2MinTb),
		trIntra:            uint8(p.MaxTrHierarchyIntra),
		trInter:            uint8(p.MaxTrHierarchyInter),
		initQp:             int8(p.InitQp - 26),
		cuQpDeltaDepth:     uint8(p.DiffCuQpDeltaDepth),
		cbQp:               int8(p.CbQpOffset),
		crQp:               int8(p.CrQpOffset),
		parallelMerge:      uint8(p.Log2ParallelMerge - 2),
		log2POCLsb:         uint8(p.Log2MaxPOCLsb - 4),
		shortTermSets:      uint8(p.NumShortTermSets),
		longTermSPS:        uint8(p.NumLongTermSPS),
		numRef:             [2]uint8{uint8(p.NumRefIdxDefault[0] - 1), uint8(p.NumRefIdxDefault[1] - 1)},
		beta:               int8(p.BetaOffsetDiv2),
		tc:                 int8(p.TcOffsetDiv2),
		extraHeaderBits:    uint8(p.NumExtraSliceHeaderBits),
		shortTermBits:      uint32(p.ShortTermSetBits),
	}}

	q := &x.base

	if p.PCM {
		q.pcmLuma, q.pcmC = uint8(p.PCMBitDepth-1), uint8(p.PCMBitDepthC-1)
		q.log2MinPCM, q.log2DiffPCM = uint8(p.Log2MinPCM-3), uint8(p.Log2MaxPCM-p.Log2MinPCM)
	}

	for i := range q.refs {
		q.refs[i] = vaPictureHEVC{id: invalidSurface, flags: hevcInvalid}
		if i < len(pic.Refs) {
			q.refs[i] = pictureHEVC(target.d, &pic.Refs[i])
		}
	}

	if p.Tiles {
		q.tileCols, q.tileRows = uint8(len(p.ColumnWidths)-1), uint8(len(p.RowHeights)-1)

		for i, v := range p.ColumnWidths[:min(len(p.ColumnWidths), len(q.columns))] {
			q.columns[i] = uint16(v - 1)
		}

		for i, v := range p.RowHeights[:min(len(p.RowHeights), len(q.rows))] {
			q.rows[i] = uint16(v - 1)
		}
	}

	q.picFields = uint32(p.ChromaFormatIDC)&3 | bit(p.SeparatePlanes, 2) | bit(p.PCM, 3) | bit(p.ScalingList, 4) |
		bit(p.TransformSkip, 5) | bit(p.AMP, 6) | bit(p.StrongIntraSmoothing, 7) | bit(p.SignDataHiding, 8) |
		bit(p.ConstrainedIntra, 9) | bit(p.CuQpDelta, 10) | bit(p.WeightedPred, 11) | bit(p.WeightedBipred, 12) |
		bit(p.TransquantBypass, 13) | bit(p.Tiles, 14) | bit(p.EntropySync, 15) | bit(p.LoopFilterSlices, 16) |
		bit(p.LoopFilterTiles, 17) | bit(p.PCMLoopFilterDisabled, 18) | bit(p.MaxNumReorder == 0, 19)

	q.sliceFields = bit(p.ListsModification, 0) | bit(p.LongTermRefs, 1) | bit(p.TemporalMVP, 2) | bit(p.CabacInit, 3) |
		bit(p.OutputFlag, 4) | bit(p.DependentSlices, 5) | bit(p.SliceChromaQpOffsets, 6) | bit(p.SAO, 7) |
		bit(p.DeblockingOverride, 8) | bit(p.DeblockingDisabled, 9) | bit(p.SliceHeaderExtension, 10) |
		bit(p.IRAP, 11) | bit(p.IDR, 12)

	x.rext = vaPictureParameterHEVCRext{
		fields: bit(p.TransformSkipRotation, 0) | bit(p.TransformSkipContext, 1) | bit(p.ImplicitRdpcm, 2) |
			bit(p.ExplicitRdpcm, 3) | bit(p.ExtendedPrecision, 4) | bit(p.IntraSmoothingDisabled, 5) |
			bit(p.HighPrecisionOffsets, 6) | bit(p.PersistentRice, 7) | bit(p.CabacBypassAlignment, 8) |
			bit(p.CrossComponentPrediction, 9) | bit(p.ChromaQpOffsetList, 10),
		saoScaleLuma:   uint8(p.Log2SaoOffsetScaleLuma),
		saoScaleChroma: uint8(p.Log2SaoOffsetScaleChroma),
		log2MaxTSkip:   uint8(max(p.Log2MaxTransformSkipSize-2, 0)),
	}

	if p.ChromaQpOffsetList && p.ChromaQpOffsetListLen > 0 {
		x.rext.cuChromaQpDepth, x.rext.chromaQpListLen = uint8(p.DiffCuChromaQpOffsetDepth), uint8(p.ChromaQpOffsetListLen-1)

		for i := range min(p.ChromaQpOffsetListLen, 6) {
			x.rext.cbQpList[i], x.rext.crQpList[i] = int8(p.CbQpOffsetList[i]), int8(p.CrQpOffsetList[i])
		}
	}

	if !p.ScalingList {
		return x, nil
	}

	m := &vaIQMatrixHEVC{
		l4: p.Scaling4x4, l8: p.Scaling8x8, l16: p.Scaling16x16, l32: p.Scaling32x32,
		dc16: p.ScalingDC16, dc32: p.ScalingDC32,
	}

	return x, m
}

func sliceHEVC(s *hwdec.HEVCSlice) *vaSliceParameterHEVCExt {
	p := &s.Params

	x := &vaSliceParameterHEVCExt{base: vaSliceParameterHEVC{
		size: uint32(len(s.Data)), byteOffset: uint32(p.HeaderSize), address: uint32(p.Address),
		collocated: 0xff, qpDelta: int8(p.QpDelta), cbQp: int8(p.CbQpOffset), crQp: int8(p.CrQpOffset),
		beta: int8(p.BetaOffsetDiv2), tc: int8(p.TcOffsetDiv2),
		mergeCand: uint8(5 - p.MaxNumMergeCand), entries: uint16(p.EntryPoints), emulation: uint16(p.HeaderEPB),
	}, rext: vaSliceParameterHEVCRext{flags: bit(p.CuChromaQpOffset, 0)}}

	q := &x.base

	q.flags = bit(p.Dependent, 1) | uint32(p.Type)&3<<2 | uint32(p.ColorPlane)&3<<4 | bit(p.SAOLuma, 6) | bit(p.SAOChroma, 7) |
		bit(p.MVDL1Zero, 8) | bit(p.CabacInit, 9) | bit(p.TemporalMVP, 10) | bit(p.DeblockingDisabled, 11) |
		bit(p.CollocatedL0, 12) | bit(p.LoopFilterAcross, 13)

	if p.TemporalMVP {
		q.collocated = uint8(p.CollocatedRefIdx)
	}

	for l := range 2 {
		if n := p.NumRefIdx[l]; n > 0 {
			q.numRef[l] = uint8(n - 1)
		}

		for k := range q.lists[l] {
			q.lists[l][k] = 0xff
			if k < len(s.List[l]) && s.List[l][k] >= 0 {
				q.lists[l][k] = uint8(s.List[l][k])
			}
		}
	}

	if !p.Weighted {
		return x
	}

	q.lumaLog2, q.deltaLog2C = uint8(p.LumaLog2), int8(p.ChromaLog2-p.LumaLog2)

	for l := range 2 {
		for k := range min(p.NumRefIdx[l], hevcRefs) {
			w := &q.weights[l]
			w.luma[k], w.lumaOffset[k] = int8(int(p.LumaWeight[l][k])-(1<<p.LumaLog2)), int8(p.LumaOffset[l][k])
			x.rext.offsets[l].luma[k] = p.LumaOffset[l][k]

			for c := range 2 {
				w.chroma[k][c], w.chromaOffset[k][c] = int8(int(p.ChromaWeight[l][k][c])-(1<<p.ChromaLog2)), int8(p.ChromaOffset[l][k][c])
				x.rext.offsets[l].chroma[k][c] = p.ChromaOffset[l][k][c]
			}
		}
	}

	return x
}

func chromaLayout(format int) int {
	switch format {
	case 1:
		return 420
	case 2:
		return 422
	case 3:
		return 444
	}

	return 0
}

func (d *decoder) BeginHEVC(p *hwdec.HEVCPicture) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return hwdec.ErrClosed
	}

	target, ok := p.Surface.(*surface)
	if !ok || target == nil || target.d != d || target.released {
		return fmt.Errorf("%w: foreign surface", hwdec.ErrUnsupported)
	}

	a := &p.Params
	if d.codec != hwdec.HEVC || a.Width != d.width || a.Height != d.height || chromaLayout(a.ChromaFormatIDC) != d.layout || a.SeparatePlanes ||
		!d.rext && rangeExtensionHEVC(a) || a.BitDepth != d.depth || a.BitDepthC != d.depth || len(p.Refs) > hevcRefs || a.Tiles && (len(a.ColumnWidths) > 20 || len(a.RowHeights) > 22) {
		return fmt.Errorf("%w: picture format", hwdec.ErrUnsupported)
	}

	d.abort()
	d.invalidate(target.id)

	if err := check("vaBeginPicture", vaBeginPicture(d.dpy, d.context, target.id)); err != nil {
		return fmt.Errorf("%w: %w", hwdec.ErrDevice, err)
	}

	d.open = true

	q, m := parametersHEVC(p, target)

	size := unsafe.Sizeof(q.base)
	if d.rext {
		size = unsafe.Sizeof(*q)
	}

	if err := d.buffer(bufPicture, size, unsafe.Pointer(q)); err != nil {
		return err
	}

	if m == nil {
		return nil
	}

	err := d.buffer(bufIQMatrix, unsafe.Sizeof(*m), unsafe.Pointer(m))

	runtime.KeepAlive(q)
	runtime.KeepAlive(m)

	return err
}

func (d *decoder) flushSlice() error {
	q := d.slice
	if q == nil {
		return nil
	}

	size := unsafe.Sizeof(q.base)
	if d.rext {
		size = unsafe.Sizeof(*q)
	}

	if err := d.buffer(bufSlice, size, unsafe.Pointer(q)); err != nil {
		return err
	}

	runtime.KeepAlive(q)

	d.bufs = append(d.bufs, d.sliceData)
	d.slice = nil

	return nil
}

func (d *decoder) SliceHEVC(s *hwdec.HEVCSlice) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed || !d.open || d.codec != hwdec.HEVC {
		return hwdec.ErrClosed
	}

	p := &s.Params
	if p.HeaderSize < 2 || p.HeaderSize >= len(s.Data) || p.NumRefIdx[0] > hevcRefs || p.NumRefIdx[1] > hevcRefs {
		return fmt.Errorf("%w: slice", hwdec.ErrUnsupported)
	}

	if err := d.flushSlice(); err != nil {
		return err
	}

	var id uint32
	if err := check("vaCreateBuffer", vaCreateBuffer(d.dpy, d.context, bufSliceData, uint32(len(s.Data)), 1, unsafe.Pointer(&s.Data[0]), &id)); err != nil {
		return fmt.Errorf("%w: %w", hwdec.ErrDevice, err)
	}

	runtime.KeepAlive(s)

	d.slice, d.sliceData = sliceHEVC(s), id

	return nil
}
