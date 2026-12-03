import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { cpSync, mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import test from "node:test";

import {
  analyzeUpstream,
  installUpstream,
  readImports,
  sha256,
  verifyInstalled,
} from "../scripts/sync-upstream.mjs";
import { prepareUpgrade } from "../scripts/prepare-upgrade.mjs";
import { packageProvenance } from "../scripts/package-provenance.mjs";
import { generateNativeTranslations } from "../scripts/add-missing-keys.mjs";
import { auditEmittedModules } from "../scripts/qa-build.mjs";

function fixture(t, code = "export const value = 1;\n") {
  const directory = mkdtempSync(path.join(tmpdir(), "grafana-upstream-test-"));
  t.after(() => rmSync(directory, { recursive: true, force: true }));
  const source = path.join(directory, "source");
  const root = path.join(directory, "host");
  mkdirSync(path.join(source, "public/app"), { recursive: true });
  mkdirSync(root);
  const git = (...args) =>
    execFileSync("git", ["-C", source, ...args], { stdio: ["pipe", "pipe", "pipe"] })
      .toString()
      .trim();
  git("init", "--quiet");
  writeFileSync(path.join(source, "LICENSE"), "upstream license\n");
  writeFileSync(
    path.join(source, "package.json"),
    JSON.stringify({ dependencies: { react: "19.2.8" } }),
  );
  writeFileSync(path.join(source, "public/app/main.ts"), code);
  const commit = () => {
    git("add", ".");
    git(
      "-c",
      "user.name=Fixture",
      "-c",
      "user.email=fixture@example.invalid",
      "commit",
      "--quiet",
      "-m",
      "fixture",
    );
    return git("rev-parse", "HEAD");
  };
  const manifest = {
    schemaVersion: 1,
    repository: "https://example.invalid/upstream.git",
    ref: "fixture",
    commit: commit(),
    output: "vendor/grafana",
    entrypoints: ["public/app/main.ts"],
    include: ["LICENSE", "package.json"],
    maxSourceFiles: 20,
  };
  return { source, root, manifest, commit };
}

test("imports use TypeScript syntax and retain type, lazy and CommonJS dependencies without reading comments", () => {
  const result = readImports(
    "sample.ts",
    `
    // import Fake from 'not-real';
    import type { A } from './types';
    export { B } from 'app/feature';
    type C = import('./type-only').C;
    const lazy = import('./lazy');
    const required = require('react');
    const runtime = import(variable);
  `,
  );
  assert.deepEqual(result.imports, ["./lazy", "./type-only", "./types", "app/feature", "react"]);
  assert.equal(result.dynamic.length, 1);
  assert.equal(result.dynamic[0].expression, "import(variable)");
});

test("native locales cover reachable npm UI, Scenes and Data, preserve interpolation, and reject untranslated upgrades", (t) => {
  const directory = mkdtempSync(path.join(tmpdir(), "grafana-native-locales-"));
  t.after(() => rmSync(directory, { recursive: true, force: true }));
  const root = path.join(directory, "experiments/grafana-dashboard");
  const write = (filename, value) => {
    mkdirSync(path.dirname(filename), { recursive: true });
    writeFileSync(filename, value);
  };
  write(
    path.join(root, "package.json"),
    JSON.stringify({
      dependencies: {
        "@grafana/ui": "1.0.0",
        "@grafana/scenes": "2.0.0",
        "@grafana/data": "1.0.0",
      },
    }),
  );
  write(
    path.join(root, "upstream/manifest.json"),
    JSON.stringify({ ref: "v1.0.0", commit: "fixture", output: "vendor/grafana" }),
  );
  write(path.join(root, "src/main.ts"), "import { Used } from '@grafana/ui';\nexport { Used };\n");
  const nativeFile = path.join(root, "vendor/grafana/public/app/main.ts");
  write(nativeFile, "import { t } from '@grafana/i18n';\nt('fixture.title', 'Title');\n");
  write(
    path.join(root, "vendor/grafana/.upstream-lock.json"),
    JSON.stringify({ files: { "public/app/main.ts": {} } }),
  );
  const hostVietnamese = path.join(directory, "web/src/i18n/locales/vi.json");
  write(hostVietnamese, JSON.stringify({ translation: { Title: "Tiêu đề" } }));
  for (const name of ["ui", "scenes", "data"]) {
    write(
      path.join(root, `node_modules/@grafana/${name}/package.json`),
      JSON.stringify({
        name: `@grafana/${name}`,
        version: name === "scenes" ? "2.0.0" : "1.0.0",
        module: "dist/esm/index.mjs",
      }),
    );
  }
  write(
    path.join(root, "node_modules/@grafana/ui/dist/esm/index.mjs"),
    "export { Used } from './used.mjs';\nexport { Unused } from './unused.mjs';\n",
  );
  write(
    path.join(root, "node_modules/@grafana/ui/dist/esm/used.mjs"),
    "import { Trans } from '@grafana/i18n';\nimport { jsx as render } from 'react/jsx-runtime';\nimport { SceneLabel } from '@grafana/scenes';\nimport { DataLabel } from '@grafana/data';\nconst KEY = 'fixture.tooltip';\nexport function Used() { render(Trans, {i18nKey: 'fixture.jsx', children: 'Panel options'}); return React.createElement(Trans, {i18nKey: KEY, defaults: 'Tooltip'}); }\n",
  );
  write(
    path.join(root, "node_modules/@grafana/ui/dist/esm/unused.mjs"),
    "import { t } from '@grafana/i18n';\nexport const Unused = t('unused.key', 'This unreachable key needs no translation');\n",
  );
  write(
    path.join(root, "node_modules/@grafana/scenes/dist/esm/index.mjs"),
    "export { SceneLabel } from './label.mjs';\n",
  );
  write(
    path.join(root, "node_modules/@grafana/scenes/dist/esm/label.mjs"),
    "import { t } from '@grafana/i18n';\nexport const SceneLabel = t('grafana-scenes.move-panel', 'Move panel');\n",
  );
  write(
    path.join(root, "node_modules/@grafana/data/dist/esm/index.mjs"),
    "export { DataLabel } from './label.mjs';\nexport { Unused } from './unused.mjs';\n",
  );
  write(
    path.join(root, "node_modules/@grafana/data/dist/esm/label.mjs"),
    "import { t } from '@grafana/i18n';\nexport const DataLabel = t('fixture.data', 'Tooltip');\nt('grafana-data.valueFormats.ordinal-suffix', 'th', {count: 2, ordinal: true});\n",
  );
  write(
    path.join(root, "node_modules/@grafana/data/dist/esm/unused.mjs"),
    "import { t } from '@grafana/i18n';\nexport const Unused = t('unused.data', 'This unreachable data key needs no translation');\n",
  );
  for (const language of ["en-US", "zh-Hans", "zh-Hant", "fr-FR", "ja-JP", "ru-RU"]) {
    write(
      path.join(root, `vendor/grafana/public/locales/${language}/grafana.json`),
      JSON.stringify({
        fixture: { title: "Title", tooltip: "Tooltip", jsx: "Panel options", data: "Tooltip" },
        unrelated: { admin: "Unretained full-site UI" },
        "grafana-data": {
          valueFormats: {
            "ordinal-suffix_ordinal_one": language === "en-US" ? "st" : "",
            "ordinal-suffix_ordinal_two": language === "en-US" ? "nd" : "",
            "ordinal-suffix_ordinal_few": language === "en-US" ? "rd" : "",
            "ordinal-suffix_ordinal_other": language === "en-US" ? "th" : "",
          },
        },
      }),
    );
    write(
      path.join(
        root,
        `node_modules/@grafana/scenes/dist/esm/locales/${language}/grafana-scenes.json.js`,
      ),
      'var resources = {"grafana-scenes":{"move-panel":"Move panel"}}; export {resources as default};\n',
    );
  }
  assert.equal(generateNativeTranslations(root).entries, 9);
  const vi = JSON.parse(readFileSync(path.join(root, "locales/vi/grafana.json"), "utf8"));
  assert.equal(vi.fixture.title, "Tiêu đề");
  assert.equal(vi.fixture.tooltip, "Chú giải khi di chuột");
  assert.equal(vi.fixture.jsx, "Tùy chọn ô biểu đồ");
  assert.equal(vi.fixture.data, "Chú giải khi di chuột");
  assert.equal(vi["grafana-scenes"]["move-panel"], "Di chuyển ô biểu đồ");
  const french = JSON.parse(readFileSync(path.join(root, "locales/fr-FR/grafana.json"), "utf8"));
  assert.equal(french["grafana-scenes"]["move-panel"], "Move panel");
  assert.equal(french.unrelated, undefined);
  assert.deepEqual(vi["grafana-data"].valueFormats, {
    "ordinal-suffix_ordinal_one": "",
    "ordinal-suffix_ordinal_other": "",
  });
  assert.deepEqual(french["grafana-data"].valueFormats, {
    "ordinal-suffix_ordinal_one": "",
    "ordinal-suffix_ordinal_other": "",
  });
  assert.equal(generateNativeTranslations(root, { check: true }).languages, 7);
  const before = readFileSync(path.join(root, "locales/vi/grafana.json"), "utf8");
  write(hostVietnamese, JSON.stringify({ translation: { Title: "Tiêu đề {{unexpected}}" } }));
  assert.throws(() => generateNativeTranslations(root), /Interpolation mismatch/);
  write(hostVietnamese, JSON.stringify({ translation: { Title: "Tiêu đề" } }));
  write(
    nativeFile,
    "import {t} from '@grafana/i18n';\nt('fixture.new', 'New untranslated native option');\n",
  );
  assert.throws(() => generateNativeTranslations(root, { check: true }), /Missing 1 Vietnamese/);
  assert.equal(readFileSync(path.join(root, "locales/vi/grafana.json"), "utf8"), before);
});

test("release preparation groups npm versions and adapter changes without mutating the baseline", (t) => {
  const value = fixture(t, "import { value } from './host';\nexport { value };\n");
  const git = (...args) =>
    execFileSync("git", ["-C", value.source, ...args])
      .toString()
      .trim();
  for (const name of ["data", "ui"]) {
    mkdirSync(path.join(value.source, `packages/grafana-${name}`), { recursive: true });
    writeFileSync(
      path.join(value.source, `packages/grafana-${name}/package.json`),
      JSON.stringify({ name: `@grafana/${name}`, version: "1.0.0" }),
    );
  }
  writeFileSync(path.join(value.source, "public/app/host.ts"), "export const value = 1;\n");
  value.manifest.commit = value.commit();
  value.manifest.ref = "v1.0.0";
  value.manifest.adapters = [
    {
      source: "public/app/host.ts",
      target: "src/adapters/host.ts",
      sha256: sha256("export const value = 1;\n"),
    },
  ];
  git("tag", value.manifest.ref);
  mkdirSync(path.join(value.root, "upstream"));
  const baselineManifest = JSON.stringify(value.manifest);
  const baselinePackage = JSON.stringify({
    dependencies: { "@grafana/data": "1.0.0", "@grafana/ui": "1.0.0", "@grafana/scenes": "9.1.1" },
  });
  writeFileSync(path.join(value.root, "upstream/manifest.json"), baselineManifest);
  writeFileSync(path.join(value.root, "package.json"), baselinePackage);
  writeFileSync(path.join(value.root, "bun.lock"), "baseline dependency lock\n");
  installUpstream({ ...value, ...analyzeUpstream(value.source, value.manifest) });
  const fromSource = path.join(path.dirname(value.source), "baseline");
  execFileSync("git", ["clone", "--quiet", "--no-hardlinks", value.source, fromSource]);

  for (const name of ["data", "ui"]) {
    writeFileSync(
      path.join(value.source, `packages/grafana-${name}/package.json`),
      JSON.stringify({ name: `@grafana/${name}`, version: "1.0.1" }),
    );
  }
  writeFileSync(path.join(value.source, "public/app/host.ts"), "export const value = 2;\n");
  const commit = value.commit();
  git("tag", "v1.0.1");
  const output = path.join(path.dirname(value.source), "candidate");
  const { review } = prepareUpgrade({
    root: value.root,
    source: value.source,
    fromSource,
    ref: "v1.0.1",
    commit,
    output,
  });
  const candidatePackage = JSON.parse(readFileSync(path.join(output, "package.json"), "utf8"));
  assert.deepEqual(candidatePackage.dependencies, {
    "@grafana/data": "1.0.1",
    "@grafana/ui": "1.0.1",
    "@grafana/scenes": "9.1.1",
  });
  assert.equal(review.patchCompatibility, "clean");
  assert.equal(review.adapterChanges.length, 1);
  assert.equal(review.requiresReview, true);
  assert.equal(review.dependencyLock.status, "baseline-seed-requires-install");
  assert.equal(readFileSync(path.join(output, "bun.lock"), "utf8"), "baseline dependency lock\n");
  assert.equal(
    readFileSync(path.join(output, "baseline.bun.lock"), "utf8"),
    "baseline dependency lock\n",
  );
  assert.match(
    readFileSync(path.join(output, "upstream/source-review.diff"), "utf8"),
    /export const value = 2/,
  );
  verifyInstalled(path.join(output, value.manifest.output));
  assert.equal(
    readFileSync(path.join(value.root, "upstream/manifest.json"), "utf8"),
    baselineManifest,
  );
  assert.equal(readFileSync(path.join(value.root, "package.json"), "utf8"), baselinePackage);
  verifyInstalled(path.join(value.root, value.manifest.output), value);
  assert.throws(
    () =>
      prepareUpgrade({
        root: value.root,
        source: value.source,
        fromSource,
        ref: "v1.0.1",
        commit: "0".repeat(40),
        output: `${output}-bad`,
      }),
    /does not match pinned commit/,
  );
});

test("synchronization preserves pinned bytes and licenses, and refuses local source edits", (t) => {
  const value = fixture(t);
  writeFileSync(
    path.join(value.source, "public/app/main.ts"),
    "uncommitted upstream worktree edit",
  );
  const analysis = analyzeUpstream(value.source, value.manifest);
  const destination = installUpstream({ ...value, ...analysis });
  assert.equal(readFileSync(path.join(destination, "LICENSE"), "utf8"), "upstream license\n");
  const lock = JSON.parse(readFileSync(path.join(destination, ".upstream-lock.json"), "utf8"));
  assert.equal(lock.commit, value.manifest.commit);
  assert.equal(lock.files["public/app/main.ts"].upstream, sha256("export const value = 1;\n"));
  verifyInstalled(destination, value);
  assert.throws(
    () => verifyInstalled(destination, { ...value, manifest: { ...value.manifest, ref: "next" } }),
    /Pinned upstream selection changed/,
  );
  assert.equal(installUpstream({ ...value, ...analysis }), destination);
  writeFileSync(path.join(destination, "public/app/main.ts"), "local edit");
  assert.throws(() => installUpstream({ ...value, ...analysis }), /Local vendor edit conflicts/);
  assert.equal(readFileSync(path.join(destination, "public/app/main.ts"), "utf8"), "local edit");
  assert.throws(
    () => analyzeUpstream(value.source, { ...value.manifest, commit: "0".repeat(40) }),
    /HEAD mismatch/,
  );
});

test("browser artifacts retain both source and package licenses and refuse mixed Grafana versions", (t) => {
  const value = fixture(t);
  const icons = ["unicons/angle-double-left.svg", "mono/circle-mono.svg"];
  for (const icon of icons) {
    const filename = `public/img/icons/${icon}`;
    mkdirSync(path.dirname(path.join(value.source, filename)), { recursive: true });
    writeFileSync(path.join(value.source, filename), `<svg><title>${icon}</title></svg>`);
    value.manifest.include.push(filename);
  }
  value.manifest.commit = value.commit();
  value.manifest.ref = "v1.0.0";
  mkdirSync(path.join(value.root, "upstream"));
  writeFileSync(path.join(value.root, "upstream/manifest.json"), JSON.stringify(value.manifest));
  writeFileSync(
    path.join(value.root, "package.json"),
    JSON.stringify({ dependencies: { "@grafana/scenes": "1.0.0" } }),
  );
  installUpstream({ ...value, ...analyzeUpstream(value.source, value.manifest) });
  mkdirSync(path.join(value.root, "dist"));
  writeFileSync(path.join(value.root, "dist/index.html"), "<html></html>");
  const nodeModules = path.join(value.root, "shared-node-modules");
  for (const suffix of ["data", "e2e-selectors", "i18n", "runtime", "scenes", "schema", "ui"]) {
    const directory = path.join(nodeModules, "@grafana", suffix);
    mkdirSync(directory, { recursive: true });
    writeFileSync(
      path.join(directory, "package.json"),
      JSON.stringify({ name: `@grafana/${suffix}`, version: "1.0.0", license: "Apache-2.0" }),
    );
    writeFileSync(path.join(directory, "LICENSE"), `${suffix} package license\n`);
  }
  assert.throws(
    () => packageProvenance(value.root, path.join(value.root, "dist"), nodeModules),
    /Build did not emit the pinned native icon/,
  );
  for (const icon of icons) {
    const output = path.join(value.root, "dist/public/build/img/icons", icon);
    mkdirSync(path.dirname(output), { recursive: true });
    cpSync(path.join(value.source, "public/img/icons", icon), output);
  }
  for (const icon of icons) {
    const output = path.join(value.root, "dist/public/build/img/icons", icon);
    writeFileSync(output, "incorrect icon from another asset package");
    assert.throws(() => packageProvenance(value.root, path.join(value.root, "dist"), nodeModules), {
      message: `Build did not emit the pinned native icon: public/build/img/icons/${icon}`,
    });
    cpSync(path.join(value.source, "public/img/icons", icon), output);
  }
  const result = packageProvenance(value.root, path.join(value.root, "dist"), nodeModules);
  assert.equal(result.source.commit, value.manifest.commit);
  assert.equal(result.packages.length, 7);
  for (const icon of icons) {
    const file = `public/build/img/icons/${icon}`;
    assert.equal(
      result.files.find((entry) => entry.file === file)?.sha256,
      sha256(readFileSync(path.join(value.source, "public/img/icons", icon))),
    );
  }
  assert.equal(
    readFileSync(path.join(value.root, "dist/licenses/grafana/source/LICENSE"), "utf8"),
    "upstream license\n",
  );
  assert.equal(
    readFileSync(path.join(value.root, "dist/licenses/grafana/packages/ui/LICENSE"), "utf8"),
    "ui package license\n",
  );

  const hostModules = path.join(value.root, "host-node_modules");
  const nativePackage = path.join(hostModules, "new-api-native-grafana-dashboard");
  mkdirSync(nativePackage, { recursive: true });
  writeFileSync(
    path.join(nativePackage, "package.json"),
    JSON.stringify({ name: "new-api-native-grafana-dashboard" }),
  );
  cpSync(path.join(nodeModules, "@grafana"), path.join(nativePackage, "node_modules/@grafana"), {
    recursive: true,
  });
  assert.equal(
    packageProvenance(value.root, path.join(value.root, "dist"), hostModules).packages.length,
    7,
  );
  writeFileSync(
    path.join(nativePackage, "node_modules/@grafana/ui/package.json"),
    JSON.stringify({ name: "@grafana/ui", version: "2.0.0", license: "Apache-2.0" }),
  );
  assert.throws(
    () => packageProvenance(value.root, path.join(value.root, "dist"), hostModules),
    /does not match the pinned release/,
  );

  const metadata = path.join(nodeModules, "@grafana/ui/package.json");
  writeFileSync(
    metadata,
    JSON.stringify({ name: "@grafana/ui", version: "2.0.0", license: "Apache-2.0" }),
  );
  assert.throws(
    () => packageProvenance(value.root, path.join(value.root, "dist"), nodeModules),
    /does not match the pinned release/,
  );
});

test("adapter changes require reviewed hashes and generate tracked host bridges instead of copying upstream", (t) => {
  const value = fixture(t, "import { value } from './host';\nexport { value };\n");
  writeFileSync(path.join(value.source, "public/app/host.ts"), "export const value = 1;\n");
  value.manifest.commit = value.commit();
  value.manifest.adapters = [
    { source: "public/app/host.ts", target: "src/adapters/host.ts", sha256: "old" },
  ];
  const first = analyzeUpstream(value.source, value.manifest);
  assert.equal(first.report.unresolved[0].reason, "Adapter source hash requires review");
  assert.throws(() => installUpstream({ ...value, ...first }), /unresolved imports/);
  value.manifest.adapters[0].sha256 = sha256("export const value = 1;\n");
  const reviewed = analyzeUpstream(value.source, value.manifest);
  assert.deepEqual(reviewed.report.unresolved, []);
  assert.equal(reviewed.report.files.includes("public/app/host.ts"), false);
  assert.deepEqual(reviewed.report.adapters[0].imports, [
    { file: "public/app/main.ts", specifier: "./host" },
  ]);
  const destination = installUpstream({ ...value, ...reviewed });
  const bridgePath = path.join(destination, "public/app/host.ts");
  const bridge = readFileSync(bridgePath, "utf8");
  assert.match(bridge, /not retained Grafana source/);
  assert.match(bridge, /export \* from "\.\.\/\.\.\/\.\.\/\.\.\/src\/adapters\/host"/);
  const lock = JSON.parse(readFileSync(path.join(destination, ".upstream-lock.json"), "utf8"));
  assert.equal(lock.files["public/app/host.ts"].kind, "adapter-generated");
  assert.equal(lock.files["public/app/host.ts"].upstream, value.manifest.adapters[0].sha256);
  verifyInstalled(destination, value);
  writeFileSync(bridgePath, "unreviewed adapter edit");
  assert.throws(() => verifyInstalled(destination), /Local vendor edit conflicts/);
});

test("a patch conflict during an upgrade leaves the last verified source intact", (t) => {
  const value = fixture(t);
  mkdirSync(path.join(value.root, "patches"));
  writeFileSync(
    path.join(value.root, "patches/change.patch"),
    [
      "diff --git a/public/app/main.ts b/public/app/main.ts",
      "--- a/public/app/main.ts",
      "+++ b/public/app/main.ts",
      "@@ -1 +1 @@",
      "-export const value = 1;",
      "+export const value = 2;",
      "",
    ].join("\n"),
  );
  value.manifest.patches = ["patches/change.patch"];
  const destination = installUpstream({
    ...value,
    ...analyzeUpstream(value.source, value.manifest, value.root),
  });
  const previousLock = readFileSync(path.join(destination, ".upstream-lock.json"), "utf8");
  assert.equal(
    readFileSync(path.join(destination, "public/app/main.ts"), "utf8"),
    "export const value = 2;\n",
  );
  verifyInstalled(destination, value);
  const patchPath = path.join(value.root, "patches/change.patch");
  const patch = readFileSync(patchPath, "utf8");
  writeFileSync(patchPath, `${patch}\n`);
  assert.throws(() => verifyInstalled(destination, value), /Upstream patches changed/);
  writeFileSync(patchPath, patch);
  writeFileSync(path.join(value.source, "public/app/main.ts"), "export const value = 3;\n");
  value.manifest.commit = value.commit();
  assert.throws(() =>
    installUpstream({ ...value, ...analyzeUpstream(value.source, value.manifest, value.root) }),
  );
  assert.equal(readFileSync(path.join(destination, ".upstream-lock.json"), "utf8"), previousLock);
  verifyInstalled(destination);
});

test("an upgrade cannot reintroduce trimmed source capabilities or package subpaths", (t) => {
  const value = fixture(t, "import { value } from './blocked';\nexport { value };\n");
  writeFileSync(path.join(value.source, "public/app/blocked.ts"), "export const value = 1;\n");
  value.manifest.commit = value.commit();
  value.manifest.excludedSourcePrefixes = ["public/app/blocked.ts"];
  assert.throws(
    () => analyzeUpstream(value.source, value.manifest),
    /Excluded upstream capability.*blocked.ts/,
  );

  writeFileSync(
    path.join(value.source, "public/app/main.ts"),
    "import WKT from 'ol/format/WKT';\nexport { WKT };\n",
  );
  value.manifest.commit = value.commit();
  value.manifest.excludedPackages = ["ol"];
  assert.throws(
    () => analyzeUpstream(value.source, value.manifest),
    /Excluded upstream dependency.*ol\/format\/WKT/,
  );

  writeFileSync(
    path.join(value.source, "public/app/main.ts"),
    "import React from 'react';\nexport { React };\n",
  );
  value.manifest.commit = value.commit();
  const analysis = analyzeUpstream(value.source, value.manifest);
  assert.deepEqual(
    analysis.report.packages.map((entry) => entry.package),
    ["react"],
  );
  installUpstream({ ...value, ...analysis });
});

test("bundle pruning checks nested emitted modules without mistaking unused barrel imports for loaded code", () => {
  const forbidden = "/node_modules/@grafana/ui/dist/esm/components/Table/TableNG/Cells/GeoCell.mjs";
  const allowed = { name: "/vendor/grafana/TableNG.tsx" };
  const stats = {
    modules: [{ name: forbidden }, allowed],
    chunks: [{ id: 1, files: ["panel.js"], modules: [allowed] }],
  };
  assert.deepEqual(auditEmittedModules(stats).violations, []);
  assert.deepEqual(auditEmittedModules(stats).excludedDiscovered, [forbidden]);
  const concatenated = {
    name: "joined module",
    modules: [{ name: forbidden }, { name: "/node_modules/ol/Map.js" }],
  };
  const result = auditEmittedModules({
    children: [{ chunks: [{ id: 2, files: ["lazy.js"], modules: [concatenated] }] }],
  });
  assert.deepEqual(
    result.violations.map((entry) => entry.files),
    [["lazy.js"], ["lazy.js"]],
  );
  assert.throws(
    () => auditEmittedModules({ chunks: [{ files: ["app.js"] }] }),
    /Chunk module data is missing/,
  );
  assert.throws(
    () =>
      auditEmittedModules({
        chunks: [{ files: ["app.js"], modules: [allowed], filteredModules: 1 }],
      }),
    /evidence was truncated/,
  );
  assert.throws(() => auditEmittedModules({ modules: [allowed] }), /No emitted JavaScript/);
});
