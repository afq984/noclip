package launch

import _ "embed"

// HostID is the ID of the host box, where agents run outside every box. No box
// can have it: the box launcher refuses it.
const HostID = "host"

// UnitName is the systemd user unit that runs the box id: the host's for
// HostID and nothing else.
func UnitName(id string) string {
	if id == HostID {
		return "noclip-host.service"
	}
	return "noclip-box@" + id + ".service"
}

// HostUnit is the host box's systemd user unit, installed by noclip setup.
//
//go:embed noclip-host.service
var HostUnit string

// UnitTemplate is the systemd user unit installed by noclip setup.
//
//go:embed noclip-box@.service
var UnitTemplate string
