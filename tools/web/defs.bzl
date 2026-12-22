"""Run the existing frontend scripts with the same isolated Bazel environment."""

load("@aspect_rules_js//js:defs.bzl", "js_test")

def web_test(name, mode, dist = None, hub = None, lit_dist = None, shard_count = None, cpus = None):
    data = ["//web:sources", "//web:node_modules"]
    env = {"JS_BINARY__PATCH_NODE_FS": "0"}
    if mode in ["acceptance", "keys", "server"]:
        data += ["//internal/hub/api:csp"]
    if mode == "unit":
        data += ["//web/client:signature_verifier"]
        env["NOCLIP_SIGNATURE_VERIFIER"] = "$(rootpath //web/client:signature_verifier)"
    if dist:
        data += [dist, "@chromium_linux_amd64//:files"]
        env["NOCLIP_WEB_DIST"] = "$(rootpath %s)" % dist
        env["NOCLIP_CHROMIUM_BIN"] = "$(rootpath @chromium_linux_amd64//:chrome)"
        data += ["@chromium_linux_amd64//:chrome"]
    if hub:
        data += [hub]
        env["NOCLIP_BIN"] = "$(rootpath %s)" % hub
    if lit_dist:
        data += [lit_dist]
        env["NOCLIP_LIT_DIST"] = "$(rootpath %s)" % lit_dist
    js_test(
        name = name,
        entry_point = "//tools/web:run_script",
        args = [mode, "lit"],
        data = data,
        env = env,
        expand_env = True,
        include_types = True,
        include_transitive_types = True,
        no_copy_to_bin = ["@chromium_linux_amd64//:files"] if dist else [],
        # cpus is the number of browsers a shard runs at once, so Bazel doesn't run other
        # tests on the CPUs they use.
        tags = (["browser"] if dist else []) + (["cpu:%d" % cpus] if cpus else []),
        # Each shard is its own run of tools/web/run.mjs, with its own server, directories and
        # time limit.
        shard_count = shard_count,
        size = "medium" if dist else "small",
        # The limit is for one shard.
        timeout = "long" if mode in ["acceptance", "keys"] else None,
    )
