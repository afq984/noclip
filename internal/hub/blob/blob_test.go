package blob

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCleanNamePreservesExtensionOfLongNames(t *testing.T) {
	name := CleanName("sk-p" + strings.Repeat("a", 200) + ".html")
	if len(name) > 120 || !strings.HasSuffix(name, ".html") {
		t.Fatalf("cleaned filename %q", name)
	}
	// "•" is three bytes, and the 115-byte cut falls inside the 38th one, so
	// the name keeps 37 of them and stays valid UTF-8.
	multibyte := CleanName("sk-" + strings.Repeat("•", 48) + ".html")
	if !utf8.ValidString(multibyte) || multibyte != "sk-"+strings.Repeat("•", 37)+".html" {
		t.Fatalf("cleaned multibyte filename %q", multibyte)
	}
	if media, _ := Sniff(name, []byte("<html><body>Fixture</body></html>")); media != "text/plain" {
		t.Fatalf("sniffed as %q", media)
	}
}

type fixture struct {
	input, want []byte
}

func segment(kind byte, data []byte) []byte {
	return append([]byte{255, kind, byte((len(data) + 2) >> 8), byte(len(data) + 2)}, data...)
}

func jpegFixture() fixture {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 3, 4)), nil); err != nil {
		panic(err)
	}
	tiff := []byte{'M', 'M', 0, 42, 0, 0, 0, 8, 0, 2,
		1, 18, 0, 3, 0, 0, 0, 1, 0, 6, 0, 0,
		0x88, 0x25, 0, 4, 0, 0, 0, 1, 0, 0, 0, 38,
		0, 0, 0, 0,
		0, 1, 0, 2, 0, 5, 0, 0, 0, 3, 0, 0, 0, 56, 0, 0, 0, 0,
		0, 0, 0, 12, 0, 0, 0, 1, 0, 0, 0, 34, 0, 0, 0, 1, 0, 0, 0, 56, 0, 0, 0, 1}
	input := append([]byte{}, buf.Bytes()[:2]...)
	input = append(input, segment(0xe1, append([]byte("Exif\x00\x00"), tiff...))...)
	input = append(input, segment(0xe1, []byte("http://ns.adobe.com/xap/1.0/\x00<xmp/>"))...)
	input = append(input, segment(0xe2, []byte("MPF\x00metadata"))...)
	input = append(input, buf.Bytes()[2:]...)
	input = append(input, "appended"...)
	onlyOrientation := append([]byte("Exif\x00\x00"), tiff[:22]...)
	onlyOrientation[15] = 1
	onlyOrientation = append(onlyOrientation, 0, 0, 0, 0)
	want := append([]byte{255, 216}, segment(0xe1, onlyOrientation)...)
	want = append(want, buf.Bytes()[2:]...)
	return fixture{input, want}
}

func pngChunk(kind string, data []byte) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	out = append(out, kind...)
	out = append(out, data...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(out[4:]))
}

func pngFixture() fixture {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 3, 4))); err != nil {
		panic(err)
	}
	input := append([]byte{}, buf.Bytes()[:33]...)
	input = append(input, pngChunk("tEXt", []byte("test\x00metadata"))...)
	input = append(input, pngChunk("eXIf", []byte("gps"))...)
	return fixture{append(input, buf.Bytes()[33:]...), buf.Bytes()}
}

func gifFixture() fixture {
	var buf bytes.Buffer
	palette := color.Palette{color.Black, color.White}
	img := image.NewPaletted(image.Rect(0, 0, 3, 4), palette)
	if err := gif.Encode(&buf, img, nil); err != nil {
		panic(err)
	}
	header := 13 + gifPalette(buf.Bytes()[10])
	input := append([]byte{}, buf.Bytes()[:header]...)
	input = append(input, 0x21, 0xfe, 1, 'x', 0, 0x21, 0xff, 11)
	input = append(input, "XMP DataXMP"...)
	input = append(input, 1, 'x', 0)
	return fixture{append(input, buf.Bytes()[header:]...), buf.Bytes()}
}

func webpTestChunk(name string, p []byte) []byte {
	out := append([]byte{}, name...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(p)))
	out = append(out, p...)
	if len(p)%2 != 0 {
		out = append(out, 0)
	}
	return out
}

func riff(chunks ...[]byte) []byte {
	out := []byte("RIFF\x00\x00\x00\x00WEBP")
	for _, chunk := range chunks {
		out = append(out, chunk...)
	}
	binary.LittleEndian.PutUint32(out[4:], uint32(len(out)-8))
	return out
}

func webpFixture(animated bool) fixture {
	// Only the container is interpreted by the stripper.
	pixels := webpTestChunk("VP8L", []byte{0x2f, 2, 0xc0, 0, 0, 0})
	flags := byte(0)
	frames := [][]byte{pixels}
	if animated {
		flags = webpAnim
		frame := append([]byte{0, 0, 0, 0, 0, 0, 2, 0, 0, 3, 0, 0, 0, 0, 0, 0}, pixels...)
		frames = [][]byte{webpTestChunk("ANIM", make([]byte, 6)), webpTestChunk("ANMF", frame), webpTestChunk("ANMF", frame)}
	}
	header := func(flags byte) []byte { return webpTestChunk("VP8X", []byte{flags, 0, 0, 0, 2, 0, 0, 3, 0, 0}) }
	want := riff(append([][]byte{header(flags)}, frames...)...)
	chunks := append([][]byte{header(flags | webpExif | webpXMP)}, frames...)
	input := riff(append(chunks, webpTestChunk("EXIF", []byte("gps")), webpTestChunk("XMP ", []byte("<xmp/>")))...)
	return fixture{input, want}
}

