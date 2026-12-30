"""Put the production dependency graph's Go sources in the test runfiles."""

_Sources = provider(fields = ["files"])

def _collect(target, ctx):
    if ctx.rule.kind != "go_library":
        return [_Sources(files = depset())]
    return [_Sources(files = depset(
        direct = ctx.rule.files.srcs,
        transitive = [dep[_Sources].files for dep in ctx.rule.attr.deps],
    ))]

_sources = aspect(implementation = _collect, attr_aspects = ["deps"])

def _dependency_sources(ctx):
    return [DefaultInfo(files = depset(transitive = [dep[_Sources].files for dep in ctx.attr.roots]))]

dependency_sources = rule(
    implementation = _dependency_sources,
    attrs = {"roots": attr.label_list(aspects = [_sources])},
)
