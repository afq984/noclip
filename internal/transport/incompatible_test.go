package transport_test

import (
	"context"
	"errors"
	"github.com/afq984/noclip/internal/transport"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// olderCoordinator stands in for a coordinator built for protocol 2. It reads
// the hello request and either refuses it, as that coordinator does when 2 is
// not offered, or answers with its own hash and protocol 2.
const olderCoordinator = `#!/bin/sh
IFS= read -r line || exit 0
id=${line#*\"id\":\"}
id=${id%%\"*}
if [ MODE = answer ]; then
	hash=$(sha256sum "$0" | cut -d' ' -f1)
	printf '{"id":"%s","result":{"build_id":"%s","protocol":2}}\n' "$id" "$hash"
else
	printf '{"id":"%s","error":{"code":"incompatible_protocol","message":"requires protocol 2"}}\n' "$id"
fi
cat >/dev/null
`

func TestOlderCoordinatorIsIncompatible(t *testing.T) {
	for name, mode := range map[string]string{"refuses hello": "refuse", "answers protocol 2": "answer"} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			binary := filepath.Join(t.TempDir(), "coord")
			if e := os.WriteFile(binary, []byte(strings.Replace(olderCoordinator, "MODE", mode, 1)), 0700); e != nil {
				t.Fatal(e)
			}
			cfg := transport.Config{Binary: binary, Prefix: []string{"/usr/bin/env", "-i", "HOME=" + home, "PATH=/usr/bin:/bin", "/bin/sh", "-c"}}
			c, _, e := transport.Connect(context.Background(), cfg)
			if e == nil {
				c.Close()
				t.Fatal("connected to an older coordinator")
			}
			if !errors.Is(e, transport.ErrIncompatible) {
				t.Fatal(e)
			}
		})
	}
}
