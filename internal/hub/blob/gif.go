package blob

import (
	"encoding/binary"
)

func GIF(data []byte) ([]byte, Image, error) {
	var image Image
	if len(data) < 13 || (string(data[:6]) != "GIF87a" && string(data[:6]) != "GIF89a") {
		return nil, image, ErrType
	}
	le := binary.LittleEndian
	if err := image.canvas(int(le.Uint16(data[6:])), int(le.Uint16(data[8:]))); err != nil {
		return nil, image, err
	}
	end := 13 + gifPalette(data[10])
	if end > len(data) || (end > 13 && int(data[11]) >= (end-13)/3) {
		return nil, image, ErrType
	}
	global := end > 13
	out := append([]byte(nil), data[:end]...)
	data = data[end:]
	var area int64
	var control []byte
	for len(data) > 0 {
		switch data[0] {
		case 0x3b:
			if image.Frames == 0 || control != nil {
				return nil, image, ErrType
			}
			return append(out, data[0]), image, nil
		case 0x2c:
			if len(data) < 11 || data[9]&0x18 != 0 {
				return nil, image, ErrType
			}
			palette := gifPalette(data[9])
			end = 10 + palette
			if end+1 >= len(data) || (!global && palette == 0) || data[end] < 2 || data[end] > 8 {
				return nil, image, ErrType
			}
			if err := image.gifFrame(data, &area); err != nil {
				return nil, image, err
			}
			if data[end+1] == 0 {
				return nil, image, ErrType
			}
			end = gifBlocks(data, end+1)
			if end == 0 {
				return nil, image, ErrType
			}
			out = append(out, control...)
			control = nil
			out = append(out, data[:end]...)
		case 0x21:
			if len(data) < 3 {
				return nil, image, ErrType
			}
			switch data[1] {
			case 0xf9:
				if len(data) < 8 || control != nil || data[2] != 4 || data[7] != 0 ||
					data[3]&0xe0 != 0 || data[3]>>2&7 > 3 {
					return nil, image, ErrType
				}
				end, control = 8, data[:8]
			case 0xff:
				if len(data) < 14 || data[2] != 11 {
					return nil, image, ErrType
				}
				end = gifBlocks(data, 14)
				app := string(data[3:14])
				if app == "NETSCAPE2.0" || app == "ANIMEXTS1.0" {
					if end != 19 || data[14] != 3 || data[15] != 1 {
						return nil, image, ErrType
					}
					out = append(out, data[:end]...)
				}
			case 0x01:
				if len(data) < 15 || data[2] != 12 {
					return nil, image, ErrType
				}
				end, control = gifBlocks(data, 15), nil
			default:
				end = gifBlocks(data, 2)
			}
			if end == 0 {
				return nil, image, ErrType
			}
		default:
			return nil, image, ErrType
		}
		data = data[end:]
	}
	return nil, image, ErrType
}

func (i *Image) gifFrame(descriptor []byte, area *int64) error {
	le := binary.LittleEndian
	return i.frame(int(le.Uint16(descriptor[1:])), int(le.Uint16(descriptor[3:])),
		int(le.Uint16(descriptor[5:])), int(le.Uint16(descriptor[7:])), area)
}

// GIFFirstFrameFits checks that the first frame is within the screen
// reported by Size. A browser can enlarge the screen to fit that frame.
func GIFFirstFrameFits(head []byte, width, height int) bool {
	if len(head) < 13 {
		return false
	}
	pos := 13 + gifPalette(head[10])
	for pos < len(head) && head[pos] == 0x21 { // skip extension label and sub-blocks
		pos = gifBlocks(head, pos+2)
		if pos == 0 {
			return false
		}
	}
	if pos+10 > len(head) || head[pos] != 0x2c {
		return false
	}
	screen := Image{Width: width, Height: height}
	var area int64
	return screen.gifFrame(head[pos:], &area) == nil
}

func gifPalette(flags byte) int {
	if flags&0x80 == 0 {
		return 0
	}
	return 3 << (1 + (flags & 7))
}

func gifBlocks(data []byte, pos int) int {
	for pos < len(data) {
		n := int(data[pos])
		pos++
		if n == 0 {
			return pos
		}
		pos += n
	}
	return 0
}
