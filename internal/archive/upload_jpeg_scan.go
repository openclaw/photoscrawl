package archive

import "encoding/binary"

// image/jpeg tolerates unused bytes before markers. Count the encoded blocks
// independently so that those bytes can never be forwarded as scan data.
type uploadJPEGFrame struct {
	width, height, maxH, maxV, interval int
	progressive                         bool
	components                          map[byte]*uploadJPEGComponent
	tables                              [2][4]uploadHuffman
	quantizers                          [4]bool
}

type uploadJPEGComponent struct {
	h, v       int
	quantizer  byte
	successive [64]byte
	nonzero    []uint64
}

func (f *uploadJPEGFrame) readFrame(header []byte, progressive bool) bool {
	if f.components != nil || len(header) < 6 || header[0] != 8 || len(header) != 6+3*int(header[5]) || (header[5] != 1 && header[5] != 3 && header[5] != 4) {
		return false
	}
	f.height = int(binary.BigEndian.Uint16(header[1:]))
	f.width = int(binary.BigEndian.Uint16(header[3:]))
	if f.height == 0 || f.width == 0 || f.width > 16777216/f.height {
		return false
	}
	f.progressive = progressive
	f.components = make(map[byte]*uploadJPEGComponent)
	for p := 6; p < len(header); p += 3 {
		id, sampling := header[p], header[p+1]
		h, v := int(sampling>>4), int(sampling&15)
		if f.components[id] != nil || h < 1 || h > 4 || v < 1 || v > 4 || header[p+2] > 3 {
			return false
		}
		f.maxH, f.maxV = max(f.maxH, h), max(f.maxV, v)
		f.components[id] = &uploadJPEGComponent{h: h, v: v, quantizer: header[p+2]}
	}
	return true
}

func (f *uploadJPEGFrame) defineQuantizers(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	for len(data) > 0 {
		table, precision := data[0]&15, data[0]>>4
		if table > 3 || precision > 1 {
			return false
		}
		width := 1 + int(precision)
		if len(data) < 1+64*width {
			return false
		}
		data = data[1:]
		for range 64 {
			if data[0] == 0 && (width == 1 || data[1] == 0) {
				return false
			}
			data = data[width:]
		}
		f.quantizers[table] = true
	}
	return true
}

func (f *uploadJPEGFrame) complete() bool {
	if len(f.components) == 0 {
		return false
	}
	for _, c := range f.components {
		if c.successive[0] == 0 {
			return false
		}
	}
	return true
}

type uploadHuffman struct {
	counts, symbols []byte
}

func (f *uploadJPEGFrame) defineHuffman(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	for len(data) > 0 {
		if len(data) < 17 || data[0]>>4 > 1 || data[0]&15 > 3 {
			return false
		}
		counts := data[1:17]
		total, free := 0, 1
		for _, n := range counts {
			total += int(n)
			free = free*2 - int(n)
			if free <= 0 {
				return false
			}
		}
		if total == 0 || total > 256 || total > len(data)-17 {
			return false
		}
		f.tables[data[0]>>4][data[0]&15] = uploadHuffman{counts, data[17 : 17+total]}
		data = data[17+total:]
	}
	return true
}

type jpegScanBits struct {
	data    []byte
	current byte
	left    int
	bad     bool
}

func (b *jpegScanBits) read(n int) int {
	value := 0
	for n > 0 {
		if b.left == 0 {
			if len(b.data) == 0 || (b.data[0] == 0xff && (len(b.data) < 2 || b.data[1] != 0)) {
				b.bad = true
				return 0
			}
			b.current, b.data = b.data[0], b.data[1:]
			if b.current == 0xff {
				b.data = b.data[1:]
			}
			b.left = 8
		}
		k := min(n, b.left)
		value = value<<k | int(b.current>>(8-k))
		b.current <<= k
		b.left -= k
		n -= k
	}
	return value
}

func (b *jpegScanBits) symbol(table uploadHuffman) byte {
	index, code := 0, 0
	for _, count := range table.counts {
		code = code*2 + b.read(1)
		if code < int(count) {
			return table.symbols[index+code]
		}
		code -= int(count)
		index += int(count)
	}
	b.bad = true
	return 0
}

func (b *jpegScanBits) aligned() bool {
	return !b.bad && b.current == 0xff<<(8-b.left)
}

