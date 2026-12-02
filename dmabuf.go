package hwdec

// DMABufPlane is one plane of a DMABuf.
type DMABufPlane struct {
	FD            int
	Offset, Pitch int
}

// DMABuf is a picture in memory the kernel can share with another device or process.
type DMABuf struct {
	// Format is the DRM format code and Modifier the layout of the memory.
	Format   uint32
	Modifier uint64

	Width, Height int
	Planes        []DMABufPlane
}

// DMABufSurface is a surface whose memory can be shared.
type DMABufSurface interface {
	Surface
	// DMABuf waits for the picture and returns its memory, the same value each time. The descriptors stay valid while the decoder is open or any of its surfaces is held.
	DMABuf() (*DMABuf, error)
}

// NV12Surface is a surface whose picture the hardware can also convert to 8-bit NV12.
type NV12Surface interface {
	DMABufSurface
	// NV12 waits for the picture, converts it and returns the memory of the result, which follows the rules of DMABuf.
	NV12() (*DMABuf, error)
	// Scaled is like NV12 for the area x, y, w, h of the picture scaled to width by height.
	Scaled(x, y, w, h, width, height int) (*DMABuf, error)
}
