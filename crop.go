package hwdec

type rbspReader struct {
	b   []byte
	pos int
	ok  bool
}

func (r *rbspReader) bit() uint32 {
	if r.pos >= 8*len(r.b) {
		r.ok = false

		return 0
	}

	v := uint32(r.b[r.pos>>3]>>(7-r.pos&7)) & 1
	r.pos++

	return v
}

func (r *rbspReader) bits(n int) uint32 {
	var v uint32
	for range n {
		v = v<<1 | r.bit()
	}

	return v
}

func (r *rbspReader) ue() uint32 {
	n := 0
	for r.bit() == 0 {
		if n++; n > 31 || !r.ok {
			r.ok = false

			return 0
		}
	}

	return 1<<n - 1 + r.bits(n)
}

func (r *rbspReader) se() int32 {
	v := r.ue()
	if v&1 != 0 {
		return int32(v>>1) + 1
	}

	return -int32(v >> 1)
}

func unescape(b []byte) []byte {
	out := make([]byte, 0, len(b))
	zeros := 0

	for _, c := range b {
		if zeros >= 2 && c == 3 {
			zeros = 0

			continue
		}

		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}

		out = append(out, c)
	}

	return out
}

func escape(b []byte) []byte {
	out := make([]byte, 0, len(b)+len(b)/64+1)
	zeros := 0

	for _, c := range b {
		if zeros >= 2 && c <= 3 {
			out = append(out, 3)
			zeros = 0
		}

		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}

		out = append(out, c)
	}

	return out
}

func uncrop(nal []byte, header int, find func(r *rbspReader) int) []byte {
	if len(nal) <= header {
		return nal
	}

	rbsp := unescape(nal[header:])
	r := &rbspReader{b: rbsp, ok: true}

	flag := find(r)
	if !r.ok || flag < 0 {
		return nal
	}

	r.ue()
	r.ue()
	r.ue()
	r.ue()

	stop := 8*len(rbsp) - 1
	for stop >= 0 && rbsp[stop>>3]>>(7-stop&7)&1 == 0 {
		stop--
	}

	if !r.ok || stop < r.pos {
		return nal
	}

	var (
		out  []byte
		acc  byte
		used int
	)

	put := func(v uint32) {
		acc = acc<<1 | byte(v)
		if used++; used == 8 {
			out = append(out, acc)
			acc, used = 0, 0
		}
	}

	src := &rbspReader{b: rbsp, ok: true}
	for range flag {
		put(src.bit())
	}

	put(0)

	src.pos = r.pos
	for src.pos < stop {
		put(src.bit())
	}

	put(1)

	for used != 0 {
		put(0)
	}

	return append(nal[:header:header], escape(out)...)
}

func uncropH264(sps []byte) []byte {
	return uncrop(sps, 1, func(r *rbspReader) int {
		profile := r.bits(8)
		r.bits(16)
		r.ue()

		switch profile {
		case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
			chroma := r.ue()
			if chroma == 3 {
				r.bit()
			}

			r.ue()
			r.ue()
			r.bit()

			if r.bit() == 1 {
				lists := 8
				if chroma == 3 {
					lists = 12
				}

				for i := range lists {
					if r.bit() == 0 {
						continue
					}

					size := 16
					if i >= 6 {
						size = 64
					}

					last, next := int32(8), int32(8)
					for range size {
						if next != 0 {
							next = (last + r.se() + 256) % 256
						}

						if next != 0 {
							last = next
						}
					}
				}
			}
		}

		r.ue()

		switch r.ue() {
		case 0:
			r.ue()
		case 1:
			r.bit()
			r.se()
			r.se()

			n := r.ue()
			if n > 255 {
				r.ok = false

				return -1
			}

			for range n {
				r.se()
			}
		}

		r.ue()
		r.bit()
		r.ue()
		r.ue()

		if r.bit() == 0 {
			r.bit()
		}

		r.bit()

		if r.bit() == 0 {
			return -1
		}

		return r.pos - 1
	})
}

func uncropHEVC(sps []byte) []byte {
	return uncrop(sps, 2, func(r *rbspReader) int {
		r.bits(4)
		sub := int(r.bits(3))
		r.bit()

		r.bits(32)
		r.bits(32)
		r.bits(32)

		var profile, level [8]bool
		for i := range sub {
			profile[i], level[i] = r.bit() == 1, r.bit() == 1
		}

		if sub > 0 {
			r.bits(2 * (8 - sub))
		}

		for i := range sub {
			if profile[i] {
				r.bits(32)
				r.bits(32)
				r.bits(24)
			}

			if level[i] {
				r.bits(8)
			}
		}

		r.ue()

		if r.ue() == 3 {
			r.bit()
		}

		r.ue()
		r.ue()

		if r.bit() == 0 {
			return -1
		}

		return r.pos - 1
	})
}
