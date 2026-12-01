#!/usr/bin/env node
// Backfill or sync localized release notes from docs/release-notes/v<ver>[.<lang>].md
// to the unified release center (hoxi.dev) without overwriting existing binary
// assets or Sparkle signatures.
//
// Usage:
//   HOXI_RELEASE_KEY=... node scripts/sync-release-locales.mjs --versions 0.7.10,0.7.9 --dry-run
//   HOXI_RELEASE_KEY=... node scripts/sync-release-locales.mjs --versions 0.7.10,0.7.9
import fs from "node:fs";
import path from "node:path";
import { normalizeVersion } from "./release-artifact.mjs";
import {
  APP_KEY,
  DEFAULT_RELEASE_API_URL,
  buildReleaseLocales,
  loadLocalizedReleaseNotes,
} from "./release-publisher.mjs";

function parseArgs(argv) {
  const opts = {
    versions: [],
    appKey: APP_KEY,
    channel: "stable",
    notesDir: "docs/release-notes",
    apiUrl: process.env.HOXI_RELEASE_API_URL || DEFAULT_RELEASE_API_URL,
    key: process.env.HOXI_RELEASE_KEY || "",
    dryRun: false,
  };
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "--dry-run") {
      opts.dryRun = true;
    } else if (arg === "--versions" && argv[i + 1]) {
      opts.versions.push(...argv[++i].split(",").map(s => s.trim()).filter(Boolean));
    } else if (arg === "--app" && argv[i + 1]) {
      opts.appKey = argv[++i].trim();
    } else if (arg === "--channel" && argv[i + 1]) {
      opts.channel = argv[++i].trim();
    } else if (arg === "--notes-dir" && argv[i + 1]) {
      opts.notesDir = argv[++i].trim();
    } else if (arg === "--api-url" && argv[i + 1]) {
      opts.apiUrl = argv[++i].trim();
    } else if (arg === "--key" && argv[i + 1]) {
      opts.key = argv[++i].trim();
    } else if (arg === "-h" || arg === "--help") {
      console.log("Usage: node scripts/sync-release-locales.mjs --versions 0.7.10,0.7.9 [--dry-run] [--api-url URL] [--key KEY]");
      process.exit(0);
    } else {
      throw new Error(`Unknown argument: ${arg}`);
    }
  }
  return opts;
}

function discoverVersions(notesDir) {
  if (!fs.existsSync(notesDir)) return [];
  const versions = new Set();
  for (const name of fs.readdirSync(notesDir)) {
    const match = name.match(/^v(\d+\.\d+\.\d+)\.zh\.md$/);
    if (match) versions.add(match[1]);
  }
  return Array.from(versions);
}

async function main() {
  const opts = parseArgs(process.argv.slice(2));
  const versions = (opts.versions.length ? opts.versions : discoverVersions(opts.notesDir))
    .map(normalizeVersion);

  if (!versions.length) {
    console.log("No localized release notes discovered to sync.");
    return;
  }

  const baseUrl = opts.apiUrl.replace(/\/+$/, "");
  const listUrl = `${baseUrl}?app=${encodeURIComponent(opts.appKey)}&channel=${encodeURIComponent(opts.channel)}&lang=en&limit=100`;
  const listRes = await fetch(listUrl, { signal: AbortSignal.timeout(30_000) });
  if (!listRes.ok) {
    throw new Error(`Failed to read existing releases from ${listUrl}: HTTP ${listRes.status}`);
  }
  const listData = await listRes.json();
  const existingByVersion = new Map(
    (listData?.releases || []).map(item => [normalizeVersion(item.version), item]),
  );

  for (const version of versions) {
    const existing = existingByVersion.get(version);
    if (!existing) {
      console.warn(`! Skipping v${version}: not found on ${baseUrl} for ${opts.appKey}`);
      continue;
    }
    const { notes, localesNotes } = loadLocalizedReleaseNotes(version, { notesDir: opts.notesDir });
    const title = existing.name || `Hoxi Desktop v${version}`;
    const locales = buildReleaseLocales(title, { notes, localesNotes });
    const localeKeys = Object.keys(locales);

    const payload = {
      appKey: opts.appKey,
      appName: "Hoxi Desktop",
      channel: opts.channel,
      version,
      name: title,
      tagName: existing.tag_name || `v${version}`,
      ...(existing.commit ? { commit: existing.commit } : {}),
      htmlUrl: existing.html_url || `https://github.com/hoxiai/hoxi/releases/tag/v${version}`,
      mandatory: Boolean(existing.mandatory),
      ...(existing.releasedAt ? { releasedAt: existing.releasedAt } : {}),
      locales,
      assets: existing.assets || [],
      ...(existing.metaData ? { metaData: existing.metaData } : {}),
      ...(opts.dryRun ? { dryRun: true } : {}),
    };

    if (opts.dryRun) {
      console.log(`[dry-run] v${version}: locales=${localeKeys.join(",")} assets=${payload.assets.length}`);
      continue;
    }

    if (!opts.key.trim()) {
      throw new Error("HOXI_RELEASE_KEY (or --key) is required when not running with --dry-run");
    }

    const res = await fetch(baseUrl, {
      method: "POST",
      redirect: "error",
      signal: AbortSignal.timeout(60_000),
      headers: {
        "Content-Type": "application/json",
        Authorization: `Bearer ${opts.key}`,
        "x-release-key": opts.key,
      },
      body: JSON.stringify(payload),
    });
    if (!res.ok) {
      throw new Error(`Failed to sync v${version}: HTTP ${res.status}`);
    }
    const out = await res.json();
    if (out?.code !== 0 && out?.success !== true) {
      throw new Error(`Release API rejected v${version}: ${JSON.stringify(out)}`);
    }
    console.log(`✓ Synced v${version}: locales=${localeKeys.join(",")}`);
  }
}

main().catch((error) => {
  console.error(error?.message || error);
  process.exitCode = 1;
});
