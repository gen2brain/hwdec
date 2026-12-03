//go:build darwin

#include "textflag.h"

TEXT output<>(SB),NOSPLIT|NOFRAME,$0-0
	SUB	$64, RSP
	STP	(R29, R30), 0(RSP)
	MOVD	RSP, R29
	STP	(R19, R20), 16(RSP)
	STP	(R21, R22), 32(RSP)
	MOVD	R0, R19
	MOVD	R1, R20
	MOVD	R4, R21
	MOVWU	R2, R2
	ORR	R3<<32, R2, R22

	MOVW	$0xFFFFFFFF, R0
	MOVW	R0, 48(RSP)
	MOVD	$1, R0
	ADD	$48, RSP, R1
	MOVD	ZR, R2
	BL	hd_pthread_sigmask(SB)

lock:
	LDAXRW	(R19), R9
	CBNZW	R9, lock
	MOVW	$1, R10
	STXRW	R10, (R19), R11
	CBNZW	R11, lock

	ADD	$16, R19, R8
	LDAR	(R8), R9
	MOVD	8(R19), R10
	SUB	R9, R10, R11
	CMP	$64, R11
	BHS	drop

	AND	$63, R10, R12
	LSL	$5, R12
	ADD	$32, R12
	ADD	R19, R12
	MOVD	R20, 0(R12)
	MOVD	R21, 8(R12)
	MOVD	R22, 16(R12)

	CBZ	R21, publish
	MOVD	R21, R0
	MOVD	·fnCFRetain(SB), R9
	BL	(R9)

publish:
	MOVD	8(R19), R10
	ADD	$1, R10
	ADD	$8, R19, R8
	STLR	R10, (R8)
	B	unlock

drop:
	MOVD	24(R19), R13
	ADD	$1, R13
	MOVD	R13, 24(R19)

unlock:
	STLRW	ZR, (R19)

	LDP	32(RSP), (R21, R22)
	LDP	16(RSP), (R19, R20)
	LDP	0(RSP), (R29, R30)
	ADD	$64, RSP
	RET

GLOBL ·fnoutput(SB), RODATA, $8
DATA ·fnoutput(SB)/8, $output<>(SB)
