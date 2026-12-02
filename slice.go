package hwdec

// SliceDecoder decodes slices parsed by the caller, who also manages the references.
type SliceDecoder interface {
	// NewSurface returns memory for a picture.
	NewSurface() (Surface, error)
	// BeginH264 starts a picture or a field.
	BeginH264(p *H264Picture) error
	// SliceH264 adds one slice.
	SliceH264(s *H264Slice) error
	// BeginHEVC starts a picture.
	BeginHEVC(p *HEVCPicture) error
	// SliceHEVC adds one slice segment.
	SliceHEVC(s *HEVCSlice) error
	// DecodeVP9 decodes a VP9 frame.
	DecodeVP9(p *VP9Picture) error
	// DecodeAV1 decodes an AV1 frame.
	DecodeAV1(p *AV1Picture) error
	// End completes the picture or the field.
	End() error
	// Reset forgets the references, the next picture starts the stream again.
	Reset() error
	// Close stops the decoder, surfaces still held are no longer valid.
	Close() error
}

// NewSliceDecoder opens a decoder for c, ErrUnsupported without hardware for it.
func NewSliceDecoder(c Config) (SliceDecoder, error) {
	return newSliceDecoder(c)
}

// H264Ref is a reference picture.
type H264Ref struct {
	// Surface is nil when the picture is missing.
	Surface Surface
	// FrameIdx is frame_num, or the long term index.
	FrameIdx int
	// POC is the order count of the top and bottom field.
	POC [2]int
	// Used tells which fields are references.
	Used [2]bool
	// Long is set for a long term reference.
	Long bool
	// Field is 0 or 1 for the top or bottom field of a frame, -1 for the frame.
	Field int
}

// H264Picture holds the picture parameters of H.264.
type H264Picture struct {
	Surface Surface
	Refs    []H264Ref

	// SPSData and PPSData are the parameter sets as in the stream.
	SPSData, PPSData []byte

	WidthMbs, HeightMbs int
	FrameNum            int
	POC                 [2]int

	Field, Bottom, Second, MBAFF, Reference bool

	ChromaFormatIDC       int
	MaxNumRefFrames       int
	GapsInFrameNumAllowed bool
	FrameMbsOnly          bool
	MbAdaptiveFrameField  bool
	Direct8x8Inference    bool
	MinLumaBiPred8x8      bool
	Log2MaxFrameNum       int
	PicOrderCntType       int
	Log2MaxPicOrderCntLsb int
	DeltaPicOrderZero     bool

	CABAC, WeightedPred, Transform8x8, ConstrainedIntra bool
	BottomFieldPicOrder, DeblockingControl, Redundant   bool

	WeightedBipredIDC   int
	PicInitQpMinus26    int
	PicInitQsMinus26    int
	ChromaQpOffset      [2]int
	BitDepth, BitDepthC int
	FullRange           bool

	// Scaling4x4 and Scaling8x8 are the scaling lists in zigzag order.
	Scaling4x4 [6][16]uint8
	Scaling8x8 [6][64]uint8
}

// H264Weight are the prediction weights of one list entry.
type H264Weight struct {
	LumaWeight, LumaOffset     int
	ChromaWeight, ChromaOffset [2]int
}

// H264Slice holds the slice parameters of H.264.
type H264Slice struct {
	// Data is the NAL unit as in the stream, and HeaderBits the size of its header without emulation prevention.
	Data       []byte
	HeaderBits int

	FirstMb       int
	Type          int
	DirectSpatial bool
	CabacInitIDC  int
	QpDelta       int

	DisableDeblocking                 int
	AlphaC0OffsetDiv2, BetaOffsetDiv2 int

	// NumRefIdx is the number of active entries of each list.
	NumRefIdx       [2]int
	List            [2][]H264Ref
	LumaLog2Denom   int
	ChromaLog2Denom int
	Weights         [2][]H264Weight
}
