// Cases ported from collie bridge/redact.test.ts (MIT); see NOTICE.
package redact

import (
	"crypto/sha256"
	"fmt"
	"math/rand"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

func vendorCases() []string {
	return []string{
		"sk-or-v1-your-key-here-" + strings.Repeat("0", 40),
		"sk-ant-api03-your-key-here-" + strings.Repeat("0", 30),
		"sk-" + "PLACEHOLDERplaceholder0000",
		"ghp_" + strings.Repeat("p", 30), "github_pat_" + strings.Repeat("p", 22),
		"xoxb-" + "000000000-placeholder", "AKIA" + strings.Repeat("P", 16),
		"AIza" + strings.Repeat("p", 35), "glpat-" + strings.Repeat("p", 20),
		"npm_" + strings.Repeat("p", 36),
		"eyJhbGciOiJub25lIn0.eyJzdWIiOiJwbGFjZWhvbGRlciJ9.cGxhY2Vob2xkZXJzaWduYXR1cmU",
	}
}
func TestVendorFamilies(t *testing.T) {
	for i, secret := range vendorCases() {
		want := "before " + secret[:4] + strings.Repeat(Mask, len(secret)-4) + " after"
		if got := Text("before " + secret + " after"); got != want {
			t.Fatalf("family %d mismatch", i)
		}
	}
	// Exercise every alternative prefix, not just each family.
	for _, prefix := range []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "xoxa-", "xoxb-", "xoxp-", "xoxr-", "xoxs-"} {
		secret := prefix + strings.Repeat("0", 40)
		if Text(secret) != secret[:4]+strings.Repeat(Mask, len(secret)-4) {
			t.Fatalf("prefix %s", prefix)
		}
	}
}
func TestNamedAndBearer(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"curl -H 'Authorization: Bearer placeholder-token-0000000000' https://example.com", "curl -H 'Authorization: Bearer " + strings.Repeat(Mask, 28) + "' https://example.com"},
		{"password=placeholder1", "password=" + strings.Repeat(Mask, 12)},
		{"DB_PASSWORD: placeholder1", "DB_PASSWORD: " + strings.Repeat(Mask, 12)},
		{`{"api_key": "placeholder1"}`, `{"api_key": "` + strings.Repeat(Mask, 12) + `"}`},
		{"AWS_SECRET_ACCESS_KEY=placeholder000", "AWS_SECRET_ACCESS_KEY=" + strings.Repeat(Mask, 14)},
		{"token=abcDEF123xyz", "token=" + strings.Repeat(Mask, 12)},
		{"token=abc(123)xyz", "token=" + strings.Repeat(Mask, 11)},
		{"passphrase='placeholder1'&next=ok", "passphrase='" + strings.Repeat(Mask, 12) + "'&next=ok"},
	} {
		if got := Text(tc.in); got != tc.want {
			t.Fatalf("case %q mismatch: %q", tc.in, got)
		}
	}
	for _, secret := range vendorCases() {
		want := "GITHUB_TOKEN=" + secret[:4] + strings.Repeat(Mask, len(secret)-4)
		if Text("GITHUB_TOKEN="+secret) != want {
			t.Fatal("named vendor prefix mismatch")
		}
	}
}
func TestOrdinaryTextAndCode(t *testing.T) {
	for _, s := range []string{
		"", "commit 3f786850e387550fdab836ed7e6dc881de23001b",
		"open https://example.com/docs/page?q=1&lang=en#token-section",
		"password: short", "password: ", "  token: string;",
		"const key = process.env.SECRET; secret: options.secret,",
		"API_KEY=${API_KEY} TOKEN=$TOKEN password=<your-password>",
		"max_tokens: 4096000000, input_tokens: 123456789", "pip install sk-learn",
		"token = useToken()", "secret: getSecret(cfg)", "api_key=cfg.keys[0]", "f(token=getToken())",
		"token=undefined", "token=required", "token=optional", "token=boolean",
		"token=%(token)s", "token=cfg.options.token", "token=[placeholder]",
		"const a = \"-----BEGIN PRIVATE KEY-----\";\nwrite(a);\nconst b = \"-----END PRIVATE KEY-----\";",
		"-----BEGIN PUBLIC KEY-----\nPLACEHOLDER0000\n-----END PUBLIC KEY-----",
		"AKIA" + strings.Repeat("P", 15), "glpat-" + strings.Repeat("p", 19), "npm_" + strings.Repeat("p", 35),
		"AIza" + strings.Repeat("p", 34), "sk-" + strings.Repeat("p", 19),
	} {
		if Text(s) != s {
			t.Fatalf("ordinary case changed: %q", s)
		}
	}
}
func TestPEM(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"key:\n-----BEGIN PRIVATE KEY-----\n" + strings.Repeat("A", 48) + "\nplaceholder0000==\n-----END PRIVATE KEY-----\ndone", "key:\n-----BEGIN PRIVATE KEY-----\n" + strings.Repeat(Mask, 48) + "\n" + strings.Repeat(Mask, 17) + "\n-----END PRIVATE KEY-----\ndone"},
		{"-----BEGIN RSA PRIVATE KEY-----\nPLACEHOLDER0000\nplaceholder0000", "-----BEGIN RSA PRIVATE KEY-----\n" + strings.Repeat(Mask, 15) + "\n" + strings.Repeat(Mask, 15)},
		{"-----BEGIN PRIVATE KEY-----\r\nAAAA\r\n-----END PRIVATE KEY-----", "-----BEGIN PRIVATE KEY-----\r\n" + strings.Repeat(Mask, 4) + "\r\n-----END PRIVATE KEY-----"},
		{`-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----`, "-----BEGIN PRIVATE KEY-----" + strings.Repeat(Mask, 8) + "-----END PRIVATE KEY-----"},
	} {
		if got := Text(tc.in); got != tc.want {
			t.Fatalf("PEM mismatch: %q", got)
		}
	}
	for _, tail := range []string{"", "-----END RSA PRIVATE KEY-----\n"} {
		s := strings.Repeat("-----BEGIN RSA PRIVATE KEY-----\n", 32000) + tail
		got := Text(s)
		if tail == "" && got != s {
			t.Fatal("unclosed marker-only input changed")
		}
		if Text(got) != got {
			t.Fatal("marker input not idempotent")
		}
	}
}
func TestIdempotentUTF8AndLayout(t *testing.T) {
	cases := append(vendorCases(), "password=placeholder1", "Bearer "+strings.Repeat("p", 24), "-----BEGIN PRIVATE KEY-----\nAAAA\nBBBB\n-----END PRIVATE KEY-----")
	rng := rand.New(rand.NewSource(4302))
	for i := 0; i < 1000; i++ {
		s := "中文🙂 " + cases[rng.Intn(len(cases))] + "\r\nα " + cases[rng.Intn(len(cases))] + " end"
		once := Text(s)
		if !utf8.ValidString(once) || Text(once) != once {
			t.Fatalf("idempotence/UTF-8 iteration %d", i)
		}
		a, b := strings.Split(s, "\n"), strings.Split(once, "\n")
		if len(a) != len(b) {
			t.Fatal("line count changed")
		}
		for j := range a {
			if utf8.RuneCountInString(a[j]) != utf8.RuneCountInString(b[j]) {
				t.Fatal("rune width changed")
			}
		}
	}
}
func FuzzText(f *testing.F) {
	for _, s := range append(vendorCases(), "password=placeholder1", "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----") {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if !utf8.ValidString(s) {
			t.Skip()
		}
		for _, mask := range []func(string) string{Text, (Rules{}).Redact, ANSI} {
			got := mask(s)
			if !utf8.ValidString(got) || mask(got) != got {
				t.Fatal("invalid UTF-8 or non-idempotent mask")
			}
		}
	})
}

