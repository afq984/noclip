"""Isolated real-sshd smoke test, opt-in because it requires host OpenSSH."""

load("@rules_go//go:def.bzl", "go_test")

def ssh_test(name):
    go_test(
        name = name,
        srcs = ["ssh_test.go", "transport_test.go"],
        args = ["-test.run=^TestSSHD$$"],
        data = ["//cmd/coord:coord", "@herdr_linux_amd64//file"],
        env = {
            "NOCLIP_COORD_BIN": "$(rootpath //cmd/coord:coord)",
            "NOCLIP_HERDR_BIN": "$(rootpath @herdr_linux_amd64//file)",
            "NOCLIP_SSHD_TEST": "1",
        },
        tags = ["manual", "ssh"],
        deps = [
            "//internal/transport",
            "//internal/herdrsock",
            "//internal/proto",
            "//internal/testherdr",
        ],
    )
