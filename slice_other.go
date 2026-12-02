//go:build !darwin && !windows

package hwdec

func newSliceDecoder(Config) (SliceDecoder, error) { return nil, ErrUnsupported }
