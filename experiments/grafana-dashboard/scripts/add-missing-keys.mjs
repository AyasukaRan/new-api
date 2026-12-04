import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { createHash } from "node:crypto";
import { nativeTranslationSources, readScenesLocale } from "./native-translation-sources.mjs";
import { translationInventory } from "./translation-inventory.mjs";
import { vietnameseTranslations } from "./native-vietnamese.mjs";
import {
  officialPluralSupplements,
  officialSupplements,
  nativeTimePickerOverrides,
} from "./native-official-supplements.mjs";

const rootDirectory = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const officialLanguages = ["en-US", "zh-Hans", "zh-Hant", "fr-FR", "ja-JP", "ru-RU"];

/** Generate all seven native namespaces together; upstream locales remain unchanged in vendor. */
export function generateNativeTranslations(
  root = rootDirectory,
  { check = false, nodeModules = path.join(root, "node_modules") } = {},
) {
  const manifest = JSON.parse(readFileSync(path.join(root, "upstream/manifest.json"), "utf8"));
  const vendor = path.join(root, manifest.output);
  const lock = JSON.parse(readFileSync(path.join(vendor, ".upstream-lock.json"), "utf8"));
  const inventory = translationInventory(root, nodeModules);
  if (inventory.dynamic.length)
    throw new Error(
      `Review ${inventory.dynamic.length} dynamic native translation keys before generating locales`,
    );
  const cohort = nativeTranslationSources(root, manifest, lock, nodeModules);
  const expectedVersions = JSON.parse(
    readFileSync(path.join(root, "package.json"), "utf8"),
  ).dependencies;
  for (const [name, info] of Object.entries(cohort.packages)) {
    if (info.version !== expectedVersions[name])
      throw new Error(
        `Native translation dependency mismatch: ${name} ${info.version}, expected ${expectedVersions[name]}`,
      );
  }
  const resources = new Map();
  for (const language of officialLanguages) {
    const native = JSON.parse(
      readFileSync(path.join(vendor, "public/locales", language, "grafana.json"), "utf8"),
    );
    const scenes = readScenesLocale(cohort.packages["@grafana/scenes"].root, language);
    for (const key of Object.keys(scenes))
      if (key in native) throw new Error(`Conflicting native/Scenes translation root: ${key}`);
    resources.set(language, { ...native, ...scenes });
  }
  const vietnamese = {};
  const missing = [];
  const sources = {};
  const placeholders = (value) =>
    [...value.matchAll(/{{\s*([^}]+?)\s*}}|<\/?(?:\d+|br)\s*\/?>/g)]
      .map((match) => match[1]?.trim() ?? match[0].replace(/\s/g, ""))
      .sort()
      .join("|");
  for (const entry of inventory.entries) {
    const own = vietnameseTranslations[entry.english];
    const reusable =
      entry.hostVietnamese && !entry.sameAsEnglish ? entry.hostVietnamese : undefined;
    const value = reusable ?? own;
    if (!entry.english || value === undefined) {
      missing.push({ key: entry.key, english: entry.english });
      continue;
    }
    if (placeholders(entry.english) !== placeholders(value))
      throw new Error(`Interpolation mismatch in Vietnamese: ${entry.key}`);
    const parts = entry.key.split(".");
    const leaf = parts.pop();
    let target = vietnamese;
    for (const part of parts) target = target[part] ??= {};
    target[leaf] = value;
    sources[entry.key] =
      reusable !== undefined ? "host-existing-vietnamese" : "host-native-supplement";
  }
  if (missing.length)
    throw new Error(
      `Missing ${missing.length} Vietnamese translations:\n${missing.map((entry) => `${entry.key}\t${entry.english}`).join("\n")}`,
    );
  resources.set("vi", vietnamese);
  const canonical = (value) =>
    typeof value === "object" && value !== null
      ? Object.fromEntries(
          Object.keys(value)
            .sort()
            .map((key) => [key, canonical(value[key])]),
        )
      : value;
  const outputs = new Map();
  const coverage = {};
  const officialAdditions = {};
  const missingOfficial = [];
  const hostLanguages = {
    "en-US": "en",
    "zh-Hans": "zh",
    "zh-Hant": "zh-TW",
    "fr-FR": "fr",
    "ja-JP": "ja",
    "ru-RU": "ru",
  };
  const englishEntries = new Map(inventory.entries.map((entry) => [entry.key, entry]));
  for (const [language, resource] of resources) {
    const hostFile =
      hostLanguages[language] &&
      path.resolve(root, "../../web/src/i18n/locales", `${hostLanguages[language]}.json`);
    const host =
      hostFile && existsSync(hostFile)
        ? JSON.parse(readFileSync(hostFile, "utf8")).translation
        : {};
    const required = new Map();
    for (const entry of inventory.entries) {
      const plural = entry.key.match(/_(zero|one|two|few|many|other)$/);
      const base = plural ? entry.key.slice(0, -plural[0].length) : entry.key;
      const pluralCategories = new Intl.PluralRules(language, {
        type: base.endsWith("_ordinal") ? "ordinal" : "cardinal",
      }).resolvedOptions().pluralCategories;
      for (const key of plural
        ? pluralCategories.map((category) => `${base}_${category}`)
        : [entry.key]) {
        required.set(key, {
          ...entry,
          key,
          english: (englishEntries.get(key) ?? englishEntries.get(`${base}_other`) ?? entry)
            .english,
        });
      }
    }
    for (const entry of required.values()) {
      const value = entry.key.split(".").reduce((object, part) => object?.[part], resource);
      // Upstream intentionally uses an empty suffix for languages without English-style ordinals.
      if (typeof value === "string" && (value || entry.key.includes(".ordinal-suffix_ordinal_")))
        continue;
      const existing =
        officialPluralSupplements[language]?.[entry.key] ??
        (host[entry.english] && host[entry.english] !== entry.english
          ? host[entry.english]
          : (officialSupplements[language]?.[entry.english] ??
            (language === "en-US" ? entry.english : undefined)));
      if (
        typeof existing === "string" &&
        existing &&
        placeholders(existing) === placeholders(entry.english)
      ) {
        const parts = entry.key.split(".");
        const leaf = parts.pop();
        let target = resource;
        for (const part of parts) target = target[part] ??= {};
        target[leaf] = existing;
        (officialAdditions[language] ??= {})[entry.key] =
          host[entry.english] === existing
            ? "host-existing-translation"
            : language === "en-US"
              ? "native-source-default"
              : "host-native-supplement";
      } else missingOfficial.push({ language, key: entry.key, english: entry.english });
    }
    const selected = {};
    for (const key of required.keys()) {
      const parts = key.split(".");
      const value = parts.reduce((object, part) => object?.[part], resource);
      const override = nativeTimePickerOverrides[language]?.[key];
      if (override !== undefined && placeholders(override) !== placeholders(value))
        throw new Error(`Interpolation mismatch in time picker: ${language} ${key}`);
      const leaf = parts.pop();
      let target = selected;
      for (const part of parts) target = target[part] ??= {};
      target[leaf] = override ?? value;
    }
    const text = `${JSON.stringify(canonical(selected), null, 2)}\n`;
    outputs.set(`locales/${language}/grafana.json`, text);
    coverage[language] = {
      requiredEntries: required.size,
      sha256: createHash("sha256").update(text).digest("hex"),
    };
  }
  if (missingOfficial.length)
    throw new Error(
      `Missing ${missingOfficial.length} official native translations:\n${missingOfficial.map((entry) => `${entry.language}\t${entry.key}\t${entry.english}`).join("\n")}`,
    );
  outputs.set(
    "locales/coverage.json",
    `${JSON.stringify(
      {
        schemaVersion: 1,
        upstream: { ref: manifest.ref, commit: manifest.commit },
        packages: inventory.packages,
        scope: inventory.scope,
        requestedExports: inventory.requestedExports,
        sourceFiles: inventory.sourceFiles,
        coverage,
        vietnameseSources: sources,
        officialAdditions,
        hostOverrides: nativeTimePickerOverrides,
        notice:
          "Six merged official Grafana and Scenes language packs plus a host-owned Vietnamese supplement. Generated by scripts/add-missing-keys.mjs; original upstream catalogs remain in vendor and installed npm packages.",
      },
      null,
      2,
    )}\n`,
  );
  for (const [filename, text] of outputs) {
    const destination = path.join(root, filename);
    if (check) {
      if (!existsSync(destination) || readFileSync(destination, "utf8") !== text)
        throw new Error(
          `Native translations are stale: ${filename}. Run scripts/add-missing-keys.mjs and review the generated changes.`,
        );
    } else {
      mkdirSync(path.dirname(destination), { recursive: true });
      writeFileSync(destination, text);
    }
  }
  return {
    entries: inventory.resourceEntries,
    languages: resources.size,
    generatedFiles: [...outputs.keys()],
  };
}

if (process.argv[1] && import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href) {
  const options = {};
  const args = process.argv.slice(2);
  for (let index = 0; index < args.length; index++) {
    if (args[index] === "--check") options.check = true;
    else if (args[index] === "--node-modules" && args[index + 1])
      options.nodeModules = path.resolve(args[++index]);
    else
      throw new Error(
        "Usage: add-missing-keys.mjs [--check] [--node-modules <resolved dependency directory>]",
      );
  }
  const result = generateNativeTranslations(rootDirectory, options);
  console.log(
    `Native translations: ${result.entries} entries across ${result.languages} languages; ${options.check ? "verified" : "generated"}`,
  );
}
