package blob

import (
	"bytes"
	"encoding/binary"
)

func JPEG(data []byte) ([]byte, Image, error) {
	var image Image
	if !bytes.HasPrefix(data, []byte{0xff, 0xd8}) {
		return nil, image, ErrType
	}
	out := []byte{0xff, 0xd8}
	var orientation byte
	var iccCount int
	icc := make(map[byte]bool)
	var components []byte
	var progressive, scanned bool
	for pos := 2; pos < len(data); {
		start := pos
		marker, next := jpegMarker(data, pos)
		if marker == 0 {
			break
		}
		pos = next
		if marker == 0xd9 {
			if !scanned || len(icc) != iccCount {
				break
			}
			if orientation >= 2 && orientation <= 8 {
				exif := []byte{'E', 'x', 'i', 'f', 0, 0, 'M', 'M', 0, 42, 0, 0, 0, 8,
					0, 1, 1, 18, 0, 3, 0, 0, 0, 1, 0, orientation, 0, 0, 0, 0, 0, 0}
				withOrientation := append([]byte{0xff, 0xd8, 0xff, 0xe1, 0, 34}, exif...)
				out = append(withOrientation, out[2:]...)
			}
			image.Frames = 1
			return append(out, data[start:pos]...), image, nil
		}
		if len(data)-pos < 2 {
			break
		}
		size := int(binary.BigEndian.Uint16(data[pos:]))
		if size < 2 || size > len(data)-pos {
			break
		}
		p := data[pos+2 : pos+size]
		pos += size
		switch marker {
		case 0xe0:
			if !bytes.HasPrefix(p, []byte("JFIF\x00")) && !bytes.HasPrefix(p, []byte("JFXX\x00")) {
				continue
			}
			if !jpegAPP0(p) {
				return nil, image, ErrType
			}
		case 0xe1:
			if orientation == 0 {
				orientation = jpegOrientation(p)
			}
			continue
		case 0xe2:
			if !bytes.HasPrefix(p, []byte("ICC_PROFILE\x00")) {
				continue
			}
			if len(p) < 14 || p[12] == 0 || p[12] > p[13] ||
				iccCount != 0 && iccCount != int(p[13]) || icc[p[12]] {
				return nil, image, ErrType
			}
			icc[p[12]], iccCount = true, int(p[13])
		case 0xee:
			if !bytes.HasPrefix(p, []byte("Adobe")) {
				continue
			}
			if len(p) != 12 || p[11] > 2 {
				return nil, image, ErrType
			}
		case 0xdb, 0xc4:
			if !jpegTables(marker, p) {
				return nil, image, ErrType
			}
		case 0xdd:
			if len(p) != 2 {
				return nil, image, ErrType
			}
		case 0xc0, 0xc1, 0xc2:
			if components != nil || len(p) < 6 ||
				(p[0] != 8 && (marker == 0xc0 || p[0] != 12)) {
				return nil, image, ErrType
			}
			n := int(p[5])
			if (n != 1 && n != 3 && n != 4) || len(p) != 6+3*n {
				return nil, image, ErrType
			}
			if err := image.canvas(int(binary.BigEndian.Uint16(p[3:])), int(binary.BigEndian.Uint16(p[1:]))); err != nil {
				return nil, image, err
			}
			for j := 6; j < len(p); j += 3 {
				if bytes.Contains(components, p[j:j+1]) || p[j+1]>>4 == 0 || p[j+1]>>4 > 4 ||
					p[j+1]&15 == 0 || p[j+1]&15 > 4 || p[j+2] > 3 {
					return nil, image, ErrType
				}
				components = append(components, p[j])
			}
			progressive = marker == 0xc2
		case 0xda:
			if len(p) < 6 || p[0] == 0 || int(p[0]) > len(components) || len(p) != 4+2*int(p[0]) {
				return nil, image, ErrType
			}
			var ids [256]bool
			for j := 1; j < len(p)-3; j += 2 {
				if ids[p[j]] || !bytes.Contains(components, p[j:j+1]) || p[j+1]>>4 > 3 || p[j+1]&15 > 3 {
					return nil, image, ErrType
				}
				ids[p[j]] = true
			}
			if !progressive && (p[len(p)-3] != 0 || p[len(p)-2] != 63 || p[len(p)-1] != 0) {
				return nil, image, ErrType
			}
			end := jpegScanEnd(data, pos)
			if end <= pos {
				return nil, image, ErrType
			}
			pos, scanned = end, true
		default:
			if marker >= 0xe0 && marker <= 0xef || marker == 0xfe {
				continue
			}
			return nil, image, ErrType
		}
		out = append(out, data[start:pos]...)
	}
	return nil, image, ErrType
}

func jpegMarker(data []byte, pos int) (byte, int) {
	if data[pos] != 0xff {
		return 0, pos
	}
	for pos < len(data) && data[pos] == 0xff {
		pos++
	}
	if pos == len(data) {
		return 0, pos
	}
	return data[pos], pos + 1
}

func jpegScanEnd(data []byte, pos int) int {
	for pos < len(data) {
		n := bytes.IndexByte(data[pos:], 0xff)
		if n < 0 {
			return -1
		}
		pos += n
		marker, next := jpegMarker(data, pos)
		if marker != 0 && (marker < 0xd0 || marker > 0xd7) {
			return pos
		}
		pos = next
	}
	return -1
}

func jpegTables(marker byte, p []byte) bool {
	if len(p) == 0 {
		return false
	}
	for len(p) > 0 {
		class := p[0] >> 4
		if class > 1 || p[0]&15 > 3 {
			return false
		}
		size := 1 + 64*(1+int(class))
		if marker == 0xc4 {
			if len(p) < 17 {
				return false
			}
			size = 17
			codes := 1
			for _, count := range p[1:17] {
				codes = 2*codes - int(count)
				if codes < 0 {
					return false
				}
				size += int(count)
			}
			if size == 17 || size > 273 {
				return false
			}
		}
		if size > len(p) {
			return false
		}
		p = p[size:]
	}
	return true
}

func jpegOrientation(p []byte) byte {
	if len(p) < 14 || string(p[:6]) != "Exif\x00\x00" {
		return 0
	}
	p = p[6:]
	var order binary.ByteOrder
	switch string(p[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 0
	}
	offset := int64(order.Uint32(p[4:]))
	if order.Uint16(p[2:]) != 42 || offset < 8 || offset > int64(len(p)-2) {
		return 0
	}
	n := int(order.Uint16(p[offset:]))
	p = p[offset+2:]
	if n > len(p)/12 {
		return 0
	}
	for j := 0; j < n; j++ {
		entry := p[j*12:]
		if order.Uint16(entry) == 0x112 && order.Uint16(entry[2:]) == 3 && order.Uint32(entry[4:]) == 1 {
			value := order.Uint16(entry[8:])
			if value >= 1 && value <= 8 {
				return byte(value)
			}
		}
	}
	return 0
}

func jpegAPP0(p []byte) bool {
	if bytes.HasPrefix(p, []byte("JFIF\x00")) {
		return len(p) >= 14 && p[7] <= 2 && len(p) == 14+3*int(p[12])*int(p[13])
	}
	if len(p) < 8 {
		return false
	}
	pixels := int(p[6]) * int(p[7])
	switch p[5] {
	case 0x10:
		return len(p) > 9 && p[6] == 0xff && p[7] == 0xd8 && p[len(p)-2] == 0xff && p[len(p)-1] == 0xd9
	case 0x11:
		return pixels > 0 && len(p) == 8+768+pixels
	case 0x13:
		return pixels > 0 && len(p) == 8+3*pixels
	}
	return false
}
