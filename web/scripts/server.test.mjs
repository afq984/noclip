import { test } from "node:test";
import assert from "node:assert/strict";
import { mkdtemp, writeFile, symlink, rm, mkdir } from "node:fs/promises";
import { tmpdir } from "node:os";
import { resolve } from "node:path";
import { serve } from "./server.mjs";
test("static server provides SPA fallback, correct JSON MIME and refuses escaping symlinks", async () => {
  const dir = await mkdtemp(resolve(tmpdir(), "noclip-server-"));
  let server;
  try {
    await mkdir(resolve(dir, "app"));
    await writeFile(resolve(dir, "app/index.html"), "shell");
    await writeFile(resolve(dir, "app/events.json"), "[]");
    await writeFile(resolve(dir, "private"), "private");
    await symlink(resolve(dir, "private"), resolve(dir, "app/leak"));
    server = await serve(resolve(dir, "app"));
    assert.equal(
      await (await fetch(server.url + "/a/box:host/a-1")).text(),
      "shell",
    );
    assert.match(
      (await fetch(server.url + "/events.json")).headers.get("content-type"),
      /application\/json/,
    );
    assert.equal((await fetch(server.url + "/missing.js")).status, 404);
    assert.equal((await fetch(server.url + "/leak")).status, 400);
  } finally {
    await server?.close();
    await rm(dir, { recursive: true, force: true });
  }
});
test("only a preview server adds the boxes preview opt-in", async () => {
  const dir = await mkdtemp(resolve(tmpdir(), "noclip-server-"));
  let server;
  try {
    await writeFile(
      resolve(dir, "index.html"),
      "<html><head></head><body></body></html>",
    );
    const page = async (preview) => {
      server = await serve(dir, 0, { preview });
      const text = await (await fetch(server.url + "/a/box:host/a-1")).text();
      await server.close();
      server = undefined;
      return text;
    };
    assert.equal(await page(false), "<html><head></head><body></body></html>");
    assert.match(
      await page(true),
      /<meta name="noclip-preview" content="boxes" \/><\/head>/,
    );
  } finally {
    await server?.close();
    await rm(dir, { recursive: true, force: true });
  }
});
