//go:build amd64 || arm64

package vaapi

import (
	"testing"
	"unsafe"
)

func TestStructuresHEVC(t *testing.T) {
	var (
		p vaPictureParameterHEVC
		s vaSliceParameterHEVC
		m vaIQMatrixHEVC
	)

	for _, c := range []struct {
		name      string
		got, want uintptr
	}{
		{"picture", unsafe.Sizeof(vaPictureHEVC{}), 28},
		{"parameters", unsafe.Sizeof(p), 604},
		{"refs", unsafe.Offsetof(p.refs), 28},
		{"width", unsafe.Offsetof(p.width), 448},
		{"picFields", unsafe.Offsetof(p.picFields), 452},
		{"maxDecPicBuffering", unsafe.Offsetof(p.maxDecPicBuffering), 456},
		{"columns", unsafe.Offsetof(p.columns), 476},
		{"sliceFields", unsafe.Offsetof(p.sliceFields), 556},
		{"log2POCLsb", unsafe.Offsetof(p.log2POCLsb), 560},
		{"extraHeaderBits", unsafe.Offsetof(p.extraHeaderBits), 567},
		{"shortTermBits", unsafe.Offsetof(p.shortTermBits), 568},
		{"slice", unsafe.Sizeof(s), 264},
		{"extended parameters", unsafe.Sizeof(vaPictureParameterHEVCExt{}), 1408},
		{"range extension", unsafe.Offsetof(vaPictureParameterHEVCExt{}.rext), 604},
		{"range extension lists", unsafe.Offsetof(vaPictureParameterHEVCRext{}.cbQpList), 9},
		{"extended slice", unsafe.Sizeof(vaSliceParameterHEVCExt{}), 452},
		{"slice range extension", unsafe.Offsetof(vaSliceParameterHEVCExt{}.rext), 264},
		{"slice range extension flags", unsafe.Offsetof(vaSliceParameterHEVCRext{}.flags), 180},
		{"byteOffset", unsafe.Offsetof(s.byteOffset), 12},
		{"address", unsafe.Offsetof(s.address), 16},
		{"lists", unsafe.Offsetof(s.lists), 20},
		{"flags", unsafe.Offsetof(s.flags), 52},
		{"collocated", unsafe.Offsetof(s.collocated), 56},
		{"weights", unsafe.Offsetof(s.weights), 66},
		{"mergeCand", unsafe.Offsetof(s.mergeCand), 246},
		{"entries", unsafe.Offsetof(s.entries), 248},
		{"matrix", unsafe.Sizeof(m), 1016},
		{"l8", unsafe.Offsetof(m.l8), 96},
		{"dc16", unsafe.Offsetof(m.dc16), 992},
	} {
		if c.got != c.want {
			t.Errorf("%s: %d, want %d", c.name, c.got, c.want)
		}
	}
}