type uploadJPEGScan struct {
	jpegScanBits
	first, last int
	refine      bool
	endRun      int
}

func (s *uploadJPEGScan) block(dc, ac uploadHuffman, mask *uint64) bool {
	if s.first == 0 {
		if s.refine {
			s.read(1)
		} else {
			n := s.symbol(dc)
			if n > 11 {
				return false
			}
			s.read(int(n))
		}
	}
	for k := max(1, s.first); k <= s.last; {
		if s.endRun > 0 {
			s.endRun--
			if s.refine {
				for ; k <= s.last; k++ {
					if *mask&(1<<k) != 0 {
						s.read(1)
					}
				}
			}
			break
		}
		symbol := s.symbol(ac)
		zeros, size := int(symbol>>4), int(symbol&15)
		if size == 0 && zeros < 15 {
			if s.first == 0 && zeros != 0 {
				return false
			}
			s.endRun = (1 << zeros) + s.read(zeros)
			continue
		}
		if size > 10 || (s.refine && size > 1) {
			return false
		}
		s.read(size)
		for {
			if k > s.last {
				return false
			}
			bit := uint64(1) << k
			k++
			if s.refine && *mask&bit != 0 {
				s.read(1)
				continue
			}
			if zeros == 0 {
				if size != 0 {
					*mask |= bit
				}
				break
			}
			zeros--
		}
	}
	return !s.bad
}

func (f *uploadJPEGFrame) scanLength(header, data []byte) int {
	if len(header) < 6 || header[0] == 0 || header[0] > 4 || len(header) != 4+2*int(header[0]) {
		return -1
	}
	end := header[len(header)-3:]
	first, last, high, low := int(end[0]), int(end[1]), end[2]>>4, end[2]&15
	if f.progressive {
		if first > last || last > 63 || (first == 0 && last != 0) || (first != 0 && header[0] != 1) || low > 13 || (high != 0 && high != low+1) {
			return -1
		}
	} else if first != 0 || last != 63 || end[2] != 0 {
		return -1
	}
	type component struct {
		blocks int
		dc, ac uploadHuffman
		state  *uploadJPEGComponent
	}
	var components [4]component
	mcus := 0
	for i := range int(header[0]) {
		c, tables := f.components[header[1+i*2]], header[2+i*2]
		if c == nil || !f.quantizers[c.quantizer] || tables>>4 > 3 || tables&15 > 3 || (first != 0 && c.successive[0] == 0) {
			return -1
		}
		for k := first; k <= last; k++ {
			if high == 0 && c.successive[k] != 0 || high != 0 && c.successive[k] != high+1 {
				return -1
			}
			c.successive[k] = low + 1
		}
		h, v, blocks := 1, 1, c.h*c.v
		if header[0] == 1 {
			h, v, blocks = c.h, c.v, 1
		}
		mcus = ((f.width*h + 8*f.maxH - 1) / (8 * f.maxH)) * ((f.height*v + 8*f.maxV - 1) / (8 * f.maxV))
		if first != 0 && c.nonzero == nil {
			c.nonzero = make([]uint64, mcus)
		}
		components[i] = component{blocks, f.tables[0][tables>>4], f.tables[1][tables&15], c}
	}
	s := uploadJPEGScan{jpegScanBits: jpegScanBits{data: data}, first: first, last: last, refine: high != 0}
	for i := range mcus {
		if i > 0 && f.interval > 0 && i%f.interval == 0 {
			if !s.aligned() || s.endRun != 0 {
				return -1
			}
			for len(s.data) > 1 && s.data[0] == 0xff && s.data[1] == 0xff {
				s.data = s.data[1:]
			}
			if len(s.data) < 2 || s.data[0] != 0xff || s.data[1] != 0xd0+byte((i/f.interval-1)%8) {
				return -1
			}
			s.data, s.left = s.data[2:], 0
		}
		for _, c := range components[:header[0]] {
			var discard uint64
			mask := &discard
			if first != 0 {
				mask = &c.state.nonzero[i]
			}
			for range c.blocks {
				if !s.block(c.dc, c.ac, mask) {
					return -1
				}
			}
		}
	}
	if !s.aligned() || s.endRun != 0 {
		return -1
	}
	return len(data) - len(s.data)
}