// Pin all behavior-defining patterns, so a rule edit also requires reviewing rv.
func TestPatternVersion(t *testing.T) {
	var b strings.Builder
	for _, f := range families {
		fmt.Fprintf(&b, "%s/%d/%d/%t\n", f.re.String(), f.keep, f.group, f.named)
	}
	for _, r := range []*regexp.Regexp{notValue, prefixed, pemBegin, pemEnd, pemBodyLine, pemBody, escapes} {
		fmt.Fprintln(&b, r.String())
	}
	fmt.Fprintln(&b, pemMaxBody)
	got := fmt.Sprintf("%x", sha256.Sum256([]byte(b.String())))
	if Version != "collie1-go2" || got != "1bace10e41960069812624a6789ea3b6a79c85c29fd91520909b142b9f3c672a" {
		t.Fatalf("review rules, bump Version, and repin: %s %s", Version, got)
	}
}

func TestSegmentsANSIAndWrap(t *testing.T) {
	secret := vendorCases()[0]
	pieces := []string{"$ echo ", secret[:12], secret[12:], " ok"}
	got := Segments(pieces, false)
	want := []string{"$ echo ", "sk-o" + strings.Repeat(Mask, 8), strings.Repeat(Mask, len(secret)-12), " ok"}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("segmented key leaked")
	}
	red, reset := "\x1b[31m", "\x1b[0m"
	s := red + secret[:10] + reset + secret[10:] + " tail"
	expected := red + "sk-o" + strings.Repeat(Mask, 6) + reset + strings.Repeat(Mask, len(secret)-10) + " tail"
	if ANSI(s) != expected || (Rules{}).Redact(s) != expected {
		t.Fatal("ANSI split leaked")
	}
	osc := "\x1b]8;;https://example.com/?token=placeholder000\x1b\\"
	expected = "\x1b]8;;https://example.com/?token=" + strings.Repeat(Mask, 14) + "\x1b\\link\x1b]8;;\x1b\\"
	if ANSI(osc+"link\x1b]8;;\x1b\\") != expected {
		t.Fatal("OSC payload leaked")
	}
	jwt := vendorCases()[10]
	line := "KEY " + jwt
	grid := line[:30] + "\n" + line[30:60] + "\n" + line[60:] + "\nnext prompt $"
	rows := strings.Split(ANSI(grid), "\n")
	if rows[0] != "KEY "+jwt[:4]+strings.Repeat(Mask, 22) || rows[1] != strings.Repeat(Mask, 30) || rows[2] != strings.Repeat(Mask, len(line)-60) || rows[3] != "next prompt $" {
		t.Fatal("wrapped key leaked")
	}
	short := strings.Repeat("-", 40) + "\npassword=placeholder1\nls -la"
	if !strings.HasSuffix(ANSI(short), "\nls -la") {
		t.Fatal("short line followed into next row")
	}
	// Log newlines must not be mistaken for terminal wraps.
	if (Rules{}).Redact(grid) != Text(grid) {
		t.Fatal("transcript guessed a soft wrap")
	}
	for _, s := range []string{grid, short, osc + secret + "\x1b]8;;\x1b\\", red + secret + reset, "中文🙂 " + secret} {
		once := ANSI(s)
		if !utf8.ValidString(once) || ANSI(once) != once || utf8.RuneCountInString(once) != utf8.RuneCountInString(s) {
			t.Fatal("ANSI idempotence, layout or UTF-8")
		}
	}
}

func BenchmarkScreen(b *testing.B) {
	filler := "const value = compute(input, options); // a line of ordinary code "
	var rows []string
	for i := 0; i < 200; i++ {
		row := "\x1b[31m" + strings.Repeat(filler, 3) + "\x1b[0m"
		if i%50 == 0 {
			row += " token=placeholder0000 " + vendorCases()[0]
		}
		rows = append(rows, row)
	}
	screen := strings.Join(rows, "\n")
	b.SetBytes(int64(len(screen)))
	for b.Loop() {
		ANSI(screen)
	}
}
