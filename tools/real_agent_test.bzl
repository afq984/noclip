"""Isolated real CLI regressions with the hub's Go phone helpers."""

load("@rules_go//go:def.bzl", "go_test")

def real_agent_test(name, channel = False, test_pattern = "^TestRealAgent(GhostSuggestion|Permission|QuestionOption|QuestionTyped|QuestionLong|Stop|QueuedSend|LongTurn)$$", manual = False, codex = False, cli_probes = False, mixed_channel = False, exact_asks = False, owner_chat = False, agy = False, stdio = False):
    data = [":noclip", "@herdr_linux_amd64//file"]
    env = {
        "NOCLIP_BIN": "$(rootpath :noclip)",
        "NOCLIP_HERDR_BIN": "$(rootpath @herdr_linux_amd64//file)",
    }
    if codex:
        for key, path in {
            "NOCLIP_CODEX_BIN": "bin/codex",
            "NOCLIP_CODEX_CODE_MODE_HOST": "bin/codex-code-mode-host",
            "NOCLIP_CODEX_EXEC_SERVER": "bin/codex-exec-server",
            "NOCLIP_CODEX_PACKAGE": "codex-package.json",
            "NOCLIP_CODEX_RG": "codex-path/rg",
            "NOCLIP_CODEX_BWRAP": "codex-resources/bwrap",
        }.items():
            label = "@codex_cli_linux_amd64//:" + path
            data.append(label)
            env[key] = "$(rootpath " + label + ")"
    if agy:
        data.append("@agy_cli_linux_amd64//:antigravity")
        env["NOCLIP_AGY_BIN"] = "$(rootpath @agy_cli_linux_amd64//:antigravity)"
    if (not codex and (not agy or channel)) or cli_probes or mixed_channel:
        data.append("@claude_code_linux_amd64//:claude")
        env["NOCLIP_CLAUDE_BIN"] = "$(rootpath @claude_code_linux_amd64//:claude)"
    if mixed_channel:
        data.append("//cmd/coord")
        env["NOCLIP_COORD_BIN"] = "$(rootpath //cmd/coord:coord)"
    go_test(
        embedsrcs = ["testdata/codex-stdio.txt"] if stdio else [],
        name = name,
        srcs = ["integration_test.go", "real_agent_test.go", "real_agent_scenarios_test.go"] +
               (["real_agent_codex_test.go", "real_agent_responses_test.go"] if codex else []) +
               (["real_agent_stdio_test.go"] if stdio else []) +
               (["real_agent_channel_test.go"] if channel or cli_probes else []) +
               (["real_agent_mixed_channel_test.go"] if mixed_channel else []) +
               (["real_agent_exact_asks_test.go"] if exact_asks else []) +
               (["real_agent_chat_test.go", "real_agent_chat_limit_test.go"] if owner_chat else []) +
               (["real_agent_probe_fixture_test.go"] if cli_probes or agy else []) +
               (["real_agent_agy_spike_test.go"] if agy else []) +
               (["real_agent_agy_channel_test.go"] if agy and channel else []) +
               (["real_agent_codex_probe_test.go", "real_agent_claude_probe_test.go", "real_agent_context_probe_test.go", "real_agent_daemon_probe_test.go"] if cli_probes else []),
        embed = [":noclip_lib"],
        args = ["-test.run=" + test_pattern, "-test.v"],
        data = data,
        env = env,
        tags = ["realagent"] + (["manual"] if manual else []),
        # The combined opt-in CLI probes can exceed the 15-minute "long" limit.
        timeout = "eternal" if cli_probes else "long" if mixed_channel or agy else "moderate",
        deps = [
            "//internal/coordapi",
            "//internal/hub",
            "//internal/hub/admin",
            "//internal/hub/auth",
            "//internal/testbin",
            "//internal/testherdr",
            "//internal/transcript",
            "//internal/transcript/claude",
            "@com_github_coder_websocket//:websocket",
        ] + (["//internal/hub/boxes/adapter", "//internal/hub/boxes/codex", "//internal/hub/boxes/ops"] if stdio else []) + (["//internal/agentwire"] if channel else []) + (["@org_modernc_sqlite//:sqlite"] if channel or cli_probes or agy else []) + (["//internal/screen", "//internal/screen/profile", "//internal/transcript/codex"] if codex else []),
    )
