package hwdec

import (
	"bytes"
	"encoding/hex"
	"testing"
)

func TestUncrop(t *testing.T) {
	for _, c := range []struct {
		name      string
		hevc      bool
		sps, want string
	}{
		{"CVFC1_Sony_C", false, "2742e01f8d8d302c12e38707c3e8", "2742e01f8d8d302c12c8"},
		{"PPH10I4_Panasonic_A", false, "676e1029a6cd40780447da", "676e1029a6cd4078044480"},
		{"PPH444I4_Mitsubishi_A", false, "67f4102992739b80f0044fc4a0", "67f4102992739b80f0044c80"},
		{"CONFWIN_A_Sony_1", true,
			"420101214000000300100000030000030078a00d080f1a49634d6493222a92f2ee0500001f480003a980f84e084080005b8d80002dc6c0000989680004c4b557080410",
			"420101214000000300100000030000030078a00d080f1634d6493222a92f2ee0500001f480003a980f84e084080005b8d80002dc6c0000989680004c4b55708041"},
	} {
		sps, _ := hex.DecodeString(c.sps)
		want, _ := hex.DecodeString(c.want)

		f := uncropH264
		if c.hevc {
			f = uncropHEVC
		}

		got := f(bytes.Clone(sps))
		if !bytes.Equal(got, want) {
			t.Errorf("%s: %x, want %x", c.name, got, want)
		}

		if again := f(bytes.Clone(want)); !bytes.Equal(again, want) {
			t.Errorf("%s: uncropped twice %x", c.name, again)
		}

		for n := range len(sps) - 1 {
			f(bytes.Clone(sps[:n]))
		}
	}
}
