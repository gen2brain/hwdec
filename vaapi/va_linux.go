//go:build amd64 || arm64

package vaapi

import (
	"fmt"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	entrypointVLD = 1

	profileH264Main                = 6
	profileH264High                = 7
	profileH264ConstrainedBaseline = 13

	profileHEVCMain   = 17
	profileHEVCMain10 = 18

	profileHEVCMain12     = 23
	profileHEVCMain422_10 = 24
	profileHEVCMain422_12 = 25
	profileHEVCMain444    = 26
	profileHEVCMain444_10 = 27
	profileHEVCMain444_12 = 28

	profileVP9Profile0 = 19
	profileVP9Profile1 = 20
	profileVP9Profile2 = 21
	profileVP9Profile3 = 22

	profileAV1Profile0 = 32
	profileAV1Profile1 = 33

	rtFormatYUV420   = 0x1
	rtFormatYUV422   = 0x2
	rtFormatYUV444   = 0x4
	rtFormatYUV42010 = 0x100
	rtFormatYUV42210 = 0x200
	rtFormatYUV44410 = 0x400
	rtFormatYUV42012 = 0x1000
	rtFormatYUV42212 = 0x2000
	rtFormatYUV44412 = 0x4000
	attribRTFormat   = 0

	surfaceAttribPixelFormat = 1
	surfaceAttribSettable    = 2
	genericInteger           = 1

	bufPicture   = 0
	bufIQMatrix  = 1
	bufSlice     = 4
	bufSliceData = 5
	bufPipeline  = 41

	entrypointVideoProc = 10
	colorStandardBT709  = 2
	profileNone         = -1

	invalidSurface = 0xffffffff
	statusDecoding = 23

	memTypeDRMPrime2 = 0x40000000
	exportReadOnly   = 0x1
	exportComposed   = 0x8

	fourccNV12 = 'N' | 'V'<<8 | '1'<<16 | '2'<<24
	fourccP010 = 'P' | '0'<<8 | '1'<<16 | '0'<<24
	fourccP012 = 'P' | '0'<<8 | '1'<<16 | '2'<<24
	fourccYUY2 = 'Y' | 'U'<<8 | 'Y'<<16 | '2'<<24
	fourccY210 = 'Y' | '2'<<8 | '1'<<16 | '0'<<24
	fourccY212 = 'Y' | '2'<<8 | '1'<<16 | '2'<<24
	fourccAYUV = 'A' | 'Y'<<8 | 'U'<<16 | 'V'<<24
	fourccXYUV = 'X' | 'Y'<<8 | 'U'<<16 | 'V'<<24
	fourccY410 = 'Y' | '4'<<8 | '1'<<16 | '0'<<24
	fourccY412 = 'Y' | '4'<<8 | '1'<<16 | '2'<<24
)

type vaPrimeObject struct {
	fd       int32
	size     uint32
	modifier uint64
}

type vaPrimeLayer struct {
	format uint32
	planes uint32
	object [4]uint32
	offset [4]uint32
	pitch  [4]uint32
}

type vaPrimeDescriptor struct {
	fourcc     uint32
	width      uint32
	height     uint32
	numObjects uint32
	objects    [4]vaPrimeObject
	numLayers  uint32
	layers     [4]vaPrimeLayer
}

type vaRectangle struct {
	x, y          int16
	width, height uint16
}

type vaPipeline struct {
	surface       uint32
	_             uint32
	region        uintptr
	inputStandard uint32
	_             uint32
	outputRegion  uintptr
	background    uint32
	outputStd     uint32
	_             [184]byte
}

type vaConfigAttrib struct {
	typ   uint32
	value uint32
}

type vaImageFormat struct {
	fourcc       uint32
	byteOrder    uint32
	bitsPerPixel uint32
	_            [9]uint32
}

type vaSurfaceAttrib struct {
	typ       int32
	flags     uint32
	valueType int32
	_         int32
	value     uint64
}

type vaImage struct {
	id       uint32
	format   vaImageFormat
	buf      uint32
	width    uint16
	height   uint16
	dataSize uint32
	planes   uint32
	pitches  [3]uint32
	offsets  [3]uint32
	_        [7]uint32
}

