//go:build darwin

package hwdec

import (
	"runtime"
	"unsafe"
)

//go:linkname syscall6 syscall.syscall6
func syscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2, err uintptr)

//go:linkname syscall9 syscall.syscall9
func syscall9(fn, a1, a2, a3, a4, a5, a6, a7, a8, a9 uintptr) (r1, r2, err uintptr)

//go:nosplit
func call(fn uintptr, args ...uintptr) uintptr {
	var a [9]uintptr
	for i, v := range args {
		a[i] = v
	}

	var r uintptr
	if len(args) <= 6 {
		r, _, _ = syscall6(fn, a[0], a[1], a[2], a[3], a[4], a[5])
	} else {
		r, _, _ = syscall9(fn, a[0], a[1], a[2], a[3], a[4], a[5], a[6], a[7], a[8])
	}

	return r
}

const (
	sigBlock   = 1
	sigSetmask = 3
)

func blocked(f func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	all, old := uint32(0xFFFFFFFF), uint32(0)
	call(fnpthread_sigmask, sigBlock, uintptr(unsafe.Pointer(&all)), uintptr(unsafe.Pointer(&old)))

	defer func() { call(fnpthread_sigmask, sigSetmask, uintptr(unsafe.Pointer(&old)), 0) }()

	f()
}

func cstring(s string) *byte {
	b := append([]byte(s), 0)

	return &b[0]
}

func dlopen(path string) uintptr {
	p := cstring(path)
	r := call(fndlopen, uintptr(unsafe.Pointer(p)), 1)
	runtime.KeepAlive(p)

	return r
}

func dlsym(lib uintptr, name string) uintptr {
	p := cstring(name)
	r := call(fndlsym, lib, uintptr(unsafe.Pointer(p)))
	runtime.KeepAlive(p)

	return r
}

func pointer(p uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&p))
}
