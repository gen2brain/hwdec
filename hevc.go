package hwdec

// HEVCRef is a reference picture.
type HEVCRef struct {
	Surface Surface
	POC     int
	Long    bool
	// Before, After and LongCurr tell which part of the reference picture set of the current picture it is in.
	Before, After, LongCurr bool
}

// HEVCParams are the parameters of an HEVC picture.
type HEVCParams struct {
	Width, Height, POC  int
	ChromaFormatIDC     int
	BitDepth, BitDepthC int
	IRAP, IDR           bool
	FullRange           bool

	SeparatePlanes, PCM, ScalingList, TransformSkip, AMP, StrongIntraSmoothing bool
	SignDataHiding, ConstrainedIntra, CuQpDelta, WeightedPred, WeightedBipred  bool
	TransquantBypass, Tiles, EntropySync, LoopFilterSlices, LoopFilterTiles    bool
	PCMLoopFilterDisabled, ListsModification, LongTermRefs, TemporalMVP        bool
	CabacInit, OutputFlag, DependentSlices, SliceChromaQpOffsets, SAO          bool
	DeblockingOverride, DeblockingDisabled, SliceHeaderExtension               bool

	TransformSkipRotation, TransformSkipContext, ImplicitRdpcm, ExplicitRdpcm bool
	ExtendedPrecision, IntraSmoothingDisabled, HighPrecisionOffsets           bool
	PersistentRice, CabacBypassAlignment, CrossComponentPrediction            bool
	ChromaQpOffsetList                                                        bool

	MaxDecPicBuffering, MaxNumReorder        int
	MaxSubLayers                             int
	PCMBitDepth, PCMBitDepthC                int
	Log2MinCb, Log2Ctb, Log2MinTb, Log2MaxTb int
	Log2MinPCM, Log2MaxPCM                   int
	MaxTrHierarchyIntra, MaxTrHierarchyInter int
	InitQp, DiffCuQpDeltaDepth               int
	CbQpOffset, CrQpOffset                   int
	Log2ParallelMerge, Log2MaxPOCLsb         int
	NumShortTermSets, NumLongTermSPS         int
	NumRefIdxDefault                         [2]int
	BetaOffsetDiv2, TcOffsetDiv2             int
	NumExtraSliceHeaderBits                  int
	ShortTermSetBits, NumDeltaPocsRef        int

	Log2MaxTransformSkipSize, DiffCuChromaQpOffsetDepth int
	Log2SaoOffsetScaleLuma, Log2SaoOffsetScaleChroma    int
	ChromaQpOffsetListLen                               int
	CbQpOffsetList, CrQpOffsetList                      [6]int

	ColumnWidths, RowHeights []uint32

	// Scaling4x4 and the others are the scaling lists in raster order.
	Scaling4x4   [6][16]uint8
	Scaling8x8   [6][64]uint8
	Scaling16x16 [6][64]uint8
	Scaling32x32 [2][64]uint8
	ScalingDC16  [6]uint8
	ScalingDC32  [2]uint8
}

func (p *HEVCParams) rangeExtension() bool {
	return p.TransformSkipRotation || p.TransformSkipContext || p.ImplicitRdpcm || p.ExplicitRdpcm || p.ExtendedPrecision ||
		p.IntraSmoothingDisabled || p.HighPrecisionOffsets || p.PersistentRice || p.CabacBypassAlignment ||
		p.CrossComponentPrediction || p.ChromaQpOffsetList || p.Log2MaxTransformSkipSize > 2 ||
		p.Log2SaoOffsetScaleLuma != 0 || p.Log2SaoOffsetScaleChroma != 0
}

// HEVCPicture describes an HEVC picture to decode.
type HEVCPicture struct {
	Surface Surface
	Refs    []HEVCRef
	Params  HEVCParams

	// VPSData, SPSData and PPSData are the parameter sets as in the stream.
	VPSData, SPSData, PPSData []byte
}

// HEVCSliceParams are the parameters of an HEVC slice segment.
type HEVCSliceParams struct {
	// HeaderSize is the size of the NAL unit before the slice data without emulation prevention, HeaderEPB the bytes removed from it.
	HeaderSize, HeaderEPB int

	Address, Type, ColorPlane int

	Dependent, SAOLuma, SAOChroma, MVDL1Zero, CabacInit, TemporalMVP bool
	DeblockingDisabled, CollocatedL0, LoopFilterAcross               bool

	CollocatedRefIdx             int
	NumRefIdx                    [2]int
	QpDelta                      int
	CbQpOffset, CrQpOffset       int
	BetaOffsetDiv2, TcOffsetDiv2 int
	MaxNumMergeCand              int
	EntryPoints                  int
	CuChromaQpOffset             bool

	Weighted                   bool
	LumaLog2, ChromaLog2       int
	LumaWeight, LumaOffset     [2][16]int16
	ChromaWeight, ChromaOffset [2][16][2]int16
}

// HEVCSlice is one HEVC slice segment.
type HEVCSlice struct {
	// Data is the NAL unit as in the stream.
	Data   []byte
	Params HEVCSliceParams
	// List holds indices into the references of the picture, -1 for one that is missing.
	List [2][]int
}
