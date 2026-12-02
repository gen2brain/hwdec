//go:build !linux || !(amd64 || arm64)

package vaapi

import "github.com/gen2brain/hwdec"

func open(hwdec.Config) (hwdec.SliceDecoder, error) { return nil, hwdec.ErrUnsupported }