func TestStrip(t *testing.T) {
	for _, tc := range []struct {
		name    string
		process Processor
		fixture fixture
		decode  func(*bytes.Reader) error
	}{
		{"JPEG", JPEG, jpegFixture(), func(r *bytes.Reader) error { _, e := jpeg.Decode(r); return e }},
		{"PNG", PNG, pngFixture(), func(r *bytes.Reader) error { _, e := png.Decode(r); return e }},
		{"GIF", GIF, gifFixture(), func(r *bytes.Reader) error { _, e := gif.Decode(r); return e }},
		{"WebP", WebP, webpFixture(false), nil},
		{"AnimatedWebP", WebP, webpFixture(true), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, info, err := tc.process(tc.fixture.input)
			if err != nil || !bytes.Equal(out, tc.fixture.want) || info.Width != 3 || info.Height != 4 {
				t.Fatalf("output = %x, expected %x, info = %+v, err = %v", out, tc.fixture.want, info, err)
			}
			if tc.decode != nil {
				if err := tc.decode(bytes.NewReader(out)); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestInvalidContainers(t *testing.T) {
	png := append([]byte(nil), pngFixture().input...)
	png[29] ^= 1
	large := append([]byte(nil), pngFixture().want[16:29]...)
	binary.BigEndian.PutUint32(large, 8193)
	canvas := append(append([]byte(nil), pngSignature...), pngChunk("IHDR", large)...)
	frames := append(append([]byte(nil), pngFixture().want[:33]...), pngChunk("acTL", []byte{0, 0, 1, 245, 0, 0, 0, 0})...)
	webp := webpFixture(false).input
	for _, tc := range []struct {
		process Processor
		input   []byte
		want    error
	}{
		{PNG, png, ErrType},
		{PNG, canvas, ErrSize},
		{PNG, frames, ErrSize},
		{WebP, webp[:len(webp)-3], ErrType},
		{WebP, riff(webpTestChunk("ANIM", make([]byte, 6)), webpTestChunk("VP8X", make([]byte, 10))), ErrType},
	} {
		if _, _, err := tc.process(tc.input); !errors.Is(err, tc.want) {
			t.Errorf("wanted %v, got %v", tc.want, err)
		}
	}
	if media, _ := Sniff("image.txt", []byte("<svg xmlns='http://www.w3.org/2000/svg'/>")); media != "" {
		t.Errorf("SVG accepted as %s", media)
	}
}

func fuzzStrip(f *testing.F, process Processor, seeds ...fixture) {
	f.Helper()
	for _, s := range seeds {
		f.Add(s.input)
		f.Add(s.want)
		f.Add(s.input[:len(s.input)-1])
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		out, info, err := process(input)
		if err != nil {
			return
		}
		again, actual, err := process(out)
		if err != nil || actual != info || !bytes.Equal(out, again) {
			t.Fatal("stripped output was not stable under re-parsing")
		}
	})
}

func FuzzJPEG(f *testing.F) {
	img := jpegFixture()
	f.Add(jpegWith(img.want, jpegProfile(1, 1, fixtureICC())))
	fuzzStrip(f, JPEG, img)
}
func FuzzPNG(f *testing.F) {
	img := pngFixture()
	seed := append(bytes.Clone(img.want[:33]), pngChunk("iCCP", pngProfile("Fixture", fixtureICC()))...)
	f.Add(append(seed, img.want[33:]...))
	fuzzStrip(f, PNG, img)
}
func FuzzGIF(f *testing.F) { fuzzStrip(f, GIF, gifFixture()) }
func FuzzWebP(f *testing.F) {
	img := webpFixture(false)
	header := bytes.Clone(img.want[12:30])
	header[8] |= webpICC
	f.Add(riff(header, webpTestChunk("ICCP", fixtureICC()), img.want[30:]))
	fuzzStrip(f, WebP, img, webpFixture(true))
}

func TestSize(t *testing.T) {
	var gifs, jpegs bytes.Buffer
	gray := image.NewGray(image.Rect(0, 0, 3, 4))
	if err := errors.Join(gif.Encode(&gifs, gray, nil), jpeg.Encode(&jpegs, gray, nil)); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"png": pngFixture().input, "gif": gifs.Bytes(), "jpeg": jpegs.Bytes(), "webp": webpFixture(false).input,
	} {
		if w, h, ok := Size(data); !ok || w != 3 || h != 4 {
			t.Error(name, w, h, ok)
		}
		if _, _, ok := Size(data[:8]); ok {
			t.Error(name, "cut short")
		}
	}
	if _, _, ok := Size([]byte("<svg/>")); ok {
		t.Error("svg")
	}
}