var (
	vaSetInfoCallback     func(dpy, fn, ctx uintptr) uintptr
	vaSetErrorCallback    func(dpy, fn, ctx uintptr) uintptr
	vaGetDisplayDRM       func(fd int32) uintptr
	vaInitialize          func(dpy uintptr, major, minor *int32) int32
	vaTerminate           func(dpy uintptr) int32
	vaMaxNumProfiles      func(dpy uintptr) int32
	vaQueryConfigProfiles func(dpy uintptr, list *int32, n *int32) int32
	vaMaxNumEntrypoints   func(dpy uintptr) int32
	vaQueryEntrypoints    func(dpy uintptr, profile int32, list *int32, n *int32) int32
	vaGetConfigAttributes func(dpy uintptr, profile, entrypoint int32, attribs *vaConfigAttrib, n int32) int32
	vaCreateConfig        func(dpy uintptr, profile, entrypoint int32, attribs *vaConfigAttrib, n int32, id *uint32) int32
	vaDestroyConfig       func(dpy uintptr, id uint32) int32
	vaQuerySurfaceAttribs func(dpy uintptr, config uint32, attribs *vaSurfaceAttrib, n *uint32) int32
	vaCreateSurfaces      func(dpy uintptr, format, width, height uint32, surfaces *uint32, n uint32, attribs *vaSurfaceAttrib, nattribs uint32) int32
	vaDestroySurfaces     func(dpy uintptr, surfaces *uint32, n int32) int32
	vaCreateContext       func(dpy uintptr, config uint32, width, height, flag int32, targets *uint32, n int32, id *uint32) int32
	vaDestroyContext      func(dpy uintptr, id uint32) int32
	vaCreateBuffer        func(dpy uintptr, context uint32, typ uint32, size, n uint32, data unsafe.Pointer, id *uint32) int32
	vaDestroyBuffer       func(dpy uintptr, id uint32) int32
	vaBeginPicture        func(dpy uintptr, context, target uint32) int32
	vaRenderPicture       func(dpy uintptr, context uint32, bufs *uint32, n int32) int32
	vaEndPicture          func(dpy uintptr, context uint32) int32
	vaSyncSurface         func(dpy uintptr, surface uint32) int32
	vaDeriveImage         func(dpy uintptr, surface uint32, image *vaImage) int32
	vaDestroyImage        func(dpy uintptr, id uint32) int32
	vaMapBuffer           func(dpy uintptr, id uint32, p *unsafe.Pointer) int32
	vaUnmapBuffer         func(dpy uintptr, id uint32) int32
	vaExportSurfaceHandle func(dpy uintptr, surface, memType, flags uint32, descriptor unsafe.Pointer) int32
	vaErrorStr            func(status int32) string
)

var load = sync.OnceValue(func() error {
	va, err := purego.Dlopen("libva.so.2", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return err
	}

	drm, err := purego.Dlopen("libva-drm.so.2", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return err
	}

	for _, f := range []struct {
		fn   any
		lib  uintptr
		name string
	}{
		{&vaGetDisplayDRM, drm, "vaGetDisplayDRM"},
		{&vaSetInfoCallback, va, "vaSetInfoCallback"},
		{&vaSetErrorCallback, va, "vaSetErrorCallback"},
		{&vaInitialize, va, "vaInitialize"},
		{&vaTerminate, va, "vaTerminate"},
		{&vaMaxNumProfiles, va, "vaMaxNumProfiles"},
		{&vaQueryConfigProfiles, va, "vaQueryConfigProfiles"},
		{&vaMaxNumEntrypoints, va, "vaMaxNumEntrypoints"},
		{&vaQueryEntrypoints, va, "vaQueryConfigEntrypoints"},
		{&vaGetConfigAttributes, va, "vaGetConfigAttributes"},
		{&vaCreateConfig, va, "vaCreateConfig"},
		{&vaDestroyConfig, va, "vaDestroyConfig"},
		{&vaQuerySurfaceAttribs, va, "vaQuerySurfaceAttributes"},
		{&vaCreateSurfaces, va, "vaCreateSurfaces"},
		{&vaDestroySurfaces, va, "vaDestroySurfaces"},
		{&vaCreateContext, va, "vaCreateContext"},
		{&vaDestroyContext, va, "vaDestroyContext"},
		{&vaCreateBuffer, va, "vaCreateBuffer"},
		{&vaDestroyBuffer, va, "vaDestroyBuffer"},
		{&vaBeginPicture, va, "vaBeginPicture"},
		{&vaRenderPicture, va, "vaRenderPicture"},
		{&vaEndPicture, va, "vaEndPicture"},
		{&vaSyncSurface, va, "vaSyncSurface"},
		{&vaDeriveImage, va, "vaDeriveImage"},
		{&vaDestroyImage, va, "vaDestroyImage"},
		{&vaMapBuffer, va, "vaMapBuffer"},
		{&vaUnmapBuffer, va, "vaUnmapBuffer"},
		{&vaExportSurfaceHandle, va, "vaExportSurfaceHandle"},
		{&vaErrorStr, va, "vaErrorStr"},
	} {
		p, err := purego.Dlsym(f.lib, f.name)
		if err != nil {
			return err
		}

		purego.RegisterFunc(f.fn, p)
	}

	return nil
})

type vaError struct {
	what   string
	status int32
}

func (e *vaError) Error() string { return fmt.Sprintf("%s: %s", e.what, vaErrorStr(e.status)) }

func check(what string, status int32) error {
	if status == 0 {
		return nil
	}

	return &vaError{what, status}
}
