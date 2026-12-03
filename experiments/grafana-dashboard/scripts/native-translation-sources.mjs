import { existsSync, readFileSync, readdirSync, realpathSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import ts from "typescript";

/** Module-level reachability: includes all branches within a selected module, never the whole UI barrel. */
export function nativeTranslationSources(
  root,
  manifest,
  lock,
  nodeModules = path.join(root, "node_modules"),
) {
  const vendor = path.join(root, manifest.output);
  const sources = new Map();
  const packages = new Map();
  const requested = new Map();
  const queue = [];
  const linkedPackage = path.join(nodeModules, "new-api-native-grafana-dashboard/package.json");
  const require = createRequire(
    existsSync(linkedPackage) ? realpathSync(linkedPackage) : path.join(root, "package.json"),
  );
  for (const name of ["@grafana/ui", "@grafana/scenes", "@grafana/data"]) {
    const direct = path.join(nodeModules, name, "package.json");
    const packageFile =
      existsSync(linkedPackage) || !existsSync(direct)
        ? require.resolve(`${name}/package.json`)
        : direct;
    const metadata = JSON.parse(readFileSync(packageFile, "utf8"));
    packages.set(name, {
      root: path.dirname(packageFile),
      version: metadata.version,
      entry: path.join(path.dirname(packageFile), metadata.module),
    });
  }
  const resolve = (filename, relative) => {
    const stem = path.resolve(path.dirname(filename), relative);
    return [
      stem,
      `${stem}.ts`,
      `${stem}.tsx`,
      `${stem}.js`,
      `${stem}.mjs`,
      path.join(stem, "index.ts"),
      path.join(stem, "index.tsx"),
    ].find((candidate) => existsSync(candidate) && statSync(candidate).isFile());
  };
  const uiBridges = new Set(
    (manifest.adapters ?? [])
      .filter((adapter) => adapter.target === "src/adapters/ui-public.ts")
      .map((adapter) => path.join(vendor, adapter.source)),
  );
  const add = (filename) => {
    if (
      !filename ||
      !/\.(?:[jt]sx?|mjs)$/.test(filename) ||
      filename.endsWith(".d.ts") ||
      filename.includes("/locales/")
    )
      return;
    if (sources.has(filename)) return;
    sources.set(
      filename,
      ts.createSourceFile(filename, readFileSync(filename, "utf8"), ts.ScriptTarget.Latest, true),
    );
    queue.push(filename);
  };
  const request = (name, symbols) => {
    const packageInfo = packages.get(name);
    if (!packageInfo) return;
    let selected = requested.get(name);
    if (!selected) requested.set(name, (selected = new Set()));
    const added = symbols.filter((symbol) => !selected.has(symbol));
    if (!added.length) return;
    for (const symbol of added) selected.add(symbol);
    const source = ts.createSourceFile(
      packageInfo.entry,
      readFileSync(packageInfo.entry, "utf8"),
      ts.ScriptTarget.Latest,
      true,
    );
    const imports = new Map();
    for (const node of source.statements) {
      if (!ts.isImportDeclaration(node) || !ts.isStringLiteral(node.moduleSpecifier)) continue;
      const target = resolve(packageInfo.entry, node.moduleSpecifier.text);
      const bindings = node.importClause?.namedBindings;
      if (node.importClause?.name) imports.set(node.importClause.name.text, target);
      if (bindings && ts.isNamedImports(bindings))
        for (const binding of bindings.elements) imports.set(binding.name.text, target);
      if (bindings && ts.isNamespaceImport(bindings)) imports.set(bindings.name.text, target);
    }
    for (const node of source.statements) {
      if (!ts.isExportDeclaration(node) || node.isTypeOnly) continue;
      const bindings = node.exportClause;
      const matches =
        added.includes("*") ||
        !bindings ||
        (ts.isNamedExports(bindings) &&
          bindings.elements.some((binding) => added.includes(binding.name.text)));
      if (!matches) continue;
      if (node.moduleSpecifier && ts.isStringLiteral(node.moduleSpecifier))
        add(resolve(packageInfo.entry, node.moduleSpecifier.text));
      else if (bindings && ts.isNamedExports(bindings)) {
        for (const binding of bindings.elements) {
          if (!added.includes("*") && !added.includes(binding.name.text)) continue;
          const local = binding.propertyName?.text ?? binding.name.text;
          if (imports.has(local)) add(imports.get(local));
          else {
            // An exported object (for example sceneUtils) can refer to any of the entry's imports.
            for (const target of imports.values()) add(target);
          }
        }
      }
    }
  };
  const collect = (directory) => {
    for (const entry of readdirSync(directory, { withFileTypes: true })) {
      if (
        entry.name === "__tests__" ||
        entry.name.endsWith(".test.ts") ||
        entry.name.endsWith(".test.tsx")
      )
        continue;
      const filename = path.join(directory, entry.name);
      if (entry.isDirectory()) collect(filename);
      else add(filename);
    }
  };
  for (const filename of Object.keys(lock.files)) add(path.join(vendor, filename));
  collect(path.join(root, "src"));
  for (let index = 0; index < queue.length; index++) {
    const filename = queue[index];
    const source = sources.get(filename);
    const inPackage = [...packages.values()].some((info) =>
      filename.startsWith(`${info.root}${path.sep}`),
    );
    for (const node of source.statements) {
      if (!ts.isImportDeclaration(node) && !ts.isExportDeclaration(node)) continue;
      if (!node.moduleSpecifier || !ts.isStringLiteral(node.moduleSpecifier)) continue;
      if (node.isTypeOnly || node.importClause?.isTypeOnly) continue;
      const specifier = node.moduleSpecifier.text;
      const bindings = ts.isImportDeclaration(node)
        ? node.importClause?.namedBindings
        : node.exportClause;
      const symbols =
        bindings && (ts.isNamedImports(bindings) || ts.isNamedExports(bindings))
          ? bindings.elements
              .filter((binding) => !binding.isTypeOnly)
              .map((binding) => binding.propertyName?.text ?? binding.name.text)
          : ["*"];
      if (packages.has(specifier)) {
        // This shim merely forwards the public API; call sites, not export *, select its members.
        if (filename === path.join(root, "src/adapters/ui-public.ts") && !bindings) continue;
        request(specifier, symbols);
      } else if (specifier.startsWith(".")) {
        const target = resolve(filename, specifier);
        if (target && uiBridges.has(target)) request("@grafana/ui", symbols);
        else if (inPackage) add(target);
      }
    }
    if (inPackage) {
      const visit = (node) => {
        if (
          ts.isCallExpression(node) &&
          node.expression.kind === ts.SyntaxKind.ImportKeyword &&
          node.arguments[0] &&
          ts.isStringLiteral(node.arguments[0]) &&
          node.arguments[0].text.startsWith(".")
        )
          add(resolve(filename, node.arguments[0].text));
        ts.forEachChild(node, visit);
      };
      visit(source);
    }
  }
  const files = new Map();
  for (const [filename, source] of sources) {
    let id = path.relative(vendor, filename).split(path.sep).join("/");
    if (!filename.startsWith(`${vendor}${path.sep}`)) {
      const npm = [...packages.entries()].find(([, info]) =>
        filename.startsWith(`${info.root}${path.sep}`),
      );
      id = npm
        ? `npm/${npm[0]}/${path.relative(npm[1].root, filename).split(path.sep).join("/")}`
        : `host/${path.relative(root, filename).split(path.sep).join("/")}`;
    }
    files.set(id, { filename, source });
  }
  return {
    files,
    packages: Object.fromEntries(
      [...packages].map(([name, info]) => [name, { version: info.version, root: info.root }]),
    ),
    requested: Object.fromEntries([...requested].map(([name, names]) => [name, [...names].sort()])),
  };
}

/** Parse published locale data without executing a dependency's JavaScript. */
export function readScenesLocale(packageRoot, language) {
  const filename = path.join(packageRoot, "dist/esm/locales", language, "grafana-scenes.json.js");
  const source = ts.createSourceFile(
    filename,
    readFileSync(filename, "utf8"),
    ts.ScriptTarget.Latest,
    true,
  );
  const decode = (node) => {
    if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) return node.text;
    if (!ts.isObjectLiteralExpression(node))
      throw new Error(`Nonliteral Scenes locale value: ${filename}`);
    return Object.fromEntries(
      node.properties.map((property) => {
        if (
          !ts.isPropertyAssignment(property) ||
          !property.name ||
          (!ts.isIdentifier(property.name) && !ts.isStringLiteral(property.name))
        )
          throw new Error(`Nonliteral Scenes locale property: ${filename}`);
        return [property.name.text, decode(property.initializer)];
      }),
    );
  };
  for (const node of source.statements) {
    if (!ts.isVariableStatement(node)) continue;
    const initializer = node.declarationList.declarations[0]?.initializer;
    if (initializer && ts.isObjectLiteralExpression(initializer)) return decode(initializer);
  }
  throw new Error(`Missing published Scenes locale data: ${filename}`);
}
