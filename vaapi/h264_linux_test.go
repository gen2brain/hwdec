//go:build amd64 || arm64

package vaapi

import (
	"errors"
	"os"
	"strconv"
	"syscall"
	"testing"
	"unsafe"

	"github.com/gen2brain/hwdec"
)

func TestStructures(t *testing.T) {
	var (
		p vaPictureParameterH264
		s vaSliceParameterH264
		i vaImage
	)

	for _, c := range []struct {
		name      string
		got, want uintptr
	}{
		{"picture", unsafe.Sizeof(vaPictureH264{}), 36},
		{"picture parameters", unsafe.Sizeof(p), 672},
		{"width", unsafe.Offsetof(p.width), 612},
		{"seqFields", unsafe.Offsetof(p.seqFields), 620},
		{"initQp", unsafe.Offsetof(p.initQp), 628},
		{"picFields", unsafe.Offsetof(p.picFields), 632},
		{"frameNum", unsafe.Offsetof(p.frameNum), 636},
		{"matrix", unsafe.Sizeof(vaIQMatrixH264{}), 240},
		{"slice", unsafe.Sizeof(s), 3128},
		{"bitOffset", unsafe.Offsetof(s.bitOffset), 12},
		{"firstMb", unsafe.Offsetof(s.firstMb), 14},
		{"lists", unsafe.Offsetof(s.lists), 28},
		{"lumaDenom", unsafe.Offsetof(s.lumaDenom), 2332},
		{"weights", unsafe.Offsetof(s.weights), 2334},
		{"lumaWeight", unsafe.Offsetof(s.weights) + unsafe.Offsetof(s.weights[0].lumaWeight), 2336},
		{"chroma flag 1", unsafe.Offsetof(s.weights) + unsafe.Sizeof(s.weights[0]) + unsafe.Offsetof(s.weights[1].chromaFlag), 2852},
		{"image", unsafe.Sizeof(i), 120},
		{"image.buf", unsafe.Offsetof(i.buf), 52},
		{"image.dataSize", unsafe.Offsetof(i.dataSize), 60},
		{"image.pitches", unsafe.Offsetof(i.pitches), 68},
		{"image.offsets", unsafe.Offsetof(i.offsets), 80},
		{"pipeline", unsafe.Sizeof(vaPipeline{}), 224},
		{"pipeline.region", unsafe.Offsetof(vaPipeline{}.region), 8},
		{"pipeline.inputStandard", unsafe.Offsetof(vaPipeline{}.inputStandard), 16},
		{"pipeline.outputRegion", unsafe.Offsetof(vaPipeline{}.outputRegion), 24},
		{"pipeline.outputStd", unsafe.Offsetof(vaPipeline{}.outputStd), 36},
		{"rectangle", unsafe.Sizeof(vaRectangle{}), 8},
		{"descriptor", unsafe.Sizeof(vaPrimeDescriptor{}), 312},
		{"descriptor.objects", unsafe.Offsetof(vaPrimeDescriptor{}.objects), 16},
		{"descriptor.numLayers", unsafe.Offsetof(vaPrimeDescriptor{}.numLayers), 80},
		{"descriptor.layers", unsafe.Offsetof(vaPrimeDescriptor{}.layers), 84},
		{"attrib", unsafe.Sizeof(vaConfigAttrib{}), 8},
	} {
		if c.got != c.want {
			t.Errorf("%s: %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestZigzag(t *testing.T) {
	check := func(scan []uint8, n int) {
		seen := make([]bool, n*n)
		for _, v := range scan {
			seen[v] = true
		}

		for i, s := range seen {
			if !s {
				t.Errorf("%dx%d: %d missing", n, n, i)
			}
		}
	}

	check(zigzag4x4[:], 4)
	check(zigzag8x8[:], 8)
}

func TestPictureFlags(t *testing.T) {
	d := &decoder{}
	s := &surface{d: d, id: 9}

	for _, c := range []struct {
		ref  hwdec.H264Ref
		want uint32
	}{
		{hwdec.H264Ref{Surface: s, Field: -1, Used: [2]bool{true, true}}, picShort},
		{hwdec.H264Ref{Surface: s, Field: -1, Used: [2]bool{true, true}, Long: true}, picLong},
		{hwdec.H264Ref{Surface: s, Field: -1, Used: [2]bool{true, false}}, picShort | picTop},
		{hwdec.H264Ref{Surface: s, Field: -1, Used: [2]bool{false, true}}, picShort | picBottom},
		{hwdec.H264Ref{Surface: s, Field: 0, Used: [2]bool{true, true}}, picShort | picTop},
		{hwdec.H264Ref{Surface: s, Field: 1, Used: [2]bool{true, true}}, picShort | picBottom},
		{hwdec.H264Ref{Field: -1}, picInvalid},
	} {
		p := pictureH264(d, &c.ref)
		if p.flags != c.want {
			t.Errorf("%+v: flags %x, want %x", c.ref, p.flags, c.want)
		}

		if c.ref.Surface == nil && p.id != invalidSurface || c.ref.Surface != nil && p.id != 9 {
			t.Errorf("%+v: id %x", c.ref, p.id)
		}
	}
}

func TestParameters(t *testing.T) {
	d := &decoder{}
	target := &surface{d: d, id: 3}

	p := &hwdec.H264Picture{
		WidthMbs: 120, HeightMbs: 68, FrameNum: 7, POC: [2]int{20, 21}, Reference: true,
		ChromaFormatIDC: 1, BitDepth: 8, BitDepthC: 8, MaxNumRefFrames: 4,
		GapsInFrameNumAllowed: true, FrameMbsOnly: true, MbAdaptiveFrameField: true, Direct8x8Inference: true, MinLumaBiPred8x8: true,
		Log2MaxFrameNum: 9, PicOrderCntType: 2, Log2MaxPicOrderCntLsb: 8, DeltaPicOrderZero: true,
		CABAC: true, WeightedPred: true, WeightedBipredIDC: 2, Transform8x8: true, ConstrainedIntra: true,
		BottomFieldPicOrder: true, DeblockingControl: true, Redundant: true,
		ChromaQpOffset: [2]int{-3, 5}, PicInitQpMinus26: -6,
		Refs: []hwdec.H264Ref{{Surface: &surface{d: d, id: 5}, FrameIdx: 6, POC: [2]int{16, 17}, Used: [2]bool{true, true}, Field: -1}},
	}

	for k := range p.Scaling4x4[0] {
		p.Scaling4x4[0][k] = uint8(k)
	}

	q, m := parametersH264(p, target)

	if q.width != 119 || q.height != 67 || q.numRefs != 4 || q.frameNum != 7 || q.initQp != -6 || q.chromaQp != -3 || q.chromaQp2 != 5 {
		t.Errorf("parameters %+v", q)
	}

	if want := uint32(1 | 1<<3 | 1<<4 | 1<<5 | 1<<6 | 1<<7 | 5<<8 | 2<<12 | 4<<14 | 1<<18); q.seqFields != want {
		t.Errorf("sequence fields %x, want %x", q.seqFields, want)
	}

	if want := uint32(1 | 1<<1 | 2<<2 | 1<<4 | 1<<6 | 1<<7 | 1<<8 | 1<<9 | 1<<10); q.picFields != want {
		t.Errorf("picture fields %x, want %x", q.picFields, want)
	}

	if q.cur.id != 3 || q.cur.poc != [2]int32{20, 21} || q.refs[0].id != 5 || q.refs[0].frameIdx != 6 || q.refs[1] != missingH264 {
		t.Errorf("pictures %+v %+v %+v", q.cur, q.refs[0], q.refs[1])
	}

	if want := [16]uint8{0, 1, 5, 6, 2, 4, 7, 12, 3, 8, 11, 13, 9, 10, 14, 15}; m.l4[0] != want {
		t.Errorf("scaling list %v, want %v", m.l4[0], want)
	}

	p.Field, p.Bottom, p.Second = true, true, true

	if q, _ := parametersH264(p, target); q.cur.flags != picBottom|picShort || q.cur.poc != [2]int32{20, 21} || q.picFields&(1<<5) == 0 {
		t.Errorf("second field %+v", q.cur)
	}

	p.Second = false

	if q, _ := parametersH264(p, target); q.cur.poc != [2]int32{0, 21} {
		t.Errorf("first field %+v", q.cur)
	}
}

func TestSliceParameters(t *testing.T) {
	d := &decoder{}
	q := sliceH264(d, &hwdec.H264Slice{
		Data: make([]byte, 100), HeaderBits: 37, FirstMb: 12, Type: 1, DirectSpatial: true, CabacInitIDC: 2, QpDelta: -4,
		DisableDeblocking: 1, AlphaC0OffsetDiv2: -2, BetaOffsetDiv2: 3, NumRefIdx: [2]int{2, 1}, LumaLog2Denom: 5, ChromaLog2Denom: 6,
		List:    [2][]hwdec.H264Ref{{{Surface: &surface{d: d, id: 8}, Field: -1, Used: [2]bool{true, true}}}},
		Weights: [2][]hwdec.H264Weight{{{LumaWeight: 30, LumaOffset: -1, ChromaWeight: [2]int{31, 32}, ChromaOffset: [2]int{-2, -3}}}},
	})

	if q.size != 100 || q.bitOffset != 45 || q.firstMb != 12 || q.typ != 1 || q.direct != 1 || q.cabacInit != 2 || q.qpDelta != -4 ||
		q.deblock != 1 || q.alpha != -2 || q.beta != 3 || q.numRef != [2]uint8{1, 0} || q.lumaDenom != 5 || q.chromaDen != 6 {
		t.Errorf("slice %+v", q)
	}

	if q.lists[0][0].id != 8 || q.lists[0][1] != missingH264 || q.lists[1][0] != missingH264 {
		t.Error("lists")
	}

	w := &q.weights[0]
	if w.lumaFlag != 1 || w.lumaWeight[0] != 30 || w.lumaOffset[0] != -1 || w.chromaWeight[0] != [2]int16{31, 32} || w.chromaOffset[0] != [2]int16{-2, -3} {
		t.Errorf("weights %+v", w)
	}

	if q.weights[1].lumaFlag != 0 {
		t.Error("weights of an empty list")
	}
}

func TestSharedBuffer(t *testing.T) {
	pipe := func() (int32, int32) {
		var p [2]int
		if err := syscall.Pipe(p[:]); err != nil {
			t.Fatal(err)
		}

		return int32(p[0]), int32(p[1])
	}

	isOpen := func(fd int32) bool {
		_, err := os.Stat("/proc/self/fd/" + strconv.Itoa(int(fd)))

		return err == nil
	}

	a, extra := pipe()

	desc := &vaPrimeDescriptor{fourcc: fourccNV12, numObjects: 2, numLayers: 1}
	desc.objects[0] = vaPrimeObject{fd: a, modifier: 7}
	desc.objects[1] = vaPrimeObject{fd: extra, modifier: 7}
	desc.layers[0] = vaPrimeLayer{planes: 2, offset: [4]uint32{0, 4096}, pitch: [4]uint32{64, 64}}

	b, err := sharedBuffer(desc, fourccNV12, 64, 32)
	if err != nil {
		t.Fatal(err)
	}

	if b.Modifier != 7 || len(b.Planes) != 2 || b.Planes[1] != (hwdec.DMABufPlane{FD: int(a), Offset: 4096, Pitch: 64}) || b.Width != 64 || b.Height != 32 {
		t.Errorf("%+v", b)
	}

	if !isOpen(a) || isOpen(extra) {
		t.Error("used descriptor closed or unused one open")
	}

	closeDescriptors(b)

	if isOpen(a) {
		t.Error("descriptor left open")
	}

	for name, change := range map[string]func(*vaPrimeDescriptor){
		"format":   func(d *vaPrimeDescriptor) { d.fourcc++ },
		"layers":   func(d *vaPrimeDescriptor) { d.numLayers = 2 },
		"planes":   func(d *vaPrimeDescriptor) { d.layers[0].planes = 3 },
		"object":   func(d *vaPrimeDescriptor) { d.layers[0].object[1] = 2 },
		"modifier": func(d *vaPrimeDescriptor) { d.objects[1].modifier = 8; d.layers[0].object[1] = 1 },
	} {
		a, c := pipe()
		bad := *desc
		bad.objects[0].fd, bad.objects[1].fd = a, c
		change(&bad)

		if _, err := sharedBuffer(&bad, fourccNV12, 64, 32); !errors.Is(err, hwdec.ErrUnsupported) {
			t.Errorf("%s: %v", name, err)
		}

		if isOpen(a) || isOpen(c) {
			t.Errorf("%s: descriptors left open", name)
		}
	}
}

func TestSharedOutlivesClose(t *testing.T) {
	var p [2]int
	if err := syscall.Pipe(p[:]); err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(p[1])

	f, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}

	d := &decoder{dev: f, live: 1, shared: map[uint32]*hwdec.DMABuf{1: {Planes: []hwdec.DMABufPlane{{FD: p[0]}, {FD: p[0]}}}}}
	s := &surface{d: d, id: 1}

	d.Close()

	if _, err := os.Stat("/proc/self/fd/" + strconv.Itoa(p[0])); err != nil {
		t.Error("descriptor closed while a surface is held")
	}

	s.Release()
	s.Release()

	if _, err := os.Stat("/proc/self/fd/" + strconv.Itoa(p[0])); err == nil {
		t.Error("descriptor left open")
	}
}

func TestForeignReferences(t *testing.T) {
	d, other := &decoder{}, &decoder{}

	for name, s := range map[string]*surface{
		"other decoder": {d: other, id: 4},
		"released":      {d: d, id: 4, released: true},
	} {
		if p := pictureH264(d, &hwdec.H264Ref{Surface: s, Field: -1}); p != missingH264 {
			t.Errorf("H.264 %s: %+v", name, p)
		}

		if p := pictureHEVC(d, &hwdec.HEVCRef{Surface: s}); p.id != invalidSurface || p.flags != hevcInvalid {
			t.Errorf("HEVC %s: %+v", name, p)
		}
	}
}
