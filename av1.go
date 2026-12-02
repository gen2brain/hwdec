package hwdec

// AV1Tile is one tile of an AV1 frame.
type AV1Tile struct {
	// Offset and Size locate the tile in the data of the frame.
	Offset, Size int
	Row, Col     int
}

// AV1Picture describes an AV1 frame to decode.
type AV1Picture struct {
	Surface Surface
	// Display receives the picture with film grain, nil when none is applied.
	Display Surface
	// Refs are the surfaces of the eight reference slots, nil for an empty one.
	Refs   [8]Surface
	Data   []byte
	Tiles  []AV1Tile
	Params AV1Params
}

// AV1Params are the parameters of an AV1 frame.
type AV1Params struct {
	Profile, BitDepth, Layout int
	MatrixCoefficients        int
	FullRange                 bool
	OrderHintBits             int

	StillPicture, SB128, FilterIntra, IntraEdgeFilter, InterIntraCompound, MaskedCompound bool
	DualFilter, OrderHintEnabled, JntComp, CdefEnabled, FilmGrainPresent                  bool
	RestorationEnabled, RefFrameMVsEnabled                                                bool

	// MaxWidth and MaxHeight are the largest frame size of the sequence.
	MaxWidth, MaxHeight int
	// Width is the frame width after superres.
	Width, Height, SuperResDenom int
	// RefWidth and RefHeight are the sizes of the reference slots.
	RefWidth, RefHeight [8]int
	// RefreshFlags has a bit for each reference slot the frame replaces.
	RefreshFlags int

	FrameType, OrderHint, PrimaryRefFrame int
	RefIdx                                [7]int

	ShowFrame, ShowableFrame, ErrorResilient, DisableCdfUpdate, ScreenContentTools bool
	ForceIntegerMV, IntraBC, SuperRes, HighPrecisionMV, SwitchableMotionMode       bool
	UseRefFrameMVs, RefreshContext, UniformTileSpacing, WarpedMotion               bool
	ReferenceSelect, ReducedTxSet, SkipMode                                        bool
	InterpFilter, TxMode                                                           int

	TileCols, TileRows, ContextUpdateTileID int
	// TileWidths and TileHeights are in superblocks.
	TileWidths, TileHeights []int

	FilterLevel                           [2]int
	FilterLevelU, FilterLevelV, Sharpness int
	DeltaEnabled, DeltaUpdate             bool
	RefDeltas                             [8]int
	ModeDeltas                            [2]int

	BaseQIdx, DeltaQYDC, DeltaQUDC, DeltaQUAC, DeltaQVDC, DeltaQVAC int
	QM                                                              bool
	QMY, QMU, QMV                                                   int

	DeltaQPresent, DeltaLFPresent, DeltaLFMulti bool
	DeltaQResLog2, DeltaLFResLog2               int

	SegEnabled, SegUpdateMap, SegTemporal, SegUpdateData bool
	// SegFeatureMask has a bit for each enabled feature of a segment, SegFeatureData their values.
	SegFeatureMask [8]uint8
	SegFeatureData [8][8]int

	CdefDamping, CdefBits           int
	CdefYStrengths, CdefUVStrengths [8]int

	// RestorationType is the FrameRestorationType of each plane: none, Wiener, self-guided or switchable.
	RestorationType [3]int
	// RestorationSize is the log2 of the restoration unit size of luma and chroma.
	RestorationSize [2]int

	GlobalMotionType    [7]int
	GlobalMotion        [7][6]int32
	GlobalMotionInvalid [7]bool

	// Grain tells whether film grain is applied, with the parameters that follow as coded in the stream.
	Grain                                                            bool
	GrainSeed, GrainScalingShift, GrainARCoeffLag, GrainARCoeffShift int
	GrainScaleShift                                                  int
	GrainChromaFromLuma, GrainOverlap, GrainClipToRestrictedRange    bool
	GrainNumY, GrainNumCb, GrainNumCr                                int
	GrainY                                                           [14][2]uint8
	GrainCb, GrainCr                                                 [10][2]uint8
	GrainARY                                                         [24]int8
	GrainARCb, GrainARCr                                             [25]int8
	GrainCbMult, GrainCbLumaMult, GrainCbOffset                      int
	GrainCrMult, GrainCrLumaMult, GrainCrOffset                      int
}
