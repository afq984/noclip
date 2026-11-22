import { resolve, relative, dirname } from "node:path";
import { fileURLToPath } from "node:url";
export const webRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
export function appPath(value = process.env.APP_DIR ?? "lit") {
  const path = resolve(
    value.startsWith("web/") ? dirname(webRoot) : webRoot,
    value,
  );
  const rel = relative(webRoot, path);
  if (!rel || rel === ".." || rel.startsWith("../"))
    throw Error("APP_DIR must be under web/");
  return path;
}
