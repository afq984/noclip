package blob

import "encoding/binary"

const (
	webpICC   = 0x20
	webpAlpha = 0x10
	webpExif  = 0x08
	webpXMP   = 0x04
	webpAnim  = 0x02
)

func WebP(data []byte) ([]byte, Image, error) {
	var image Image
	le := binary.LittleEndian
	if len(data) < 20 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" ||
		uint64(le.Uint32(data[4:]))+8 != uint64(len(data)) {
		return nil, image, ErrType
	}
	out := append([]byte(nil), data[:12]...)
	var flags, actual byte
	var extended, animated, still, separateAlpha, stripICC bool
	var area int64
	for rest := data[12:]; len(rest) > 0; {
		kind, p, chunk := webpChunk(rest)
		if chunk == nil {
			return nil, image, ErrType
		}
		first := len(rest) == len(data)-12
		rest = rest[len(chunk):]
		switch kind {
		case "VP8X":
			if !first || len(p) != 10 || p[0]&0xc1 != 0 || triple(p[1:]) != 0 {
				return nil, image, ErrType
			}
			flags, extended = p[0], true
			if err := image.canvas(triple(p[4:])+1, triple(p[7:])+1); err != nil {
				return nil, image, err
			}
		case "ICCP":
			if !extended || animated || still || separateAlpha || actual&webpICC != 0 {
				return nil, image, ErrType
			}
			actual |= webpICC
			if !validICC(p) {
				stripICC = true
				continue
			}
		case "ANIM":
			if !extended || still || separateAlpha || animated || len(p) != 6 {
				return nil, image, ErrType
			}
			animated, actual = true, actual|webpAnim
		case "ANMF":
			if !animated || actual&(webpExif|webpXMP) != 0 || len(p) < 16 || p[15]&0xfc != 0 {
				return nil, image, ErrType
			}
			w, h := triple(p[6:])+1, triple(p[9:])+1
			if err := image.frame(2*triple(p), 2*triple(p[3:]), w, h, &area); err != nil {
				return nil, image, err
			}
			frame, alpha, err := webpFrame(p[16:], w, h)
			if err != nil {
				return nil, image, err
			}
			if alpha {
				actual |= webpAlpha
			}
			start := len(out)
			out = append(out, chunk[:24]...)
			out = append(out, frame...)
			le.PutUint32(out[start+4:], uint32(len(frame)+16))
			continue
		case "ALPH":
			if !extended || animated || still || separateAlpha || !validAlpha(p) {
				return nil, image, ErrType
			}
			separateAlpha, actual = true, actual|webpAlpha
		case "VP8 ", "VP8L":
			if animated || still || (!extended && (!first || len(rest) != 0)) || separateAlpha && kind != "VP8 " {
				return nil, image, ErrType
			}
			w, h, alpha := webpDimensions(kind, p)
			if w == 0 || h == 0 || extended && (image.Width != w || image.Height != h) {
				return nil, image, ErrType
			}
			if !extended {
				if err := image.canvas(w, h); err != nil {
					return nil, image, err
				}
			}
			if alpha {
				actual |= webpAlpha
			}
			image.Frames, still = 1, true
		case "EXIF", "XMP ":
			if !extended || (!still && image.Frames == 0) {
				return nil, image, ErrType
			}
			bit := byte(webpExif)
			if kind == "XMP " {
				bit = webpXMP
			}
			if actual&bit != 0 || kind == "EXIF" && actual&webpXMP != 0 {
				return nil, image, ErrType
			}
			actual |= bit
			continue
		default:
			if !extended {
				return nil, image, ErrType
			}
			continue
		}
		out = append(out, chunk...)
	}
	if image.Frames == 0 || extended && actual != flags {
		return nil, image, ErrType
	}
	if extended {
		out[20] &^= webpExif | webpXMP
		if stripICC {
			out[20] &^= webpICC
		}
		le.PutUint32(out[4:], uint32(len(out)-8))
	}
	return out, image, nil
}

func webpFrame(data []byte, width, height int) ([]byte, bool, error) {
	var alpha, image bool
	out := make([]byte, 0, len(data))
	for len(data) > 0 {
		kind, p, chunk := webpChunk(data)
		if chunk == nil {
			return nil, false, ErrType
		}
		data = data[len(chunk):]
		switch kind {
		case "ALPH":
			if alpha || image || !validAlpha(p) {
				return nil, false, ErrType
			}
			alpha = true
		case "VP8 ", "VP8L":
			w, h, hasAlpha := webpDimensions(kind, p)
			if image || w != width || h != height || alpha && kind == "VP8L" {
				return nil, false, ErrType
			}
			image, alpha = true, alpha || hasAlpha
		default:
			continue
		}
		out = append(out, chunk...)
	}
	if !image {
		return nil, false, ErrType
	}
	return out, alpha, nil
}

func validAlpha(p []byte) bool {
	return len(p) > 1 && p[0]&0xc0 == 0 && p[0]&3 <= 1 && p[0]>>4&3 <= 1
}

func webpChunk(data []byte) (string, []byte, []byte) {
	if len(data) < 8 {
		return "", nil, nil
	}
	n := uint64(binary.LittleEndian.Uint32(data[4:]))
	padded := n + n%2
	if padded > uint64(len(data)-8) || padded != n && data[8+n] != 0 {
		return "", nil, nil
	}
	return string(data[:4]), data[8 : 8+n], data[:8+padded]
}

func triple(p []byte) int {
	return int(p[0]) | int(p[1])<<8 | int(p[2])<<16
}

func webpDimensions(kind string, p []byte) (int, int, bool) {
	le := binary.LittleEndian
	if kind == "VP8L" {
		if len(p) < 5 || p[0] != 0x2f || p[4]&0xe0 != 0 {
			return 0, 0, false
		}
		bits := le.Uint32(p[1:])
		return int(bits&0x3fff) + 1, int(bits>>14&0x3fff) + 1, bits&(1<<28) != 0
	}
	if len(p) < 10 || p[0]&1 != 0 || p[0]>>1&7 > 3 || triple(p[3:]) != 0x2a019d {
		return 0, 0, false
	}
	return int(le.Uint16(p[6:]) & 0x3fff), int(le.Uint16(p[8:]) & 0x3fff), false
}
