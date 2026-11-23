package blob

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"testing"
)

func fixtureICC() []byte {
	const text = "text\x00\x00\x00\x00colour description\x00"
	profile := make([]byte, 144+len(text))
	be := binary.BigEndian
	be.PutUint32(profile, uint32(len(profile)))
	copy(profile[36:], "acsp")
	be.PutUint32(profile[128:], 1)
	copy(profile[132:], "desc")
	be.PutUint32(profile[136:], 144)
	be.PutUint32(profile[140:], uint32(len(text)))
	copy(profile[144:], text)
	return profile
}

func jpegWith(base []byte, segments ...[]byte) []byte {
	out := append([]byte(nil), base[:2]...)
	for _, s := range segments {
		out = append(out, s...)
	}
	return append(out, base[2:]...)
}

func jpegProfile(index, count byte, profile []byte) []byte {
	header := append([]byte("ICC_PROFILE\x00"), index, count)
	return segment(0xe2, append(header, profile...))
}

func TestJPEGDropsThumbnailsAndInvalidProfiles(t *testing.T) {
	base := jpegFixture().want
	jfif := []byte{'J', 'F', 'I', 'F', 0, 1, 2, 0, 0, 1, 0, 1, 1, 1}
	jfifFull := segment(0xe0, append(bytes.Clone(jfif), 'G', 'P', 'S'))
	jfif[12], jfif[13] = 0, 0
	thumbnail := append([]byte("JFXX\x00\x10\xff\xd8"), segment(0xe1, []byte("Exif\x00\x00 GPS"))...)
	thumbnail = append(thumbnail, 255, 217)
	in := jpegWith(base, jfifFull, segment(0xe0, thumbnail),
		segment(0xe0, []byte("JFXX\x00\x13\x01\x01RGB")), jpegProfile(1, 1, []byte("invalid profile")))
	stripped, _, err := JPEG(in)
	want, _, errWant := JPEG(jpegWith(base, segment(0xe0, jfif)))
	if err != nil || errWant != nil || !bytes.Equal(stripped, want) || bytes.Contains(stripped, []byte("GPS")) ||
		!bytes.Contains(stripped, segment(0xe0, jfif)) {
		t.Fatalf("JPEG thumbnail or profile survived: %v (reference %v)", err, errWant)
	}

	profile := fixtureICC()
	first := jpegProfile(1, 2, profile[:60])
	second := jpegProfile(2, 2, profile[60:])
	stripped, _, err = JPEG(jpegWith(base, second, first))
	if err != nil || !bytes.Contains(stripped, first) || !bytes.Contains(stripped, second) {
		t.Fatalf("valid assembled colour profile was lost: %v", err)
	}
	stripped, _, err = JPEG(jpegWith(base, second))
	if err != nil || bytes.Contains(stripped, second) {
		t.Fatalf("incomplete colour profile survived: %v", err)
	}
}

func pngProfile(name string, raw []byte) []byte {
	var compressed bytes.Buffer
	zw := zlib.NewWriter(&compressed)
	_, _ = zw.Write(raw)
	_ = zw.Close()
	head := append([]byte(name), 0, 0)
	return append(head, compressed.Bytes()...)
}

func TestPNGProfilesAreValidatedAndBounded(t *testing.T) {
	base := pngFixture().want
	profile := fixtureICC()
	badTags := bytes.Clone(profile)
	binary.BigEndian.PutUint32(badTags[136:], ^uint32(0))
	bomb := make([]byte, iccLimit+1)
	copy(bomb, profile)
	binary.BigEndian.PutUint32(bomb, uint32(len(bomb)))
	for _, payload := range [][]byte{
		pngProfile("Fixture", bomb),
		pngProfile("Fixture", badTags),
		pngProfile("Fixture\x1b", profile),
		append(pngProfile("Fixture", profile), []byte("trailing payload")...),
		[]byte("Fixture\x00\x00invalid deflate"),
	} {
		in := append(bytes.Clone(base[:33]), pngChunk("iCCP", payload)...)
		out, _, err := PNG(append(in, base[33:]...))
		if err != nil || !bytes.Equal(out, base) {
			t.Fatalf("invalid profile was not removed: %v", err)
		}
	}
	valid := append(bytes.Clone(base[:33]), pngChunk("iCCP", pngProfile("Fixture \xe9", profile))...)
	valid = append(valid, base[33:]...)
	out, _, err := PNG(valid)
	if err != nil || !bytes.Equal(out, valid) {
		t.Fatalf("valid profile was changed: %v", err)
	}
}

func TestWebPDropsInvalidProfileAndClearsFlag(t *testing.T) {
	base := webpFixture(false).want
	header := bytes.Clone(base[12:30])
	header[8] |= webpICC
	bad := webpTestChunk("ICCP", []byte("invalid profile"))
	for _, tc := range []struct{ payload, want []byte }{
		{bad, base},
		{webpTestChunk("ICCP", fixtureICC()), nil},
	} {
		in := riff(header, tc.payload, base[30:])
		want := tc.want
		if want == nil {
			want = in
		}
		out, _, err := WebP(in)
		if err != nil || !bytes.Equal(out, want) {
			t.Fatalf("WebP profile output differs: %v", err)
		}
	}
}
