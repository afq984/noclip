import { createServer } from "node:http";
import { readFile, stat, realpath } from "node:fs/promises";
import { resolve, extname, relative, sep } from "node:path";
import { pathToFileURL } from "node:url";
// The boxes preview's opt-in: only this server, asked for it, adds the tag.
const previewTag = '<meta name="noclip-preview" content="boxes" />';
export async function serve(directory, port = 0, { preview = false } = {}) {
  const root = await realpath(directory);
  const csp = (
    await readFile(
      new URL("../../internal/hub/api/csp.txt", import.meta.url),
      "utf8",
    )
  ).trim();
  const server = createServer(async (req, res) => {
    res.setHeader("Content-Security-Policy", csp);
    try {
      const path = resolve(
        root,
        `.${decodeURIComponent(new URL(req.url, "http://localhost").pathname)}`,
      );
      if (relative(root, path).split(sep).includes(".."))
        throw Error("outside root");
      let file = path;
      try {
        if (!(await stat(file)).isFile()) file = resolve(root, "index.html");
      } catch {
        if (extname(file)) {
          res.writeHead(404).end();
          return;
        }
        file = resolve(root, "index.html");
      }
      const real = await realpath(file);
      if (relative(root, real).split(sep).includes(".."))
        throw Error("outside root");
      let body = await readFile(real);
      if (preview && extname(real) === ".html")
        body = body.toString().replace("</head>", `${previewTag}</head>`);
      res
        .writeHead(200, {
          "Content-Type":
            {
              ".html": "text/html",
              ".js": "text/javascript",
              ".css": "text/css",
              ".json": "application/json",
              ".svg": "image/svg+xml",
              ".woff2": "font/woff2",
            }[extname(real)] ?? "application/octet-stream",
          "Cache-Control": "no-store",
        })
        .end(body);
    } catch {
      res.writeHead(400).end();
    }
  });
  await new Promise((yes, no) => {
    server.once("error", no);
    server.listen(port, "127.0.0.1", yes);
  });
  return {
    url: `http://127.0.0.1:${server.address().port}`,
    close: () =>
      new Promise((yes, no) => server.close((e) => (e ? no(e) : yes()))),
  };
}
// Serve the boxes preview by hand: node web/scripts/server.mjs --preview DIR [PORT]
if (
  process.argv[1] &&
  import.meta.url === pathToFileURL(process.argv[1]).href &&
  process.argv[2] === "--preview"
) {
  const { url } = await serve(process.argv[3], Number(process.argv[4] ?? 0), {
    preview: true,
  });
  console.log(`${url}/?mock=1&scenario=boxes`);
}
