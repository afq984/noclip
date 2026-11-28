package transport

import (
	"bufio"
	"io"
	"strings"
	"testing"
)

func TestDiscardStartup(t *testing.T) {
	const marker = "~noclip-marker"
	for _, noise := range []string{
		"",
		"welcome\n~noclip-unrelated\nunterminated prompt: ",
		strings.Repeat("x", maxStartupOutput),
	} {
		const payload = "Linux x86_64\nmiss\n"
		input := bufio.NewReader(strings.NewReader(noise + marker + "\n" + payload))
		if err := discardStartup(input, marker, "fixture"); err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(input)
		if err != nil || string(got) != payload {
			t.Fatalf("changed output after startup marker: %q, %v", got, err)
		}
	}
}

func TestStartupOutputLimitNamesMachineAndOmitsNoise(t *testing.T) {
	const marker = "~noclip-marker"
	const noise = "private fixture prelude"
	for _, prefix := range []string{
		noise + strings.Repeat("x", maxStartupOutput),
		strings.Repeat(noise+"\n", maxStartupOutput/len(noise)+1),
	} {
		input := bufio.NewReader(strings.NewReader(prefix + marker + "\n"))
		err := discardStartup(input, marker, "fixture")
		if err == nil || !strings.Contains(err.Error(), `machine "fixture": login shell printed more than 64 KiB`) ||
			strings.Contains(err.Error(), noise) {
			t.Fatalf("unexpected startup error: %v", err)
		}
	}
}
