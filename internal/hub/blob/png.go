package blob

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
)

var pngSignature = []byte{137, 'P', 'N', 'G', 13, 10, 26, 10}

func PNG(data []byte) ([]byte, Image, error) {
	var image Image
	if !bytes.HasPrefix(data, pngSignature) {
		return nil, image, ErrType
	}
	out := append([]byte(nil), pngSignature...)
	data = data[len(pngSignature):]
	be := binary.BigEndian
	seen := make(map[string]bool)
	var depth, color byte
	var palette, declared int
	var sequence uint32
	var area int64
	var previous string
	var idatEnded, frameData, defaultFrame bool
	for len(data) >= 12 {
		size := int64(be.Uint32(data))
		if size > int64(len(data)-12) {
			break
		}
		n := int(size)
		kind := string(data[4:8])
		p := data[8 : 8+n]
		chunk := data[:12+n]
		if crc32.ChecksumIEEE(data[4:8+n]) != be.Uint32(data[8+n:]) || !pngChunkName(kind) ||
			(!seen["IHDR"] && kind != "IHDR") {
			break
		}
		data = data[len(chunk):]
		if previous == "IDAT" && kind != "IDAT" {
			idatEnded = true
		}
		previous = kind
		switch kind {
		case "IHDR":
			if seen[kind] || n != 13 || p[10] != 0 || p[11] != 0 || p[12] > 1 {
				return nil, image, ErrType
			}
			depth, color = p[8], p[9]
			if !pngDepth(depth, color) {
				return nil, image, ErrType
			}
			if err := image.canvas(int(be.Uint32(p)), int(be.Uint32(p[4:]))); err != nil {
				return nil, image, err
			}
		case "PLTE":
			if seen[kind] || seen["IDAT"] || seen["tRNS"] || seen["bKGD"] ||
				n == 0 || n > 768 || n%3 != 0 || color == 0 || color == 4 ||
				color == 3 && n/3 > 1<<depth {
				return nil, image, ErrType
			}
			palette = n / 3
		case "IDAT":
			if idatEnded || color == 3 && palette == 0 {
				return nil, image, ErrType
			}
			if defaultFrame {
				frameData = frameData || n != 0
			}
		case "IEND":
			if n != 0 || !seen["IDAT"] || declared > 0 && (image.Frames != declared || !frameData) {
				return nil, image, ErrType
			}
			if declared == 0 {
				image.Frames = 1
			}
			return append(out, chunk...), image, nil
		case "acTL":
			if seen[kind] || seen["IDAT"] || n != 8 {
				return nil, image, ErrType
			}
			declared = int(be.Uint32(p))
			if declared > 500 {
				return nil, image, ErrSize
			}
			if declared == 0 {
				return nil, image, ErrType
			}
		case "fcTL":
			if declared == 0 || n != 26 || be.Uint32(p) != sequence ||
				(image.Frames > 0 && !frameData) || p[24] > 2 || p[25] > 1 {
				return nil, image, ErrType
			}
			w, h := int(be.Uint32(p[4:])), int(be.Uint32(p[8:]))
			x, y := int(be.Uint32(p[12:])), int(be.Uint32(p[16:]))
			defaultFrame = !seen["IDAT"]
			if defaultFrame && (x != 0 || y != 0 || w != image.Width || h != image.Height) {
				return nil, image, ErrType
			}
			if err := image.frame(x, y, w, h, &area); err != nil {
				return nil, image, err
			}
			sequence++
			frameData = false
		case "fdAT":
			if !seen["IDAT"] || !seen["fcTL"] || defaultFrame || n < 4 || be.Uint32(p) != sequence {
				return nil, image, ErrType
			}
			sequence++
			frameData = frameData || n > 4
		case "tRNS", "gAMA", "cHRM", "sRGB", "iCCP", "sBIT", "bKGD", "pHYs":
			if seen[kind] || seen["IDAT"] || !pngMetadata(kind, p, color, depth, palette, seen) {
				return nil, image, ErrType
			}
		default:
			continue
		}
		seen[kind] = true
		out = append(out, chunk...)
	}
	return nil, image, ErrType
}

func pngChunkName(s string) bool {
	for _, c := range s {
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') {
			return false
		}
	}
	return s[2] >= 'A' && s[2] <= 'Z'
}

func pngDepth(depth, color byte) bool {
	switch color {
	case 0:
		return depth == 1 || depth == 2 || depth == 4 || depth == 8 || depth == 16
	case 3:
		return depth == 1 || depth == 2 || depth == 4 || depth == 8
	case 2, 4, 6:
		return depth == 8 || depth == 16
	default:
		return false
	}
}

func pngMetadata(kind string, p []byte, color, depth byte, palette int, seen map[string]bool) bool {
	n := len(p)
	switch kind {
	case "tRNS":
		switch color {
		case 0:
			return n == 2
		case 2:
			return n == 6
		case 3:
			return n > 0 && n <= palette
		}
	case "gAMA":
		return palette == 0 && n == 4 && binary.BigEndian.Uint32(p) != 0
	case "cHRM":
		return palette == 0 && n == 32
	case "sRGB":
		return palette == 0 && !seen["iCCP"] && n == 1 && p[0] <= 3
	case "iCCP":
		i := bytes.IndexByte(p, 0)
		return palette == 0 && !seen["sRGB"] && i >= 1 && i <= 79 && n > i+2 && p[i+1] == 0
	case "sBIT":
		channels := map[byte]int{0: 1, 2: 3, 3: 3, 4: 2, 6: 4}
		if color == 3 {
			depth = 8
		}
		return palette == 0 && n == channels[color] && !bytes.ContainsFunc(p, func(r rune) bool { return r == 0 || r > rune(depth) })
	case "bKGD":
		switch color {
		case 0, 4:
			return n == 2
		case 2, 6:
			return n == 6
		case 3:
			return n == 1 && int(p[0]) < palette
		}
	case "pHYs":
		return n == 9 && p[8] <= 1
	}
	return false
}
