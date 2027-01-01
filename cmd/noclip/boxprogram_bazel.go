//go:build bazel

package main

import _ "embed"

// embeddedBox is the native noclip-box program, copied by the box_asset rule.
//
//go:embed box/noclip-box
var embeddedBox []byte

// embeddedMsg is noclip-api, copied by the msg_asset rule.
//
//go:embed box/noclip-msg
var embeddedMsg []byte

// embeddedOps is noclip-ops, copied by the ops_asset rule.
//
//go:embed box/noclip-ops
var embeddedOps []byte
