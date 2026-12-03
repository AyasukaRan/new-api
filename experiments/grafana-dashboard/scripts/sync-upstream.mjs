import { createHash } from "node:crypto";
import { execFileSync } from "node:child_process";
import {
  existsSync,
  lstatSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  readdirSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import ts from "typescript";

const projectRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const extensions = ["", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".json", ".d.ts"];
const codeFile = /\.(?:[cm]?[jt]sx?)$/;
export const sha256 = (value) => createHash("sha256").update(value).digest("hex");
const git = (cwd, ...args) =>
  execFileSync("git", ["-C", cwd, ...args], { maxBuffer: 64 * 1024 * 1024 });

export function readImports(filename, text) {
  const imports = new Set();
  const dynamic = [];
  const source = ts.createSourceFile(filename, text, ts.ScriptTarget.Latest, true);
  const visit = (node) => {
    if ((ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) && node.moduleSpecifier) {
      if (ts.isStringLiteral(node.moduleSpecifier)) imports.add(node.moduleSpecifier.text);
    }
    if (
      ts.isImportTypeNode(node) &&
      ts.isLiteralTypeNode(node.argument) &&
      ts.isStringLiteral(node.argument.literal)
    ) {
      imports.add(node.argument.literal.text);
    }
    if (ts.isImportEqualsDeclaration(node) && ts.isExternalModuleReference(node.moduleReference)) {
      const expression = node.moduleReference.expression;
      if (expression && ts.isStringLiteral(expression)) imports.add(expression.text);
    }
    const isImportCall =
      ts.isCallExpression(node) && node.expression.kind === ts.SyntaxKind.ImportKeyword;
    const isRequire =
      ts.isCallExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === "require";
    if (isImportCall || isRequire) {
      const argument = node.arguments[0];
      if (
        argument &&
        (ts.isStringLiteral(argument) || ts.isNoSubstitutionTemplateLiteral(argument))
      ) {
        imports.add(argument.text);
      } else {
        const line = source.getLineAndCharacterOfPosition(node.getStart()).line + 1;
        dynamic.push({ file: filename, line, expression: node.getText(source) });
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return { imports: [...imports].sort(), dynamic };
}

function safeRelative(value) {
  if (
    typeof value !== "string" ||
    !value ||
    path.posix.isAbsolute(value) ||
    value.includes("\\") ||
    value.split("/").includes("..")
  ) {
    throw new Error(`Expected a repository-relative path: ${value}`);
  }
  return value;
}

function patchFiles(root, patches) {
  const filenames = new Set();
  for (const patch of patches) {
    const patchPath = path.join(root, safeRelative(patch));
    const stats = execFileSync("git", ["apply", "--recount", "--numstat", "-z", patchPath], {
      cwd: tmpdir(),
    }).toString();
    for (const entry of stats.split("\0").filter(Boolean)) {
      const filename = entry.split("\t").slice(2).join("\t");
      filenames.add(safeRelative(filename));
    }
  }
  return [...filenames];
}

function applyPatches(root, staging, patches) {
  for (const patch of patches) {
    const patchPath = path.join(root, safeRelative(patch));
    const options = {
      cwd: staging,
      env: { ...process.env, GIT_CEILING_DIRECTORIES: path.dirname(staging) },
    };
    execFileSync("git", ["apply", "--recount", "--check", patchPath], options);
    execFileSync("git", ["apply", "--recount", patchPath], options);
  }
}

export function analyzeUpstream(sourceDir, manifest, root = projectRoot) {
  if (manifest.schemaVersion !== 1 || !/^[a-f0-9]{40}$/.test(manifest.commit))
    throw new Error("Invalid upstream manifest");
  const head = git(sourceDir, "rev-parse", "HEAD").toString().trim();
  if (head !== manifest.commit)
    throw new Error(`Upstream HEAD mismatch: expected ${manifest.commit}, got ${head}`);
  const entries = new Map();
  for (const record of git(sourceDir, "ls-tree", "-rz", "--full-tree", manifest.commit)
    .toString()
    .split("\0")) {
    if (!record) continue;
    const tab = record.indexOf("\t");
    const [mode, kind, oid] = record.slice(0, tab).split(" ");
    entries.set(record.slice(tab + 1), { mode, kind, oid });
  }
  const buffers = new Map();
  const read = (filename) => {
    const entry = entries.get(filename);
    if (!entry || entry.kind !== "blob" || entry.mode === "120000")
      throw new Error(`Missing or non-regular upstream file: ${filename}`);
    if (!buffers.has(filename)) {
      const worktreeFile = path.join(sourceDir, filename);
      let content;
      if (existsSync(worktreeFile) && lstatSync(worktreeFile).isFile()) {
        const candidate = readFileSync(worktreeFile);
        const oid = createHash("sha1")
          .update(`blob ${candidate.length}\0`)
          .update(candidate)
          .digest("hex");
        if (oid === entry.oid) content = candidate;
      }
      buffers.set(filename, content ?? git(sourceDir, "cat-file", "blob", entry.oid));
    }
    return buffers.get(filename);
  };
  const resolveFile = (stem) => {
    for (const extension of extensions) if (entries.has(stem + extension)) return stem + extension;
    for (const extension of extensions.slice(1))
      if (entries.has(`${stem}/index${extension}`)) return `${stem}/index${extension}`;
    // TypeScript emits .js specifiers while the tracked implementation is .ts/.tsx.
    if (/\.[cm]?js$/.test(stem)) {
      const base = stem.replace(/\.[cm]?js$/, "");
      for (const extension of [".ts", ".tsx", ".mts", ".cts"])
        if (entries.has(base + extension)) return base + extension;
    }
    return null;
  };
  const adapters = new Map(
    (manifest.adapters ?? []).map((adapter) => [safeRelative(adapter.source), adapter]),
  );
  const files = new Set();
  const external = new Map();
  const boundaries = new Map();
  const unresolved = [];
  const dynamic = [];
  const queue = [...manifest.entrypoints, ...manifest.include];
  const patchedBuffers = new Map();
  if (manifest.patches?.length) {
    const staging = mkdtempSync(path.join(tmpdir(), "grafana-inspect-"));
    try {
      const filenames = patchFiles(root, manifest.patches);
      for (const filename of filenames) {
        mkdirSync(path.dirname(path.join(staging, filename)), { recursive: true });
        writeFileSync(path.join(staging, filename), read(filename));
      }
      applyPatches(root, staging, manifest.patches);
      for (const filename of filenames)
        patchedBuffers.set(filename, readFileSync(path.join(staging, filename)));
      queue.push(...filenames);
    } finally {
      rmSync(staging, { recursive: true, force: true });
    }
  }
  for (const filename of manifest.optionalInclude ?? [])
    if (entries.has(filename)) queue.push(filename);
  while (queue.length) {
    const filename = safeRelative(queue.shift());
    if (files.has(filename)) continue;
    if (
      (manifest.excludedSourcePrefixes ?? []).some((prefix) =>
        filename.startsWith(safeRelative(prefix)),
      )
    ) {
      throw new Error(
        `Excluded upstream capability re-entered the dependency closure: ${filename}`,
      );
    }
    const content = patchedBuffers.get(filename) ?? read(filename);
    files.add(filename);
    if (!codeFile.test(filename)) continue;
    const parsed = readImports(filename, content.toString());
    dynamic.push(...parsed.dynamic);
    for (const specifier of parsed.imports) {
      const cleanSpecifier = specifier.split("?")[0];
      const isRelative = cleanSpecifier.startsWith(".");
      const stem = isRelative
        ? path.posix.normalize(path.posix.join(path.posix.dirname(filename), cleanSpecifier))
        : `public/${cleanSpecifier}`;
      const resolved = resolveFile(stem);
      if (resolved) {
        const adapter = adapters.get(resolved);
        if (adapter) {
          safeRelative(adapter.target);
          const hash = sha256(read(resolved));
          const boundary = boundaries.get(resolved) ?? {
            source: resolved,
            target: adapter.target,
            sha256: hash,
            imports: [],
          };
          boundary.imports.push({ file: filename, specifier });
          boundaries.set(resolved, boundary);
          if (adapter.sha256 !== hash)
            unresolved.push({
              file: filename,
              specifier,
              reason: "Adapter source hash requires review",
              source: resolved,
              sha256: hash,
            });
        } else {
          queue.push(resolved);
        }
      } else if (
        isRelative ||
        cleanSpecifier.startsWith("app/") ||
        cleanSpecifier.startsWith("public/")
      ) {
        unresolved.push({ file: filename, specifier, reason: "Unresolved upstream import" });
      } else {
        const importers = external.get(specifier) ?? new Set();
        importers.add(filename);
        external.set(specifier, importers);
      }
    }
  }
  const packageJson = JSON.parse(read("package.json").toString());
  const dependencies = { ...packageJson.devDependencies, ...packageJson.dependencies };
  const packages = [...external]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([specifier, importers]) => {
      const name = specifier.startsWith("@")
        ? specifier.split("/").slice(0, 2).join("/")
        : specifier.split("/")[0];
      if ((manifest.excludedPackages ?? []).includes(name))
        throw new Error(`Excluded upstream dependency re-entered the closure: ${specifier}`);
      return {
        specifier,
        package: name,
        upstreamVersion: dependencies[name] ?? null,
        importers: [...importers].sort(),
      };
    });
  const unreviewedDynamic = dynamic.filter(
    (item) =>
      !(manifest.allowedDynamicImports ?? []).some(
        (allowed) =>
          allowed.file === item.file && allowed.expression === item.expression && allowed.reason,
      ),
  );
  const report = {
    repository: manifest.repository,
    ref: manifest.ref,
    commit: manifest.commit,
    entrypoints: manifest.entrypoints,
    fileCount: files.size,
    files: [...files].sort(),
    adapters: [...boundaries.values()].sort((a, b) => a.source.localeCompare(b.source)),
    packages,
    unresolved,
    dynamic,
    unreviewedDynamic,
  };
  return { report, read };
}

export function verifyInstalled(destination, { manifest, root } = {}) {
  if (!existsSync(destination)) return;
  const lockFile = path.join(destination, ".upstream-lock.json");
  if (!existsSync(lockFile)) throw new Error("Refusing to replace an untracked vendor directory");
  const lock = JSON.parse(readFileSync(lockFile, "utf8"));
  if (manifest) {
    if (lock.manifestSha256 !== sha256(JSON.stringify(manifest))) {
      throw new Error(
        "Pinned upstream selection changed; synchronize the reviewed manifest before building",
      );
    }
    const patches = (manifest.patches ?? []).map((file) => ({
      file,
      sha256: sha256(readFileSync(path.join(root, safeRelative(file)))),
    }));
    if (JSON.stringify(lock.patches) !== JSON.stringify(patches)) {
      throw new Error("Upstream patches changed; synchronize the reviewed patches before building");
    }
  }
  const found = new Set();
  const walk = (directory) => {
    for (const entry of readdirSync(directory, { withFileTypes: true })) {
      const full = path.join(directory, entry.name);
      const relative = path.relative(destination, full).split(path.sep).join("/");
      if (entry.isDirectory()) walk(full);
      else if (entry.isFile()) found.add(relative);
      else throw new Error(`Unexpected non-file in vendor: ${relative}`);
    }
  };
  walk(destination);
  found.delete(".upstream-lock.json");
  for (const [filename, expected] of Object.entries(lock.files)) {
    safeRelative(filename);
    if (
      !found.delete(filename) ||
      sha256(readFileSync(path.join(destination, filename))) !== expected.installed
    ) {
      throw new Error(`Local vendor edit conflicts with update: ${filename}`);
    }
  }
  if (found.size)
    throw new Error(`Untracked vendor files would be removed: ${[...found].join(", ")}`);
}

export function installUpstream({ root, manifest, report, read }) {
  if (report.unresolved.length || report.unreviewedDynamic.length)
    throw new Error("Dependency report has unresolved imports or unreviewed dynamic imports");
  if (report.fileCount > manifest.maxSourceFiles)
    throw new Error(
      `Dependency closure has ${report.fileCount} files; review adapter boundaries before raising maxSourceFiles=${manifest.maxSourceFiles}`,
    );
  const destination = path.join(root, safeRelative(manifest.output));
  verifyInstalled(destination);
  mkdirSync(path.dirname(destination), { recursive: true });
  const staging = mkdtempSync(path.join(path.dirname(destination), ".grafana-stage-"));
  const backup = `${staging}-previous`;
  try {
    const hashes = {};
    for (const filename of report.files) {
      const target = path.join(staging, filename);
      mkdirSync(path.dirname(target), { recursive: true });
      const content = read(filename);
      writeFileSync(target, content);
      hashes[filename] = { upstream: sha256(content), installed: sha256(content) };
    }
    applyPatches(root, staging, manifest.patches ?? []);
    const patches = (manifest.patches ?? []).map((patch) => ({
      file: patch,
      sha256: sha256(readFileSync(path.join(root, patch))),
    }));
    // Patches may change existing retained source; new/deleted files belong in adapters or the manifest.
    for (const filename of report.files)
      hashes[filename].installed = sha256(readFileSync(path.join(staging, filename)));
    for (const adapter of report.adapters) {
      const filename = safeRelative(adapter.source);
      if (hashes[filename])
        throw new Error(`Adapter boundary is also retained source: ${filename}`);
      const target = path.join(root, safeRelative(adapter.target));
      let specifier = path
        .relative(path.dirname(path.join(destination, filename)), target)
        .split(path.sep)
        .join("/");
      specifier = specifier.replace(/\.[cm]?[jt]sx?$/, "");
      if (!specifier.startsWith(".")) specifier = `./${specifier}`;
      const content = `// Generated new-api host adapter; this is not retained Grafana source.\n// Reviewed upstream SHA256: ${adapter.sha256}\nexport * from ${JSON.stringify(specifier)};\n`;
      mkdirSync(path.dirname(path.join(staging, filename)), { recursive: true });
      writeFileSync(path.join(staging, filename), content);
      hashes[filename] = {
        kind: "adapter-generated",
        target: adapter.target,
        upstream: adapter.sha256,
        installed: sha256(content),
      };
    }
    const lock = {
      schemaVersion: 1,
      repository: manifest.repository,
      ref: manifest.ref,
      commit: manifest.commit,
      manifestSha256: sha256(JSON.stringify(manifest)),
      files: hashes,
      adapters: report.adapters,
      patches,
    };
    writeFileSync(path.join(staging, ".upstream-lock.json"), `${JSON.stringify(lock, null, 2)}\n`);
    verifyInstalled(staging);
    if (existsSync(destination)) renameSync(destination, backup);
    try {
      renameSync(staging, destination);
    } catch (error) {
      if (existsSync(backup)) renameSync(backup, destination);
      throw error;
    }
    rmSync(backup, { recursive: true, force: true });
    return destination;
  } finally {
    rmSync(staging, { recursive: true, force: true });
  }
}

function main() {
  const [command = "inspect", ...args] = process.argv.slice(2);
  if (!["inspect", "sync", "verify"].includes(command))
    throw new Error(
      "Usage: sync-upstream.mjs inspect|sync|verify [--source <git checkout>] [--manifest <file>]",
    );
  const options = new Map();
  for (let index = 0; index < args.length; index += 2) {
    if (!["--source", "--manifest"].includes(args[index]) || !args[index + 1])
      throw new Error(`Unknown or incomplete option: ${args[index]}`);
    options.set(args[index], args[index + 1]);
  }
  const manifestPath = path.resolve(
    projectRoot,
    options.get("--manifest") ?? "upstream/manifest.json",
  );
  const manifest = JSON.parse(readFileSync(manifestPath, "utf8"));
  if (command === "verify") {
    const destination = path.join(projectRoot, safeRelative(manifest.output));
    if (!existsSync(destination)) throw new Error("Upstream sources have not been synchronized");
    verifyInstalled(destination, { manifest, root: projectRoot });
    console.log(`Verified retained source: ${destination}`);
    return;
  }
  let sourceDir = options.get("--source");
  if (!sourceDir) {
    sourceDir = path.join(projectRoot, ".cache/upstream", manifest.commit);
    if (!existsSync(path.join(sourceDir, ".git"))) {
      mkdirSync(sourceDir, { recursive: true });
      git(sourceDir, "init", "--quiet");
      git(sourceDir, "remote", "add", "origin", manifest.repository);
    }
    git(sourceDir, "fetch", "--depth=1", "origin", manifest.ref);
    const fetched = git(sourceDir, "rev-parse", "FETCH_HEAD^{commit}").toString().trim();
    if (fetched !== manifest.commit)
      throw new Error(`Upstream ref moved: ${manifest.ref} resolves to ${fetched}`);
    git(sourceDir, "update-ref", "HEAD", manifest.commit);
  }
  const { report, read } = analyzeUpstream(sourceDir, manifest);
  const reportPath = path.join(projectRoot, "upstream/dependency-report.json");
  writeFileSync(reportPath, `${JSON.stringify(report, null, 2)}\n`);
  console.log(
    `Inspected ${report.fileCount} files; ${report.packages.length} external import paths; ${report.unresolved.length} unresolved; ${report.unreviewedDynamic.length} unreviewed dynamic imports. Report: ${reportPath}`,
  );
  if (command === "sync") {
    console.log(
      `Retained upstream source: ${installUpstream({ root: projectRoot, manifest, report, read })}`,
    );
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href) {
  try {
    main();
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
