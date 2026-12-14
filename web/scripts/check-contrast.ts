// web/scripts/check-contrast.ts
// Zero-dependency WCAG 2.x contrast audit across every Hoxi light/dark color scheme.
import { existsSync, readFileSync } from "node:fs";
import { resolve } from "node:path";

type RGB = [number, number, number];
type RGBA = [number, number, number, number];
type DeclMap = Map<string, string>;

const WEB_ROOT = existsSync(resolve(process.cwd(), "src/styles.css"))
  ? process.cwd()
  : resolve(process.cwd(), "web");
const TOKEN_FILES = ["src/styles.css", "src/themes-acg.css"];

const SCHEMES = [
  "blue",
  "studio",
  "classic",
  "warm",
  "midnight",
  "sakura",
  "cyber",
  "obsidian",
] as const;

interface ContrastRule {
  fg: string;
  on: string[];
  minRatio: number;
}

const CONTRAST_RULES: ContrastRule[] = [
  { fg: "--text-primary", on: ["--bg-canvas", "--bg-panel", "--bg-elevated", "--bg-code"], minRatio: 4.5 },
  { fg: "--text-secondary", on: ["--bg-canvas", "--bg-panel", "--bg-elevated"], minRatio: 4.5 },
  { fg: "--text-muted", on: ["--bg-canvas", "--bg-panel"], minRatio: 4.5 },
  { fg: "--accent-text", on: ["--bg-panel", "--accent-surface"], minRatio: 4.5 },
  { fg: "--accent-foreground", on: ["--accent-primary"], minRatio: 4.5 },
  { fg: "--ok-text", on: ["--bg-panel", "--ok-surface"], minRatio: 4.5 },
  { fg: "--warn-text", on: ["--bg-panel", "--warn-surface"], minRatio: 4.5 },
  { fg: "--danger-text", on: ["--bg-panel", "--danger-surface"], minRatio: 4.5 },
  { fg: "--info-text", on: ["--bg-panel", "--info-surface"], minRatio: 4.5 },
  { fg: "--violet-text", on: ["--bg-panel", "--violet-surface"], minRatio: 4.5 },
];

