import { appPath } from "./paths.mjs";
import { build } from "esbuild";
import { cp, mkdir, readFile, writeFile, rm, stat } from "node:fs/promises";
import { resolve, relative } from "node:path";
import { createHash } from "node:crypto";
const app = appPath(process.env.APP_DIR ?? process.argv[2] ?? "lit");
if (
  !relative(process.cwd(), app) ||
  relative(process.cwd(), app).startsWith("..")
)
  throw Error("APP_DIR must be an app under web/");
let html = await readFile(resolve(app, "index.html"), "utf8");
if (html.split("<!-- APP -->").length !== 2)
  throw Error("index.html must contain exactly one <!-- APP --> placeholder");
await rm(resolve(app, "dist"), { recursive: true, force: true });
await mkdir(resolve(app, "dist"), { recursive: true });
const result = await build({
  entryPoints: [resolve(app, "main.ts")],
  outdir: resolve(app, "dist/assets"),
  bundle: true,
  minify: true,
  format: "esm",
  target: "es2023",
  metafile: true,
  entryNames: "app-[hash]",
  loader: { ".css": "css" },
});
const entries = Object.entries(result.metafile.outputs);
const js = entries.find(([, v]) => v.entryPoint)?.[0];
const css = entries.find(([k]) => k.endsWith(".css"))?.[0];
html = html.replace(
  "<!-- APP -->",
  `${css ? `<link rel="stylesheet" href="/assets/${css.split("/").at(-1)}">` : ""}<script type="module" src="/assets/${js.split("/").at(-1)}"></script>`,
);
await writeFile(resolve(app, "dist/index.html"), html);
await writeFile(
  resolve(app, "dist/meta.json"),
  JSON.stringify(result.metafile),
);
await cp("shared/fixtures", resolve(app, "dist/fixtures"), { recursive: true });

if (
  await stat(resolve(app, "public")).then(
    (s) => s.isDirectory(),
    () => false,
  )
)
  await cp(resolve(app, "public"), resolve(app, "dist"), { recursive: true });

// The worker is an external same-origin script for the hub's script-src 'self' CSP.
// Its cache version covers the HTML and immutable output names of this shell build.
const shellAssets = ["/", ...entries.map(([name]) => `/assets/${name.split("/").at(-1)}`)];
await build({
  entryPoints: ["client/sw.ts"], outfile: resolve(app, "dist/sw.js"),
  bundle: true, minify: true, format: "iife", target: "es2023",
  define: {
    __SHELL_ASSETS__: JSON.stringify(shellAssets),
    __SHELL_VERSION__: JSON.stringify(createHash("sha256").update(html + JSON.stringify(shellAssets)).digest("hex").slice(0, 16)),
  },
});
