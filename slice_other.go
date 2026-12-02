//go:build !darwin

package hwdec

func newSliceDecoder(Config) (SliceDecoder, error) { return nil, ErrUnsupported }
