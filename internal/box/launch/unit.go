package launch

import _ "embed"

// UnitTemplate is the systemd user unit installed by noclip setup.
//
//go:embed noclip-box@.service
var UnitTemplate string
