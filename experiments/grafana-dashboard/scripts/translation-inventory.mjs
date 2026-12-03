import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import ts from "typescript";
import { nativeTranslationSources, readScenesLocale } from "./native-translation-sources.mjs";

const projectRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

/** Reports literal native translation keys; unresolved dynamic keys remain explicit review work. */
export function translationInventory(
  root = projectRoot,
  nodeModules = path.join(root, "node_modules"),
) {
  const manifest = JSON.parse(readFileSync(path.join(root, "upstream/manifest.json"), "utf8"));
  const vendor = path.join(root, manifest.output);
  const lock = JSON.parse(readFileSync(path.join(vendor, ".upstream-lock.json"), "utf8"));
  const english = JSON.parse(
    readFileSync(path.join(vendor, "public/locales/en-US/grafana.json"), "utf8"),
  );
  const cohort = nativeTranslationSources(root, manifest, lock, nodeModules);
  Object.assign(english, readScenesLocale(cohort.packages["@grafana/scenes"].root, "en-US"));
  const vietnamese = JSON.parse(
    readFileSync(path.resolve(root, "../../web/src/i18n/locales/vi.json"), "utf8"),
  ).translation;
  const keys = new Map();
  const dynamic = [];
  const add = (key, fallback, filename) => {
    const value = keys.get(key) ?? { key, defaults: new Set(), files: new Set() };
    if (fallback) value.defaults.add(fallback);
    value.files.add(filename);
    keys.set(key, value);
  };
  for (const [filename, { source }] of cohort.files) {
    const functions = new Set();
    const components = new Set();
    const elementFactories = new Set();
    const constants = new Map();
    for (const statement of source.statements) {
      if (!ts.isVariableStatement(statement)) continue;
      for (const declaration of statement.declarationList.declarations) {
        if (
          ts.isIdentifier(declaration.name) &&
          declaration.initializer &&
          ts.isStringLiteral(declaration.initializer)
        ) {
          constants.set(declaration.name.text, declaration.initializer.text);
        }
      }
    }
    for (const node of source.statements) {
      if (!ts.isImportDeclaration(node) || !ts.isStringLiteral(node.moduleSpecifier)) continue;
      const bindings = node.importClause?.namedBindings;
      if (!bindings || !ts.isNamedImports(bindings)) continue;
      if (
        ["react", "react/jsx-runtime", "react/jsx-dev-runtime"].includes(node.moduleSpecifier.text)
      ) {
        for (const binding of bindings.elements) {
          if (
            ["createElement", "jsx", "jsxs", "jsxDEV"].includes(
              binding.propertyName?.text ?? binding.name.text,
            )
          )
            elementFactories.add(binding.name.text);
        }
      }
      if (node.moduleSpecifier.text.startsWith(".")) {
        const stem = path.posix.normalize(
          path.posix.join(path.posix.dirname(filename), node.moduleSpecifier.text),
        );
        const importedFile = [stem, `${stem}.ts`, `${stem}.tsx`, `${stem}.js`, `${stem}.mjs`].find(
          (candidate) => cohort.files.has(candidate),
        );
        if (importedFile) {
          const importedSource = cohort.files.get(importedFile).source;
          for (const statement of importedSource.statements) {
            if (!ts.isVariableStatement(statement)) continue;
            for (const declaration of statement.declarationList.declarations) {
              if (
                !ts.isIdentifier(declaration.name) ||
                !declaration.initializer ||
                !ts.isStringLiteral(declaration.initializer)
              )
                continue;
              const binding = bindings.elements.find(
                (item) => (item.propertyName?.text ?? item.name.text) === declaration.name.text,
              );
              if (binding) constants.set(binding.name.text, declaration.initializer.text);
            }
          }
        }
      }
      if (!/(?:@grafana\/i18n(?:\/internal)?|(?:^|\/)i18n)$/.test(node.moduleSpecifier.text))
        continue;
      for (const binding of bindings.elements) {
        const imported = binding.propertyName?.text ?? binding.name.text;
        if (imported === "t") functions.add(binding.name.text);
        if (imported === "Trans") components.add(binding.name.text);
      }
    }
    const literal = (node) =>
      node && (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node))
        ? node.text
        : node && ts.isIdentifier(node)
          ? constants.get(node.text)
          : undefined;
    const visit = (node) => {
      if (
        ts.isCallExpression(node) &&
        ts.isIdentifier(node.expression) &&
        functions.has(node.expression.text)
      ) {
        const key = literal(node.arguments[0]);
        if (key) add(key, literal(node.arguments[1]), filename);
        else
          dynamic.push({
            file: filename,
            line: source.getLineAndCharacterOfPosition(node.getStart()).line + 1,
            expression: node.getText(source),
          });
      }
      if (
        ts.isCallExpression(node) &&
        ((ts.isPropertyAccessExpression(node.expression) &&
          node.expression.name.text === "createElement") ||
          (ts.isIdentifier(node.expression) && elementFactories.has(node.expression.text))) &&
        node.arguments[0] &&
        ts.isIdentifier(node.arguments[0]) &&
        components.has(node.arguments[0].text)
      ) {
        const props = node.arguments[1];
        if (props && ts.isObjectLiteralExpression(props)) {
          const properties = new Map(
            props.properties
              .filter(ts.isPropertyAssignment)
              .map((property) => [
                property.name.getText(source).replace(/^['"]|['"]$/g, ""),
                literal(property.initializer),
              ]),
          );
          const key = properties.get("i18nKey");
          if (key) add(key, properties.get("defaults") ?? properties.get("children"), filename);
          else
            dynamic.push({
              file: filename,
              line: source.getLineAndCharacterOfPosition(node.getStart()).line + 1,
              expression: node.getText(source),
            });
        }
      }
      if (
        (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) &&
        ts.isIdentifier(node.tagName) &&
        components.has(node.tagName.text)
      ) {
        let key;
        let fallback;
        for (const attribute of node.attributes.properties) {
          if (!ts.isJsxAttribute(attribute)) continue;
          const initializer = attribute.initializer;
          const value =
            initializer && ts.isJsxExpression(initializer)
              ? literal(initializer.expression)
              : literal(initializer);
          if (attribute.name.getText(source) === "i18nKey") key = value;
          if (attribute.name.getText(source) === "defaults") fallback = value;
        }
        if (key) add(key, fallback, filename);
        else
          dynamic.push({
            file: filename,
            line: source.getLineAndCharacterOfPosition(node.getStart()).line + 1,
            expression: node.getText(source),
          });
      }
      ts.forEachChild(node, visit);
    };
    visit(source);
  }
  const entries = [];
  for (const entry of [...keys.values()].sort((a, b) => a.key.localeCompare(b.key))) {
    const parts = entry.key.split(".");
    const leaf = parts.pop();
    let group = english;
    for (const part of parts) group = group?.[part];
    const variants =
      group && typeof group === "object"
        ? Object.entries(group).filter(
            ([key, value]) =>
              typeof value === "string" &&
              (key === leaf ||
                (key.startsWith(`${leaf}_`) && /_(?:zero|one|two|few|many|other)$/.test(key))),
          )
        : [];
    if (!variants.length) variants.push([leaf, [...entry.defaults][0] ?? null]);
    for (const [leafKey, value] of variants) {
      const translation = typeof value === "string" ? vietnamese[value] : undefined;
      entries.push({
        key: [...parts, leafKey].join("."),
        english: value,
        hostVietnamese: typeof translation === "string" ? translation : null,
        sameAsEnglish: typeof translation === "string" && translation === value,
        files: [...entry.files].sort(),
        conflictingDefaults: entry.defaults.size > 1 ? [...entry.defaults] : undefined,
      });
    }
  }
  return {
    schemaVersion: 2,
    ref: manifest.ref,
    commit: manifest.commit,
    scope:
      "Retained native source plus module-level import closure of actual UI, Scenes and Data exports used by the host. Includes all branches within reachable modules, so it is a conservative superset of tree-shaken runtime code. Unresolved dynamic translation keys require explicit review.",
    packages: Object.fromEntries(
      Object.entries(cohort.packages).map(([name, info]) => [name, info.version]),
    ),
    requestedExports: cohort.requested,
    sourceFiles: [...cohort.files.keys()].sort(),
    literalKeys: keys.size,
    resourceEntries: entries.length,
    matchedHostVietnamese: entries.filter(
      (entry) => entry.hostVietnamese !== null && !entry.sameAsEnglish,
    ).length,
    unchangedHostEnglish: entries.filter((entry) => entry.sameAsEnglish).length,
    missingHostVietnamese: entries.filter((entry) => entry.hostVietnamese === null).length,
    missingEnglishDefault: entries.filter((entry) => entry.english === null).length,
    dynamic,
    entries,
  };
}

if (process.argv[1] && import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href) {
  const output = process.argv[2];
  if (!output) throw new Error("Usage: translation-inventory.mjs <output.json>");
  const report = translationInventory(
    projectRoot,
    process.argv[3] ? path.resolve(process.argv[3]) : path.join(projectRoot, "node_modules"),
  );
  mkdirSync(path.dirname(path.resolve(output)), { recursive: true });
  writeFileSync(output, `${JSON.stringify(report, null, 2)}\n`);
  console.log(
    `Native translation entries: ${report.resourceEntries}; reusable Vietnamese: ${report.matchedHostVietnamese}; missing: ${report.missingHostVietnamese}; dynamic: ${report.dynamic.length}`,
  );
}
