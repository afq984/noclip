import { appPath } from "./paths.mjs";
import { build } from "esbuild";
import { cp, mkdir, readFile, readdir, writeFile, rm, stat } from "node:fs/promises";
import { extname, resolve, relative } from "node:path";
import { createHash } from "node:crypto";
import { brotliCompressSync, constants, gzipSync } from "node:zlib";
const app = appPath(process.env.APP_DIR ?? process.argv[2] ?? "lit");
const dist = resolve(app, "dist");
if (
  !relative(process.cwd(), app) ||
  relative(process.cwd(), app).startsWith("..")
)
  throw Error("APP_DIR must be an app under web/");
let html = await readFile(resolve(app, "index.html"), "utf8");
if (html.split("<!-- APP -->").length !== 2)
  throw Error("index.html must contain exactly one <!-- APP --> placeholder");
await rm(dist, { recursive: true, force: true });
await mkdir(dist, { recursive: true });
const options = {
  outdir: resolve(dist, "assets"),
  bundle: true,
  minify: true,
  format: "esm",
  target: "es2023",
  metafile: true,
  // Keep Bazel output-base paths out of both [hash] and meta.json.
  preserveSymlinks: true,
  loader: { ".css": "css", ".woff2": "file" },
};
// The simulated hub, which only `?mock=1` loads. It is built apart: esbuild's splitting would
// move what it shares with the app into a chunk that every load fetches.
const mock = await build({
  ...options,
  entryPoints: ["shared/mockhub.ts"],
  entryNames: "mock-[hash]",
});
const mockURL = `/assets/${Object.keys(mock.metafile.outputs)[0].split("/").at(-1)}`;
const result = await build({
  ...options,
  entryPoints: [resolve(app, "main.ts")],
  entryNames: "app-[hash]",
  plugins: [{
    name: "mock-apart",
    setup(b) {
      b.onResolve({ filter: /\/shared\/mockhub\.ts$/ }, ({ kind }) =>
        kind === "dynamic-import" ? { path: mockURL, external: true } : undefined,
      );
    },
  }],
});
const entries = Object.entries(result.metafile.outputs);
const js = entries.find(([, v]) => v.entryPoint)?.[0];
const css = entries.find(([k]) => k.endsWith(".css"))?.[0];
html = html.replace(
  "<!-- APP -->",
  `${css ? `<link rel="stylesheet" href="/assets/${css.split("/").at(-1)}">` : ""}<script type="module" src="/assets/${js.split("/").at(-1)}"></script>`,
);
await writeFile(resolve(dist, "index.html"), html);
await writeFile(
  resolve(dist, "meta.json"),
  JSON.stringify({
    inputs: { ...mock.metafile.inputs, ...result.metafile.inputs },
    outputs: { ...mock.metafile.outputs, ...result.metafile.outputs },
  }),
);

if (
  await stat(resolve(app, "public")).then(
    (s) => s.isDirectory(),
    () => false,
  )
)
  await cp(resolve(app, "public"), dist, { recursive: true });

// The worker is an external same-origin script for the hub's script-src 'self' CSP.
// Its cache version covers the HTML and immutable output names of this shell build.
const shellAssets = ["/", ...entries.map(([name]) => `/assets/${name.split("/").at(-1)}`)];
await build({
  entryPoints: ["client/sw.ts"], outfile: resolve(dist, "sw.js"),
  bundle: true, minify: true, format: "iife", target: "es2023",
  define: {
    __SHELL_ASSETS__: JSON.stringify(shellAssets),
    __SHELL_VERSION__: JSON.stringify(createHash("sha256").update(html + JSON.stringify(shellAssets)).digest("hex").slice(0, 16)),
  },
});

// The hub negotiates these siblings. Node's gzip header has no timestamp or filename.
const textExtensions = new Set([".html", ".js", ".css", ".webmanifest", ".svg"]);
for (const entry of await readdir(dist, { recursive: true, withFileTypes: true })) {
  if (!entry.isFile() || !textExtensions.has(extname(entry.name))) continue;
  const file = resolve(entry.parentPath, entry.name);
  const bytes = await readFile(file);
  await writeFile(`${file}.gz`, gzipSync(bytes, { level: 6 }));
  await writeFile(`${file}.br`, brotliCompressSync(bytes, {
    params: {
      [constants.BROTLI_PARAM_MODE]: constants.BROTLI_MODE_TEXT,
      [constants.BROTLI_PARAM_QUALITY]: 9,
    },
  }));
}

await cp("shared/fixtures", resolve(dist, "fixtures"), { recursive: true });
