//go:build !darwin && !windows && !(linux && (amd64 || arm64 || riscv64 || loong64 || ppc64le))

package hwdec

func newSliceDecoder(Config) (SliceDecoder, error) { return nil, ErrUnsupported }
