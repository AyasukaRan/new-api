import { execFileSync } from "node:child_process";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

import { analyzeUpstream, installUpstream, sha256, verifyInstalled } from "./sync-upstream.mjs";

const projectRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const corePackages = ["data", "e2e-selectors", "i18n", "runtime", "schema", "ui"];
const git = (source, ...args) =>
  execFileSync("git", ["-C", source, ...args], { maxBuffer: 64 * 1024 * 1024 });
const writeJSON = (filename, value) =>
  writeFileSync(filename, `${JSON.stringify(value, null, 2)}\n`);

/** Produces review artifacts only. It never replaces the active manifest, package lock, vendor tree, or database. */
export function prepareUpgrade({ root = projectRoot, source, fromSource, ref, commit, output }) {
  if (!/^v\d+\.\d+\.\d+$/.test(ref) || !/^[0-9a-f]{40}$/.test(commit))
    throw new Error("Expected an exact release tag and 40-character commit");
  const destination = path.resolve(output);
  if (destination === path.resolve(root) || existsSync(destination))
    throw new Error("Candidate output must be a new directory");
  const relativeOutput = path.relative(path.resolve(root), destination);
  if (
    !relativeOutput.startsWith(`..${path.sep}`) &&
    !path.isAbsolute(relativeOutput) &&
    !relativeOutput.startsWith(`.state${path.sep}`)
  ) {
    throw new Error("A candidate inside the project must be kept under .state");
  }
  const targetCommit = git(source, "rev-parse", `${ref}^{commit}`).toString().trim();
  if (targetCommit !== commit) throw new Error(`Release tag does not match pinned commit: ${ref}`);

  const current = JSON.parse(readFileSync(path.join(root, "upstream/manifest.json"), "utf8"));
  const currentVendor = path.join(root, current.output);
  if (!existsSync(currentVendor))
    throw new Error("Synchronize and verify the baseline before preparing an upgrade");
  verifyInstalled(currentVendor, { manifest: current, root });
  const baseline = analyzeUpstream(fromSource, current, root);
  const currentLock = JSON.parse(
    readFileSync(path.join(currentVendor, ".upstream-lock.json"), "utf8"),
  );
  const target = structuredClone(current);
  target.ref = ref;
  target.commit = commit;

  const adapterChanges = [];
  for (const adapter of target.adapters ?? []) {
    const nextHash = sha256(git(source, "cat-file", "blob", `${commit}:${adapter.source}`));
    if (nextHash !== adapter.sha256)
      adapterChanges.push({
        source: adapter.source,
        target: adapter.target,
        before: adapter.sha256,
        after: nextHash,
      });
    adapter.sha256 = nextHash;
  }

  const packageJSON = JSON.parse(readFileSync(path.join(root, "package.json"), "utf8"));
  const packageChanges = [];
  for (const suffix of corePackages) {
    const name = `@grafana/${suffix}`;
    if (!packageJSON.dependencies?.[name]) continue;
    const upstream = JSON.parse(
      git(
        source,
        "cat-file",
        "blob",
        `${commit}:packages/grafana-${suffix}/package.json`,
      ).toString(),
    );
    if (upstream.name !== name || upstream.version !== ref.slice(1))
      throw new Error(`Core package version does not match release: ${name}`);
    packageChanges.push({ name, before: packageJSON.dependencies[name], after: upstream.version });
    packageJSON.dependencies[name] = upstream.version;
  }

  mkdirSync(path.join(destination, "upstream"), { recursive: true });
  for (const filename of current.patches ?? []) {
    mkdirSync(path.dirname(path.join(destination, filename)), { recursive: true });
    copyFileSync(path.join(root, filename), path.join(destination, filename));
  }
  writeJSON(path.join(destination, "upstream/manifest.json"), target);
  writeJSON(path.join(destination, "package.json"), packageJSON);
  const dependencyLock = path.join(root, "bun.lock");
  if (existsSync(dependencyLock)) {
    copyFileSync(dependencyLock, path.join(destination, "baseline.bun.lock"));
    // Bun updates the changed Grafana constraints while preserving other resolved dependencies.
    // This is a seed for a new install, not a claim that the target release has already been resolved.
    copyFileSync(dependencyLock, path.join(destination, "bun.lock"));
  }

  const review = {
    schemaVersion: 1,
    baseline: {
      ref: current.ref,
      commit: current.commit,
      lockSha256: sha256(readFileSync(path.join(currentVendor, ".upstream-lock.json"))),
    },
    candidate: { ref, commit },
    packages: packageChanges,
    independentPackages: Object.fromEntries(
      Object.entries(packageJSON.dependencies ?? {}).filter(
        ([name]) =>
          name.startsWith("@grafana/") &&
          !corePackages.some((suffix) => name === `@grafana/${suffix}`),
      ),
    ),
    dependencyLock: existsSync(dependencyLock)
      ? { status: "baseline-seed-requires-install", sha256: sha256(readFileSync(dependencyLock)) }
      : { status: "requires-install" },
    adapterChanges,
    patchCompatibility: "pending",
    sourceChanges: [],
    requiresReview: true,
    validationRequired: [
      "dependency install with a new Bun lock",
      "regenerate and check all seven native language packs against actual npm UI/Scenes/Data import closure",
      "typecheck and build",
      "native editor/render/save with non-empty data assertions",
      "authorization",
      "SSE reconnect and cancellation",
      "isolated program and database snapshot/restore",
    ],
  };
  let next;
  try {
    next = analyzeUpstream(source, target, destination);
    review.patchCompatibility = "clean";
    review.fileCount = next.report.fileCount;
    review.unresolved = next.report.unresolved;
    review.unreviewedDynamic = next.report.unreviewedDynamic;
    writeJSON(path.join(destination, "upstream/dependency-report.json"), next.report);
  } catch (error) {
    review.patchCompatibility = "conflict";
    review.error = error instanceof Error ? error.message : String(error);
    writeJSON(path.join(destination, "upstream/review.json"), review);
    return { destination, review };
  }

  const nextFiles = new Set([
    ...next.report.files,
    ...next.report.adapters.map((adapter) => adapter.source),
  ]);
  const allFiles = new Set([...Object.keys(currentLock.files), ...nextFiles]);
  const comparison = mkdtempSync(path.join(tmpdir(), "grafana-release-diff-"));
  let sourceDiff = "";
  try {
    for (const filename of [...allFiles].sort()) {
      const before = currentLock.files[filename]?.upstream ?? null;
      const after = nextFiles.has(filename) ? sha256(next.read(filename)) : null;
      if (before === after) continue;
      review.sourceChanges.push({
        file: filename,
        before,
        after,
        kind: before === null ? "added" : after === null ? "removed" : "modified",
      });
      const left = `before/${filename}`;
      const right = `after/${filename}`;
      mkdirSync(path.dirname(path.join(comparison, left)), { recursive: true });
      mkdirSync(path.dirname(path.join(comparison, right)), { recursive: true });
      writeFileSync(path.join(comparison, left), before === null ? "" : baseline.read(filename));
      writeFileSync(path.join(comparison, right), after === null ? "" : next.read(filename));
      let diff;
      try {
        diff = execFileSync("git", ["diff", "--no-index", "--", left, right], {
          cwd: comparison,
          maxBuffer: 64 * 1024 * 1024,
        });
      } catch (error) {
        if (error.status !== 1 || !error.stdout) throw error;
        diff = error.stdout;
      }
      sourceDiff += diff.toString().replaceAll("a/before/", "a/").replaceAll("b/after/", "b/");
    }
    writeFileSync(path.join(destination, "upstream/source-review.diff"), sourceDiff);
  } finally {
    rmSync(comparison, { recursive: true, force: true });
  }

  if (
    next.report.unresolved.length ||
    next.report.unreviewedDynamic.length ||
    next.report.fileCount > target.maxSourceFiles
  ) {
    review.error = "Dependency closure requires review before extraction";
  } else {
    installUpstream({ root: destination, manifest: target, ...next });
    review.candidateLockSha256 = sha256(
      readFileSync(path.join(destination, target.output, ".upstream-lock.json")),
    );
  }
  writeJSON(path.join(destination, "upstream/review.json"), review);
  return { destination, review };
}

if (process.argv[1] && import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href) {
  try {
    const args = process.argv.slice(2);
    const options = {};
    const names = {
      "--source": "source",
      "--from-source": "fromSource",
      "--ref": "ref",
      "--commit": "commit",
      "--output": "output",
    };
    for (let index = 0; index < args.length; index += 2) {
      if (!names[args[index]] || !args[index + 1])
        throw new Error(
          "Usage: prepare-upgrade.mjs --source <target checkout> --from-source <baseline checkout> --ref <vX.Y.Z> --commit <sha> --output <new directory>",
        );
      options[names[args[index]]] = args[index + 1];
    }
    if (Object.keys(options).length !== 5) throw new Error("All five options are required");
    const { destination, review } = prepareUpgrade(options);
    console.log(
      `Review candidate: ${destination}; patch compatibility: ${review.patchCompatibility}; adapter changes: ${review.adapterChanges.length}; source changes: ${review.sourceChanges.length}`,
    );
    if (review.error) process.exitCode = 1;
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
