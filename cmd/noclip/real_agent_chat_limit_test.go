package main

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/testherdr"
)

func TestRealOwnerNameGrammar(t *testing.T) {
	runMixedCase(t, func(t *testing.T) {
		pane := testherdr.NewIn(t, "/home")
		command := exec.CommandContext(t.Context(), "/opt/herdr", "--session", "v2", "agent", "start",
			"the owner's bot", "--kind", "claude", "--pane", pane.Pane, "--")
		command.Env = pane.Env
		out, err := command.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "invalid_agent_name") {
			t.Fatalf("expected the literal name to be refused by herdr, got %v", err)
		}
		t.Log("herdr refused the literal multiword name before starting the agent")
	})
}
