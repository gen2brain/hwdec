// Package vaapi decodes video with VA-API on Linux, through the system's libva.
package vaapi

import "github.com/gen2brain/hwdec"

// New opens a decoder for c, hwdec.ErrUnsupported without hardware for it.
func New(c hwdec.Config) (hwdec.SliceDecoder, error) { return open(c) }
