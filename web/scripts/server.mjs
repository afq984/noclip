import { createHash } from "node:crypto";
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
  // The preview's uploads: the mock hub in the page gives the address, the bytes land here.
  const blobs = new Map();
  const server = createServer(async (req, res) => {
    res.setHeader("Content-Security-Policy", csp);
    try {
      const id =
        preview && /^\/v1\/blob\/(blb_[a-z2-7]{16})(\?|$)/.exec(req.url)?.[1];
      if (id && req.method === "PUT") return await keep(blobs, id, req, res);
      // An unknown one is left to what follows, for the tests that answer for it themselves.
      if (id && blobs.has(id)) return send(blobs.get(id), req, res);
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
/** What the preview makes of an upload, as a hub does: a picture by its first bytes, else
 * UTF-8 text, else nothing it takes. */
function kindOf(body) {
  const head = (from, to) => body.subarray(from, to).toString("latin1");
  if (head(0, 4) === "\x89PNG" && body.length > 24)
    return {
      media: "image/png",
      width: body.readUInt32BE(16),
      height: body.readUInt32BE(20),
    };
  if (head(0, 4) === "GIF8" && body.length > 10)
    return {
      media: "image/gif",
      width: body.readUInt16LE(6),
      height: body.readUInt16LE(8),
    };
  if (head(0, 3) === "\xff\xd8\xff") return { media: "image/jpeg" };
  if (head(0, 4) === "RIFF" && head(8, 12) === "WEBP")
    return { media: "image/webp" };
  if (body.includes(0)) return;
  try {
    new TextDecoder("utf-8", { fatal: true }).decode(body);
    return { media: "text/plain" };
  } catch {
    return;
  }
}
async function keep(blobs, id, req, res) {
  const parts = [];
  for await (const part of req) parts.push(part);
  const body = Buffer.concat(parts);
  const kind = kindOf(body);
  const json = { "Content-Type": "application/json" };
  if (!kind)
    return res.writeHead(400, json).end(JSON.stringify({ code: "bad_type" }));
  blobs.set(id, { body, ...kind });
  const sha256 = createHash("sha256").update(body).digest("hex");
  res
    .writeHead(201, json)
    .end(JSON.stringify({ blob: id, bytes: body.length, sha256, ...kind }));
}
function send({ body, media, width, height }, req, res) {
  res
    .writeHead(200, {
      "Content-Type": media,
      "Cache-Control": "no-store",
      "X-Blob": "kept",
      ...(width ? { "X-Width": width, "X-Height": height } : {}),
    })
    .end(req.method === "HEAD" ? undefined : body);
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
