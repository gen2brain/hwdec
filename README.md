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

### Supported

- V4L2 stateful decoders on 64-bit Linux: H.264, HEVC, VP8 and VP9, tested on the SpacemiT K1
- VideoToolbox on macOS: H.264 and HEVC (Main and Main 10) with `NewSliceDecoder`

### License

MIT, see [LICENSE](LICENSE).
