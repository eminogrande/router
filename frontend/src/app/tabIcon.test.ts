import { existsSync, readFileSync, readdirSync } from "node:fs";
import { basename, dirname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const APP_DIR = dirname(fileURLToPath(import.meta.url));
const FRONTEND_DIR = resolve(APP_DIR, "..", "..");
const PUBLIC_DIR = join(FRONTEND_DIR, "public");

// Next treats these names as file-based icon metadata and injects them ahead of
// `metadata.icons`, so a leftover file silently wins the tab.
const FILE_ICON = /^(favicon\.ico|icon\.[a-z0-9]+|apple-icon\.[a-z0-9]+)$/i;
const PUBLIC_TAB_ASSET = /^(favicon|android-chrome|apple-touch-icon|mstile)[^/]*\.(ico|png|svg)$/i;

function filesUnder(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap(entry => {
    const path = join(dir, entry.name);
    return entry.isDirectory() ? filesUnder(path) : [path];
  });
}

function luminance(hex: string): number {
  const channels = hex
    .replace("#", "")
    .match(/.{2}/g)!
    .map(channel => Number.parseInt(channel, 16) / 255)
    .map(value => (value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4));
  return 0.2126 * channels[0] + 0.7152 * channels[1] + 0.0722 * channels[2];
}

describe("browser tab icon", () => {
  it("leaves no file-based icon that Next would inject ahead of metadata", () => {
    const offenders = filesUnder(APP_DIR)
      .filter(file => FILE_ICON.test(basename(file)))
      .map(file => relative(FRONTEND_DIR, file));
    expect(offenders).toEqual([]);
  });

  it("links one cache-busted /ui/ asset that exists in public/", async () => {
    const { ROUTER_TAB_ICON_REVISION, ROUTER_TAB_ICONS } = await import("./tabIcon");
    const icons = ROUTER_TAB_ICONS.icon;
    expect(icons.length).toBeGreaterThan(0);

    for (const icon of icons) {
      const url = icon.url.split("#")[0];
      expect(url).toMatch(/^\/ui\/[\w.-]+\.svg\?v=[\w.-]+$/);
      expect(url.endsWith(`?v=${ROUTER_TAB_ICON_REVISION}`)).toBe(true);
      expect(existsSync(join(PUBLIC_DIR, url.slice("/ui/".length).split("?")[0]))).toBe(true);
    }
  });

  it("draws only the high-contrast yellow/black 402 mark at a 16px grid", () => {
    const svg = readFileSync(join(PUBLIC_DIR, "favicon.svg"), "utf8");
    expect(svg).toContain('viewBox="0 0 16 16"');
    expect(svg).toContain('<rect width="16" height="16"');

    const inks = [
      ...new Set([...svg.matchAll(/#([0-9a-f]{6})\b/gi)].map(match => match[1].toLowerCase())),
    ];
    expect(inks.sort()).toEqual(["0a0a0a", "ffd60a"]);

    const ratio =
      (Math.max(luminance("#FFD60A"), luminance("#0A0A0A")) + 0.05) /
      (Math.min(luminance("#FFD60A"), luminance("#0A0A0A")) + 0.05);
    expect(ratio).toBeGreaterThanOrEqual(7);
  });

  it("keeps public/ free of stale tab icons and wires layout metadata to the mark", () => {
    const stale = filesUnder(PUBLIC_DIR)
      .filter(file => PUBLIC_TAB_ASSET.test(basename(file)))
      .map(file => basename(file));
    expect(stale).toEqual(["favicon.svg"]);

    const layout = readFileSync(join(APP_DIR, "layout.tsx"), "utf8");
    expect(layout).toContain('import { ROUTER_TAB_ICONS } from "./tabIcon";');
    expect(layout).toContain("icons: ROUTER_TAB_ICONS");
  });
});
