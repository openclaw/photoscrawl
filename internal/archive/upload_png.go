package archive

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"hash/crc32"
	"io"
	"slices"
)

func stripUploadPNG(src []byte) []byte {
	const signature = "\x89PNG\r\n\x1a\n"
	if !bytes.HasPrefix(src, []byte(signature)) {
		return nil
	}
	out := make([]byte, 0, len(src))
	out = append(out, signature...)
	src = src[len(signature):]
	var idat []byte
	var depth, colour byte
	var paletteSize uint32
	var srgbStart int
	var endedData bool
	seen := make(map[string]bool)
	for len(src) >= 12 {
		size := binary.BigEndian.Uint32(src)
		if size > uint32(len(src)-12) {
			return nil
		}
		chunk := src[:12+size]
		src = src[len(chunk):]
		name := string(chunk[4:8])
		data := chunk[8 : 8+size]
		if crc32.ChecksumIEEE(chunk[4:8+size]) != binary.BigEndian.Uint32(chunk[8+size:]) || !validPNGName(name) {
			return nil
		}
		if (!seen["IHDR"] && name != "IHDR") || (seen[name] && name != "IDAT") {
			return nil
		}
		if seen["IDAT"] && name != "IDAT" {
			endedData = true
		}
		switch name {
		case "IHDR":
			if size != 13 {
				return nil
			}
			depth, colour = data[8], data[9]
		case "PLTE":
			if seen["IDAT"] || seen["tRNS"] || colour == 0 || colour == 4 || size == 0 || size%3 != 0 || size > 768 {
				return nil
			}
			paletteSize = size / 3
		case "tRNS":
			if seen["IDAT"] || size == 0 || (colour == 3 && size > paletteSize) {
				return nil
			}
		case "IDAT":
			if endedData {
				return nil
			}
			idat = append(idat, data...)
		case "IEND":
			if len(src) != 0 || size != 0 || !validUploadIDAT(idat) {
				return nil
			}
			return append(out, chunk...)
		case "iCCP":
			if seen["PLTE"] || seen["IDAT"] {
				return nil
			}
			profile := pngUploadProfile(data)
			if profile == nil {
				return nil
			}
			if seen["sRGB"] {
				out = slices.Delete(out, srgbStart, srgbStart+13)
			}
			out = binary.BigEndian.AppendUint32(out, uint32(len(profile)+5))
			start := len(out)
			out = append(out, "iCCPICC\x00\x00"...)
			out = append(out, profile...)
			out = binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(out[start:]))
			seen[name] = true
			continue
		case "cHRM", "gAMA", "sBIT", "sRGB", "cICP", "mDCV", "cLLI":
			if seen["PLTE"] || seen["IDAT"] || !validPNGColour(name, data, depth, colour) {
				return nil
			}
			if name == "sRGB" {
				srgbStart = len(out)
				if seen["iCCP"] {
					seen[name] = true
					continue
				}
			}
		default:
			if name[0] < 'a' {
				return nil
			}
			continue
		}
		seen[name] = true
		out = append(out, chunk...)
	}
	return nil
}

func validPNGName(name string) bool {
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return name[2] <= 'Z'
}

func validPNGColour(name string, data []byte, depth, colour byte) bool {
	switch name {
	case "gAMA":
		return len(data) == 4 && binary.BigEndian.Uint32(data) > 0
	case "cHRM":
		return len(data) == 32
	case "sRGB":
		return len(data) == 1 && data[0] <= 3
	case "cICP":
		return len(data) == 4 && data[2] == 0 && data[3] <= 1
	case "mDCV":
		return len(data) == 24
	case "cLLI":
		return len(data) == 8
	case "sBIT":
		channels := map[byte]int{0: 1, 2: 3, 3: 3, 4: 2, 6: 4}
		if colour == 3 {
			depth = 8
		}
		if len(data) == 0 || len(data) != channels[colour] {
			return false
		}
		for _, bits := range data {
			if bits == 0 || bits > depth {
				return false
			}
		}
		return true
	}
	return false
}

func pngUploadProfile(data []byte) []byte {
	end := bytes.IndexByte(data, 0)
	if end < 1 || end > 79 || end+2 >= len(data) || data[end+1] != 0 {
		return nil
	}
	compressed := data[end+2:]
	r := bytes.NewReader(compressed)
	z, err := zlib.NewReader(r)
	if err != nil {
		return nil
	}
	defer z.Close()
	profile, err := io.ReadAll(io.LimitReader(z, uploadPlanMaxImageBytes+1))
	if err != nil || len(profile) > uploadPlanMaxImageBytes || r.Len() != 0 || !validUploadICC(profile) {
		return nil
	}
	return compressed
}

func validUploadIDAT(compressed []byte) bool {
	r := bytes.NewReader(compressed)
	z, err := zlib.NewReader(r)
	if err != nil {
		return false
	}
	defer z.Close()
	const limit = 160 << 20
	n, err := io.Copy(io.Discard, io.LimitReader(z, limit+1))
	return err == nil && n <= limit && r.Len() == 0
}
