import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readFileSync,
  readdirSync,
  realpathSync,
  writeFileSync,
} from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

import { sha256, verifyInstalled } from "./sync-upstream.mjs";

const projectRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const packageNames = ["data", "e2e-selectors", "i18n", "runtime", "scenes", "schema", "ui"];

/** Retains Grafana licenses and reviewed extraction metadata with the browser artifact. */
export function packageProvenance(
  root = projectRoot,
  destination = path.join(root, "dist"),
  nodeModules = path.join(root, "node_modules"),
) {
  if (!existsSync(path.join(destination, "index.html")))
    throw new Error("Build the browser artifact before packaging provenance");
  const manifest = JSON.parse(readFileSync(path.join(root, "upstream/manifest.json"), "utf8"));
  const dependencies = JSON.parse(
    readFileSync(path.join(root, "package.json"), "utf8"),
  ).dependencies;
  const linkedPackage = path.join(nodeModules, "new-api-native-grafana-dashboard/package.json");
  const nativeRequire = existsSync(linkedPackage)
    ? createRequire(realpathSync(linkedPackage))
    : undefined;
  const vendor = path.join(root, manifest.output);
  if (!existsSync(vendor)) throw new Error("Pinned upstream source is missing");
  verifyInstalled(vendor, { manifest, root });
  const lock = JSON.parse(readFileSync(path.join(vendor, ".upstream-lock.json"), "utf8"));
  const files = [];
  const retain = (source, target) => {
    mkdirSync(path.dirname(path.join(destination, target)), { recursive: true });
    copyFileSync(source, path.join(destination, target));
    files.push({ file: target, sha256: sha256(readFileSync(source)) });
  };

  for (const name of ["LICENSE", "LICENSING.md", "NOTICE", "NOTICE.md"]) {
    if (existsSync(path.join(vendor, name)))
      retain(path.join(vendor, name), `licenses/grafana/source/${name}`);
  }
  const packages = [];
  for (const suffix of packageNames) {
    const directory = nativeRequire
      ? path.dirname(nativeRequire.resolve(`@grafana/${suffix}/package.json`))
      : path.join(nodeModules, "@grafana", suffix);
    const metadata = JSON.parse(readFileSync(path.join(directory, "package.json"), "utf8"));
    const expectedVersion =
      suffix === "scenes" ? dependencies?.["@grafana/scenes"] : manifest.ref.replace(/^v/, "");
    if (metadata.name !== `@grafana/${suffix}` || metadata.version !== expectedVersion) {
      throw new Error(`Grafana package does not match the pinned release: @grafana/${suffix}`);
    }
    if (metadata.license !== "Apache-2.0")
      throw new Error(`Review changed package licensing: ${metadata.name}`);
    const notices = readdirSync(directory).filter((name) =>
      /^(?:LICENSE|NOTICE|COPYING)(?:[._-].*)?$/i.test(name),
    );
    if (!notices.length) throw new Error(`No license file found for ${metadata.name}`);
    for (const name of notices) {
      const original = path.join(vendor, "packages", `grafana-${suffix}`, name);
      if (
        existsSync(original) &&
        !readFileSync(original).equals(readFileSync(path.join(directory, name)))
      ) {
        throw new Error(
          `Installed package notice differs from the pinned upstream: ${metadata.name}/${name}`,
        );
      }
      retain(path.join(directory, name), `licenses/grafana/packages/${suffix}/${name}`);
    }
    packages.push({
      name: metadata.name,
      version: metadata.version,
      license: metadata.license,
      files: notices.map((name) => `licenses/grafana/packages/${suffix}/${name}`),
    });
  }
  retain(path.join(root, "upstream/manifest.json"), "upstream/manifest.json");
  retain(path.join(vendor, ".upstream-lock.json"), "upstream/source-lock.json");
  for (const filename of manifest.patches ?? [])
    retain(path.join(root, filename), `upstream/${filename}`);
  const translationCoverage = path.join(root, "locales/coverage.json");
  if (existsSync(translationCoverage)) {
    const coverage = JSON.parse(readFileSync(translationCoverage, "utf8"));
    if (coverage.upstream.commit !== manifest.commit)
      throw new Error("Native translation source version does not match the pinned release");
    for (const [name, version] of Object.entries(coverage.packages)) {
      if (!packages.some((entry) => entry.name === name && entry.version === version))
        throw new Error(`Native translation package version mismatch: ${name}`);
    }
    retain(translationCoverage, "upstream/translation-coverage.json");
    for (const [language, info] of Object.entries(coverage.coverage)) {
      const filename = path.join(root, "locales", language, "grafana.json");
      if (sha256(readFileSync(filename)) !== info.sha256)
        throw new Error(`Native translation artifact changed without regeneration: ${language}`);
      retain(filename, `public/locales/${language}/grafana.json`);
    }
  }

  // Required source-only icons must already be emitted by both builds, including API/dev builds.
  for (const filename of Object.keys(lock.files)) {
    if (!filename.startsWith("public/img/icons/") || !filename.endsWith(".svg")) continue;
    const target = filename.replace("public/img/icons/", "public/build/img/icons/");
    const output = path.join(destination, target);
    if (
      !existsSync(output) ||
      !readFileSync(output).equals(readFileSync(path.join(vendor, filename)))
    )
      throw new Error(`Build did not emit the pinned native icon: ${target}`);
    files.push({ file: target, sha256: sha256(readFileSync(output)) });
  }

  const provenance = {
    schemaVersion: 1,
    generatedAt: new Date().toISOString(),
    source: {
      repository: manifest.repository,
      ref: manifest.ref,
      commit: manifest.commit,
      license: "AGPL-3.0-only",
      licensingExceptions: "licenses/grafana/source/LICENSING.md",
    },
    packages,
    sourceLock: "upstream/source-lock.json",
    patches: lock.patches,
    adapters: (manifest.adapters ?? []).map((adapter) => ({
      ...adapter,
      implementationSha256: sha256(readFileSync(path.join(root, adapter.target))),
    })),
    translations: existsSync(translationCoverage)
      ? "upstream/translation-coverage.json"
      : undefined,
    hostBuildInputs: [
      "package.json",
      "bun.lock",
      "build-options.ts",
      "src/entry.ts",
      "src/entry.d.ts",
      "rsbuild.config.ts",
      "scripts/package-provenance.mjs",
      "scripts/add-missing-keys.mjs",
      "scripts/native-vietnamese.mjs",
      "scripts/native-official-supplements.mjs",
      "scripts/native-translation-sources.mjs",
      "scripts/translation-inventory.mjs",
    ]
      .filter((file) => existsSync(path.join(root, file)))
      .map((file) => ({ file, sha256: sha256(readFileSync(path.join(root, file))) })),
    files,
    scope:
      "Grafana source, packages, extraction patches and host adapter fingerprints. Bundler-generated third-party notices remain with their JavaScript files. This metadata is not a complete corresponding-source archive.",
  };
  writeFileSync(
    path.join(destination, "upstream-provenance.json"),
    `${JSON.stringify(provenance, null, 2)}\n`,
  );
  return provenance;
}

if (process.argv[1] && import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href) {
  try {
    const args = process.argv.slice(2);
    let destination = path.join(projectRoot, "dist");
    let nodeModules = path.join(projectRoot, "node_modules");
    for (let index = 0; index < args.length; index += 2) {
      if (!args[index + 1] || !["--output", "--node-modules"].includes(args[index])) {
        throw new Error(
          "Usage: package-provenance.mjs [--output <browser artifact>] [--node-modules <resolved dependency directory>]",
        );
      }
      if (args[index] === "--output") destination = path.resolve(args[index + 1]);
      else nodeModules = path.resolve(args[index + 1]);
    }
    const provenance = packageProvenance(projectRoot, destination, nodeModules);
    console.log(
      `Packaged Grafana ${provenance.source.ref} licenses, source lock, patches and ${provenance.packages.length} package notices`,
    );
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = 1;
  }
}
