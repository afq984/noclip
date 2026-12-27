"""Isolated real-sshd smoke test using host OpenSSH."""

load("@rules_go//go:def.bzl", "go_test")

def ssh_test(name):
    go_test(
        name = name,
        srcs = ["export_test.go", "ssh_test.go", "transport_test.go"],
        args = ["-test.run=^TestSSHD$$"],
        data = ["//cmd/coord:coord", "@herdr_linux_amd64//file"],
        embed = ["//internal/transport"],
        env = {
            "NOCLIP_COORD_BIN": "$(rootpath //cmd/coord:coord)",
            "NOCLIP_HERDR_BIN": "$(rootpath @herdr_linux_amd64//file)",
        },
        tags = ["ssh"],
        deps = [
            "//internal/herdrsock",
            "//internal/proto",
            "//internal/testherdr",
        ],
    )
