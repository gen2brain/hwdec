//go:build !linux || !(amd64 || arm64 || riscv64 || loong64 || ppc64le)

package hwdec

func newFrameDecoder(Config) (FrameDecoder, error) { return nil, ErrUnsupported }
