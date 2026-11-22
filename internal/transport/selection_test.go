package transport

import "testing"

func TestTargetBinarySelection(t *testing.T) {
	binaries := map[string]string{"linux/amd64": "/amd", "linux/arm64": "/arm"}
	for _, c := range []struct{ platform, path, arch string }{{"Linux x86_64", "/amd", "linux/amd64"}, {"Linux aarch64", "/arm", "linux/arm64"}} {
		p, a, e := selectBinary(c.platform, binaries)
		if e != nil || p != c.path || a != c.arch {
			t.Fatal(p, a, e)
		}
	}
	for _, p := range []string{"Darwin arm64", "Linux riscv64", "Linux"} {
		if _, _, e := selectBinary(p, binaries); e == nil {
			t.Fatal("unsupported architecture accepted", p)
		}
	}
	if _, _, e := selectBinary("Linux aarch64", map[string]string{"linux/amd64": "/amd"}); e == nil {
		t.Fatal("missing architecture accepted")
	}
}
