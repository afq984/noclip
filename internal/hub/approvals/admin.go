package approvals

import (
	"errors"
	"strings"
)

func ReleaseArgs(args []string) (map[string]string, error) {
	bad := errors.New("usage: noclip approvals release <pane-or-terminal> [--machine M] | --all")
	if len(args) < 3 || args[0] != "approvals" || args[1] != "release" {
		return nil, bad
	}
	if len(args) == 3 && args[2] == "--all" {
		return map[string]string{"all": "true"}, nil
	}
	params := map[string]string{"machine": "local"}
	seenMachine := false
	for i := 2; i < len(args); i++ {
		arg := args[i]
		if name, value, assigned := strings.Cut(arg, "="); name == "--machine" && !seenMachine {
			if !assigned {
				i++
				if i >= len(args) {
					return nil, bad
				}
				value = args[i]
			}
			if value == "" || strings.HasPrefix(value, "-") {
				return nil, bad
			}
			params["machine"], seenMachine = value, true
		} else if strings.HasPrefix(arg, "-") || params["target"] != "" {
			return nil, bad
		} else {
			params["target"] = arg
		}
	}
	if params["target"] == "" {
		return nil, bad
	}
	return params, nil
}
