package hwdec

// VP9Picture describes a VP9 frame to decode.
type VP9Picture struct {
	Surface Surface
	// Refs are the surfaces of the eight reference slots, nil for an empty one.
	Refs [8]Surface
	// Data is the frame as in the stream.
	Data   []byte
	Params VP9Params
}

// VP9Params are the parameters of a VP9 frame.
type VP9Params struct {
	// RefWidth and RefHeight are the sizes of the reference slots.
	RefWidth, RefHeight [8]int

	// HeaderSize is the bytes of the uncompressed header and CompressedSize those of the compressed one.
	HeaderSize, CompressedSize int

	Profile, BitDepth          int
	SubsamplingX, SubsamplingY int
	Width, Height              int

	KeyFrame, ShowFrame, ErrorResilient, IntraOnly    bool
	RefreshContext, ParallelMode, AllowHP, UsePrevMVs bool
	ContextIdx, ResetContext, InterpFilter            int

	RefIdx   [3]int
	SignBias [4]bool

	FilterLevel, Sharpness int
	DeltaEnabled           bool
	RefDeltas              [4]int
	ModeDeltas             [2]int

	BaseQ, DeltaQYDC, DeltaQUVDC, DeltaQUVAC int

	SegEnabled, SegUpdateMap, SegTemporal, SegAbsDelta bool
	SegTreeProbs                                       [7]uint8
	SegPredProbs                                       [3]uint8
	SegFeatureMask                                     [8]uint8
	SegFeatureData                                     [8][4]int16

	// SegQuant are the luma and chroma DC and AC dequantizers of each segment, SegFilterLevel its loop filter levels by reference and mode.
	SegQuant       [8][2][2]int
	SegFilterLevel [8][4][2]int

	TileColsLog2, TileRowsLog2 int
}
