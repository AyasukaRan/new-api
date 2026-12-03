import { mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const projectRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const excluded = [
  /\/components\/Table\/(?:TableNG\/Cells\/|Cells\/)?(?:Actions|DataLinks|Geo|Image|Markdown)Cell\./,
  /\/components\/Table\/geo\//,
  /\/components\/Actions\//,
  /\/node_modules\/ol\//,
  /\/public\/app\/features\/(?:alerting|explore|admin|auth|org)\//,
];

/** Audit emitted JavaScript chunks, not every module discovered through npm barrel exports. */
export function auditEmittedModules(stats) {
  const emitted = new Map();
  const discovered = new Set();
  const chunks = [];
  const compilations = [stats];
  for (const compilation of compilations) {
    compilations.push(...(compilation.children ?? []));
    const modules = [...(compilation.modules ?? [])];
    for (const module of modules) {
      modules.push(...(module.modules ?? []), ...(module.children ?? []));
      const name = module.nameForCondition ?? module.identifier ?? module.name;
      if (name) discovered.add(name.replaceAll("\\", "/"));
    }
    for (const chunk of compilation.chunks ?? []) {
      const files = (chunk.files ?? []).filter((file) => /\.(?:m?js)$/.test(file));
      if (!files.length) continue;
      if (!Array.isArray(chunk.modules))
        throw new Error("Chunk module data is missing; enable chunkModules in build stats");
      if (chunk.filteredModules > 0) throw new Error("Chunk module evidence was truncated");
      chunks.push({ id: chunk.id, files });
      const members = [...chunk.modules];
      for (const module of members) {
        if (module.filteredChildren > 0) throw new Error("Nested module evidence was truncated");
        members.push(...(module.modules ?? []), ...(module.children ?? []));
        const name = module.nameForCondition ?? module.identifier ?? module.name;
        if (!name) continue;
        const normalized = name.replaceAll("\\", "/");
        const membership = emitted.get(normalized) ?? new Set();
        for (const file of files) membership.add(file);
        emitted.set(normalized, membership);
      }
    }
  }
  if (!chunks.length || !emitted.size)
    throw new Error("No emitted JavaScript module evidence in build stats");
  const isExcluded = (name) => excluded.some((pattern) => pattern.test(name));
  return {
    schemaVersion: 1,
    compilationHashes: [
      ...new Set(compilations.map((compilation) => compilation.hash).filter(Boolean)),
    ],
    chunks,
    discoveredModules: discovered.size,
    emittedModules: emitted.size,
    excludedDiscovered: [...discovered].filter(isExcluded).sort(),
    violations: [...emitted]
      .filter(([name]) => isExcluded(name))
      .map(([name, files]) => ({ name, files: [...files].sort() })),
    scope:
      "Only modules belonging to emitted JavaScript chunks, including nested concatenated modules, fail this audit. Transitive package installation and discovered-but-unused modules are reported separately.",
  };
}

// Use the unchanged production configuration plus an observation-only compiler hook.
// API contracts: rsbuild.rs/api/javascript-api/core and rspack.rs/api/javascript-api/stats.
if (process.argv[1] && import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href) {
  try {
    const args = process.argv.slice(2);
    if (args.length !== 2 || args[0] !== "--output")
      throw new Error("Usage: qa-build.mjs --output <isolated evidence directory>");
    const output = path.resolve(args[1]);
    mkdirSync(output, { recursive: true });
    const { createRsbuild, loadConfig } = await import("@rsbuild/core");
    const loaded = await loadConfig({ cwd: projectRoot, command: "build", envMode: "production" });
    let audit;
    const compilations = [];
    loaded.content.plugins = [
      ...(loaded.content.plugins ?? []),
      {
        name: "native-emitted-module-audit",
        setup(api) {
          api.modifyRspackConfig((config) => {
            config.plugins ??= [];
            config.plugins.push({
              apply(compiler) {
                compiler.hooks.done.tap("NativeEmittedModuleAudit", (stats) => {
                  const json = stats.toJson({
                    all: false,
                    hash: true,
                    errors: true,
                    warnings: true,
                    assets: true,
                    chunks: true,
                    chunkModules: true,
                    modules: true,
                    nestedModules: true,
                    children: true,
                    ids: true,
                    dependentModules: true,
                    cachedModules: true,
                    orphanModules: true,
                    runtimeModules: true,
                    excludeModules: false,
                    modulesSpace: Infinity,
                    chunkModulesSpace: Infinity,
                    nestedModulesSpace: Infinity,
                    groupModulesByAttributes: false,
                    groupModulesByCacheStatus: false,
                    groupModulesByExtension: false,
                    groupModulesByLayer: false,
                    groupModulesByPath: false,
                    groupModulesByType: false,
                  });
                  compilations.push(json);
                  const combined = { children: compilations };
                  writeFileSync(path.join(output, "stats.json"), `${JSON.stringify(combined)}\n`);
                  if (stats.hasErrors()) throw new Error("Compilation failed; see stats.json");
                  audit = auditEmittedModules(combined);
                  writeFileSync(
                    path.join(output, "emitted-module-audit.json"),
                    `${JSON.stringify(audit, null, 2)}\n`,
                  );
                });
              },
            });
          });
        },
      },
    ];
    const rsbuild = await createRsbuild({ cwd: projectRoot, config: loaded });
    await rsbuild.build();
    if (!audit) throw new Error("Build did not produce module audit evidence");
    if (audit.violations.length)
      throw new Error(
        `Excluded modules entered emitted chunks: ${audit.violations.map((entry) => entry.name).join(", ")}`,
      );
    console.log(
      `Verified ${audit.emittedModules} emitted modules in ${audit.chunks.length} JavaScript chunks; ${audit.excludedDiscovered.length} excluded modules were discovered but unused`,
    );
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = 1;
  }
}
