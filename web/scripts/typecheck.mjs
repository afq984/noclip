import { appPath } from "./paths.mjs";
import { spawnSync } from "node:child_process";
import { resolve, relative } from "node:path";
import { writeFileSync, mkdtempSync, rmSync, existsSync } from "node:fs";
const app = appPath(process.env.APP_DIR ?? process.argv[2] ?? "lit");
if (relative(process.cwd(), app).startsWith(".."))
  throw Error("APP_DIR must be under web/");
const dir = mkdtempSync(resolve(".typecheck-"));
try {
  writeFileSync(
    resolve(dir, "tsconfig.json"),
    JSON.stringify({
      extends: existsSync(resolve(app, "tsconfig.json"))
        ? resolve(app, "tsconfig.json")
        : "../tsconfig.json",
      compilerOptions: { types: ["node"], strict: true, noEmit: true },
      include: [
        "../shared/**/*.ts",
        "../client/**/*.ts",
        "../acceptance/**/*.ts",
        "../playwright.config.ts",
        `${app}/**/*.ts`,
        `${app}/**/*.tsx`,
      ],
      exclude: [`${app}/dist`, `${app}/node_modules`],
    }),
  );
  const r = spawnSync(
    resolve("node_modules/.bin/tsgo"),
    ["--noEmit", "-p", resolve(dir, "tsconfig.json")],
    { stdio: "inherit" },
  );
  process.exitCode = r.status ?? 1;
  if (app.endsWith("/lit")) {
    const analyzer = spawnSync(
      process.execPath,
      [
        resolve("node_modules/lit-analyzer/cli.js"),
        "**/*.ts",
        "--strict",
        "--rules.no-unknown-event",
        "error",
        "--maxWarnings",
        "0",
      ],
      { cwd: app, stdio: "inherit" },
    );
    if (analyzer.status !== 0) process.exitCode = analyzer.status ?? 1;
  }
  const formatting = spawnSync(
    process.execPath,
    [
      resolve("node_modules/prettier/bin/prettier.cjs"),
      "--check",
      "lit/**/*.{ts,css,html,json}",
      "acceptance/*.ts",
      "shared/recovery.ts",
      "scripts/typecheck.mjs",
    ],
    { stdio: "inherit" },
  );
  if (formatting.status !== 0) process.exitCode = formatting.status ?? 1;
} finally {
  rmSync(dir, { recursive: true, force: true });
}
