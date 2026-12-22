package archive

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"slices"
)

func stripUploadJPEG(src []byte) []byte {
	if !bytes.HasPrefix(src, []byte{0xff, 0xd8}) {
		return nil
	}
	out := make([]byte, 0, len(src))
	out = append(out, src[:2]...)
	var profile [][]byte
	var frame uploadJPEGFrame
	var scan, adobe, jfif, exif bool
	src = src[2:]
	for len(src) > 0 {
		if src[0] != 0xff {
			return nil
		}
		for len(src) > 1 && src[1] == 0xff {
			src = src[1:]
		}
		if len(src) < 2 {
			return nil
		}
		marker := src[1]
		if marker == 0xd9 {
			if !frame.complete() || !completeJPEGProfile(profile) {
				return nil
			}
			return append(out, 0xff, 0xd9)
		}
		if len(src) < 4 {
			return nil
		}
		size := int(binary.BigEndian.Uint16(src[2:4])) + 2
		if size < 4 || size > len(src) {
			return nil
		}
		segment, payload := src[:size], src[4:size]
		src = src[size:]
		switch marker {
		case 0xe0:
			if !bytes.HasPrefix(payload, []byte("JFIF\x00")) {
				continue
			}
			if jfif || scan || len(payload) < 14 || payload[7] > 2 || len(payload) != 14+3*int(payload[12])*int(payload[13]) {
				return nil
			}
			jfif = true
			out = append(out, 0xff, 0xe0, 0, 16)
			out = append(out, payload[:12]...)
			out = append(out, 0, 0)
			continue
		case 0xe1:
			if !bytes.HasPrefix(payload, []byte("Exif")) {
				continue
			}
			orientation := uploadOrientation(payload)
			if exif || scan || orientation == 0 {
				return nil
			}
			exif = true
			if orientation != 1 {
				out = append(out, 0xff, 0xe1, 0, 34)
				out = append(out, "Exif\x00\x00MM\x00*\x00\x00\x00\x08"...)
				out = append(out, 0, 1, 1, 0x12, 0, 3, 0, 0, 0, 1, 0, orientation, 0, 0, 0, 0, 0, 0)
			}
			continue
		case 0xe2:
			if !bytes.HasPrefix(payload, []byte("ICC_PROFILE\x00")) {
				continue
			}
			if len(payload) <= 14 || scan {
				return nil
			}
			part, total := int(payload[12]), int(payload[13])
			if profile == nil {
				profile = make([][]byte, total)
			}
			if total != len(profile) || part < 1 || part > total || profile[part-1] != nil {
				return nil
			}
			profile[part-1] = payload[14:]
		case 0xee:
			if !bytes.HasPrefix(payload, []byte("Adobe")) {
				continue
			}
			if adobe || scan || len(payload) != 12 || payload[11] > 2 {
				return nil
			}
			adobe = true
		case 0xc0, 0xc1, 0xc2:
			if !frame.readFrame(payload, marker == 0xc2) {
				return nil
			}
		case 0xdd:
			if len(payload) != 2 {
				return nil
			}
			frame.interval = int(binary.BigEndian.Uint16(payload))
		case 0xc4:
			if !frame.defineHuffman(payload) {
				return nil
			}
		case 0xdb:
			if !frame.defineQuantizers(payload) {
				return nil
			}
		case 0xda:
			n := frame.scanLength(payload, src)
			if n <= 0 {
				return nil
			}
			scan = true
			out = append(out, segment...)
			out = append(out, src[:n]...)
			src = src[n:]
			continue
		default:
			if marker == 0xfe || (marker >= 0xe0 && marker <= 0xef) {
				continue
			}
			return nil
		}
		out = append(out, segment...)
	}
	return nil
}

func uploadOrientation(payload []byte) byte {
	if len(payload) < 14 || string(payload[:6]) != "Exif\x00\x00" {
		return 0
	}
	tiff := payload[6:]
	var order binary.ByteOrder
	switch string(tiff[:4]) {
	case "II*\x00":
		order = binary.LittleEndian
	case "MM\x00*":
		order = binary.BigEndian
	default:
		return 0
	}
	offset := order.Uint32(tiff[4:])
	if offset < 8 || offset > uint32(len(tiff)-6) {
		return 0
	}
	dir := tiff[offset:]
	count := int(order.Uint16(dir))
	if len(dir) < 2+12*count+4 {
		return 0
	}
	var orientation byte
	for i := 0; i < count; i++ {
		entry := dir[2+12*i:]
		if order.Uint16(entry) != 0x0112 {
			continue
		}
		value := order.Uint16(entry[8:])
		if orientation != 0 || order.Uint16(entry[2:]) != 3 || order.Uint32(entry[4:]) != 1 || value > 8 {
			return 0
		}
		// A zero orientation denotes an undefined transform on some cameras.
		orientation = max(1, byte(value))
	}
	return max(orientation, 1)
}

func completeJPEGProfile(parts [][]byte) bool {
	if len(parts) == 0 {
		return true
	}
	for _, part := range parts {
		if len(part) == 0 {
			return false
		}
	}
	return validUploadICC(bytes.Join(parts, nil))
}

func validUploadICC(data []byte) bool {
	if len(data) < 132 || binary.BigEndian.Uint32(data) != uint32(len(data)) || string(data[36:40]) != "acsp" {
		return false
	}
	count := binary.BigEndian.Uint32(data[128:])
	if count > uint32((len(data)-132)/12) {
		return false
	}
	type tagRange struct{ start, end uint32 }
	tags := make([]tagRange, count)
	for i := range count {
		entry := data[132+i*12:]
		start, size := binary.BigEndian.Uint32(entry[4:]), binary.BigEndian.Uint32(entry[8:])
		if start%4 != 0 || start < 132+count*12 || start > uint32(len(data)) || size < 8 || size > uint32(len(data))-start {
			return false
		}
		tags[i] = tagRange{start, start + size}
	}
	slices.SortFunc(tags, func(a, b tagRange) int { return cmp.Compare(a.start, b.start) })
	// Compact ICC profiles may share overlapping tag data.
	covered := 132 + count*12
	padding := func(end uint32) bool {
		if end != (covered+3)&^3 {
			return false
		}
		for _, b := range data[covered:end] {
			if b != 0 {
				return false
			}
		}
		return true
	}
	for _, tag := range tags {
		if tag.start > covered && !padding(tag.start) {
			return false
		}
		covered = max(covered, tag.end)
	}
	return covered == uint32(len(data)) || padding(uint32(len(data)))
}
