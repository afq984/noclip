"""Codex app-server checks in a private namespace."""

load("@rules_go//go:def.bzl", "go_test")

def real_agent_test(name):
    data = []
    env = {}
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
    go_test(
        name = name,
        srcs = [
            "fixtures_test.go",
            "real_agent_responses_test.go",
            "real_agent_stdio_test.go",
            "real_agent_test.go",
        ],
        embedsrcs = ["testdata/codex-stdio.txt"],
        args = ["-test.run=^TestRealCodex", "-test.v"],
        data = data,
        env = env,
        tags = ["realagent"],
        timeout = "moderate",
        deps = [
            "//internal/hub/boxes/adapter",
            "//internal/hub/boxes/codex",
            "//internal/hub/boxes/ops",
            "//internal/testbin",
        ],
    )