function stripComments(css: string): string {
  return css.replace(/\/\*[\s\S]*?\*\//g, "");
}

function parseTopLevelBlocks(css: string): Map<string, DeclMap> {
  const clean = stripComments(css);
  const blocks = new Map<string, DeclMap>();
  let pos = 0;
  while (pos < clean.length) {
    const open = clean.indexOf("{", pos);
    if (open < 0) break;
    let depth = 1;
    let close = open + 1;
    while (close < clean.length && depth > 0) {
      if (clean[close] === "{") depth++;
      else if (clean[close] === "}") depth--;
      close++;
    }
    const selector = clean.slice(pos, open).replace(/\s+/g, " ").trim();
    const body = clean.slice(open + 1, close - 1);
    pos = close;
    if (selector.startsWith("@")) continue;
    let map = blocks.get(selector);
    if (!map) {
      map = new Map<string, string>();
      blocks.set(selector, map);
    }
    for (const m of body.matchAll(/(--[\w-]+)\s*:\s*([^;]+);/g)) {
      map.set(m[1], m[2].replace(/\s+/g, " ").trim());
    }
  }
  return blocks;
}

function parseRGBA(raw: string): RGBA | null {
  const s = raw.trim().toLowerCase();
  const hexMatch = /^#([0-9a-f]{3}|[0-9a-f]{4}|[0-9a-f]{6}|[0-9a-f]{8})$/.exec(s);
  if (hexMatch) {
    const h = hexMatch[1];
    const full = h.length <= 4 ? [...h].map((c) => c + c).join("") : h;
    const r = parseInt(full.slice(0, 2), 16);
    const g = parseInt(full.slice(2, 4), 16);
    const b = parseInt(full.slice(4, 6), 16);
    const a = full.length === 8 ? parseInt(full.slice(6, 8), 16) / 255 : 1;
    return [r, g, b, a];
  }
  const rgbMatch =
    /^rgba?\(\s*(\d+(?:\.\d+)?)\s*[, ]\s*(\d+(?:\.\d+)?)\s*[, ]\s*(\d+(?:\.\d+)?)(?:\s*[,/]\s*(\d+(?:\.\d+)?)(%?))?\s*\)$/.exec(
      s,
    );
  if (!rgbMatch) return null;
  const alpha = rgbMatch[4] === undefined ? 1 : Number(rgbMatch[4]) / (rgbMatch[5] ? 100 : 1);
  return [Number(rgbMatch[1]), Number(rgbMatch[2]), Number(rgbMatch[3]), alpha];
}

function compositeOver(fg: RGBA, bg: RGB): RGB {
  const a = Math.max(0, Math.min(1, fg[3]));
  return [
    fg[0] * a + bg[0] * (1 - a),
    fg[1] * a + bg[1] * (1 - a),
    fg[2] * a + bg[2] * (1 - a),
  ];
}

function relativeLuminance([r, g, b]: RGB): number {
  const [lr, lg, lb] = [r, g, b].map((v) => {
    const c = v / 255;
    return c <= 0.03928 ? c / 12.92 : Math.pow((c + 0.055) / 1.055, 2.4);
  });
  return 0.2126 * lr + 0.7152 * lg + 0.0722 * lb;
}

function contrastRatio(a: RGB, b: RGB): number {
  const l1 = relativeLuminance(a);
  const l2 = relativeLuminance(b);
  return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
}

function resolveColorToken(
  tokens: DeclMap,
  name: string,
  basePanel: RGB | null,
  seen = new Set<string>(),
): RGB | null {
  if (seen.has(name)) return null;
  seen.add(name);
  const raw = tokens.get(name);
  if (!raw) return null;
  const varMatch = /^var\(\s*(--[\w-]+)\s*\)$/.exec(raw);
  if (varMatch) {
    return resolveColorToken(tokens, varMatch[1], basePanel, seen);
  }
  const rgba = parseRGBA(raw);
  if (!rgba) return null;
  if (rgba[3] < 1) {
    if (!basePanel) return null;
    return compositeOver(rgba, basePanel);
  }
  return [rgba[0], rgba[1], rgba[2]];
}

function mergeMaps(...maps: Array<DeclMap | undefined>): DeclMap {
  const out: DeclMap = new Map();
  for (const m of maps) {
    if (!m) continue;
    for (const [k, v] of m) out.set(k, v);
  }
  return out;
}

function main() {
  const combined = TOKEN_FILES.map((f) => readFileSync(resolve(WEB_ROOT, f), "utf8")).join("\n");
  const blocks = parseTopLevelBlocks(combined);
  const rootLight = blocks.get(":root");
  const rootDark = blocks.get(":root.dark");
  if (!rootLight || !rootDark) {
    console.error("[contrast-check] ✗ Missing :root or :root.dark token block in src/styles.css");
    process.exit(1);
  }

  const failures: string[] = [];
  let checkedPairs = 0;

  for (const scheme of SCHEMES) {
    for (const mode of ["light", "dark"] as const) {
      const schemeLight = scheme === "blue" ? undefined : blocks.get(`:root[data-color-scheme="${scheme}"]`);
      const schemeDark = scheme === "blue" ? undefined : blocks.get(`:root.dark[data-color-scheme="${scheme}"]`);
      const tokens =
        mode === "light"
          ? mergeMaps(rootLight, schemeLight)
          : mergeMaps(rootLight, rootDark, schemeLight, schemeDark);

      const panelRGB = resolveColorToken(tokens, "--bg-panel", null);
      if (!panelRGB) {
        failures.push(`[${scheme}/${mode}] --bg-panel must resolve to an opaque color`);
        continue;
      }

      for (const rule of CONTRAST_RULES) {
        for (const bgToken of rule.on) {
          const bgRGB = resolveColorToken(tokens, bgToken, panelRGB);
          const fgRGB = resolveColorToken(tokens, rule.fg, bgRGB ?? panelRGB);
          if (!bgRGB || !fgRGB) {
            failures.push(`[${scheme}/${mode}] cannot resolve ${rule.fg} on ${bgToken}`);
            continue;
          }
          checkedPairs++;
          const ratio = contrastRatio(fgRGB, bgRGB);
          if (ratio < rule.minRatio) {
            failures.push(
              `[${scheme}/${mode}] ${rule.fg} (${tokens.get(rule.fg)}) on ${bgToken} (${tokens.get(bgToken)}) = ${ratio.toFixed(2)}:1 < ${rule.minRatio}:1`,
            );
          }
        }
      }
    }
  }

  if (failures.length > 0) {
    console.error(`[contrast-check] ✗ ${failures.length} WCAG contrast violation(s) found:`);
    for (const f of failures) console.error(`  - ${f}`);
    process.exit(1);
  }
  console.log(
    `[contrast-check] ✓ Verified ${checkedPairs} token pairs across ${SCHEMES.length * 2} palettes (WCAG AA >= 4.5:1).`,
  );
}

main();
