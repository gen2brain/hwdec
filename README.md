## hwdec
[![Status](https://github.com/gen2brain/hwdec/actions/workflows/test.yml/badge.svg)](https://github.com/gen2brain/hwdec/actions)
[![Go Reference](https://pkg.go.dev/badge/github.com/gen2brain/hwdec.svg)](https://pkg.go.dev/github.com/gen2brain/hwdec)

Hardware video decoding in pure Go.

### Usage

```go
d, err := hwdec.NewFrameDecoder(hwdec.Config{Codec: hwdec.H264, Width: 1920, Height: 1088})
if errors.Is(err, hwdec.ErrUnsupported) {
	// decode in software
}
defer d.Close()

err = d.Send(unit, pts)

s, pts, err := d.Receive()
err = s.Map(&img)
s.Release()
```

`Send` and `Receive` return `ErrAgain` when the other one has to be called first. After `Flush`, `Receive` returns the remaining pictures and then `io.EOF`.

`NewSliceDecoder` decodes pictures parsed by the caller, who keeps the references and the output order. The decoders in
[h264](https://github.com/gen2brain/h264), [h265](https://github.com/gen2brain/h265), [vpx](https://github.com/gen2brain/vpx)
and [gav1d](https://github.com/gen2brain/gav1d) use it through their `Accel` field.

### Supported

- V4L2 stateful decoders on 64-bit Linux: H.264, HEVC, VP8 and VP9, tested on the SpacemiT K1
- V4L2 stateless decoders on 64-bit Linux: HEVC (Main and Main 10) with `NewSliceDecoder`, tested on the Raspberry Pi 5
- VideoToolbox on macOS: H.264 and HEVC (Main and Main 10) with `NewSliceDecoder`
- Direct3D 11 on Windows: H.264, HEVC (Main and Main 10), VP9 (profiles 0 and 2) and AV1 (profile 0) with `NewSliceDecoder`
- VA-API on Linux, in the separate module `github.com/gen2brain/hwdec/vaapi`: H.264, HEVC up to 4:4:4 and 12 bits,
  VP9 up to 4:4:4 and 12 bits, and AV1, through libva without cgo

### License

MIT, see [LICENSE](LICENSE).
