// noclip-ops does one thing for the hub in a box, and ends: it reads a request on stdin and answers
// on stdout. The hub publishes its own version of it, and runs it for each request.
package main

import (
	"context"
	"fmt"
	"os"
	"slices"

	"github.com/afq984/noclip/internal/hub/boxes/agy"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
	"github.com/afq984/noclip/internal/hub/boxes/folder"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
)

func main() {
	if err := ops.Serve(context.Background(), os.Stdin, os.Stdout, slices.Concat(agy.Ops, claude.Ops, codex.Ops, folder.Ops)); err != nil {
		fmt.Fprintln(os.Stderr, "noclip-ops:", err)
		os.Exit(1)
	}
}
