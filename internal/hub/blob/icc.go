package blob

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"io"
)

const iccLimit = 1 << 20

func validICC(profile []byte) bool {
	be := binary.BigEndian
	if len(profile) < 132 || len(profile) > iccLimit || be.Uint32(profile) != uint32(len(profile)) ||
		string(profile[36:40]) != "acsp" {
		return false
	}
	tags := be.Uint32(profile[128:])
	if tags > uint32((len(profile)-132)/12) {
		return false
	}
	tableEnd := 132 + 12*tags
	for row := uint32(132); row < tableEnd; row += 12 {
		offset, size := be.Uint32(profile[row+4:]), be.Uint32(profile[row+8:])
		if offset < tableEnd || offset > uint32(len(profile)) || size > uint32(len(profile))-offset {
			return false
		}
	}
	return true
}

func validPNGICC(data []byte) bool {
	name, compressed, found := bytes.Cut(data, []byte{0})
	if !found || len(name) < 1 || len(name) > 79 || len(compressed) < 2 || compressed[0] != 0 {
		return false
	}
	for _, char := range name {
		if char < 0x20 || char >= 0x7f && char <= 0xa0 {
			return false
		}
	}
	input := bytes.NewReader(compressed[1:])
	in, err := zlib.NewReader(input)
	if err != nil {
		return false
	}
	defer in.Close()
	profile, err := io.ReadAll(io.LimitReader(in, iccLimit+1))
	return err == nil && input.Len() == 0 && validICC(profile)
}
