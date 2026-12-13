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
    expect(icons).toHaveLength(1);
    expect(ROUTER_TAB_ICON_REVISION).toMatch(/^compass-/);

    for (const icon of icons) {
      const url = icon.url.split("#")[0];
      expect(url).toMatch(/^\/ui\/[\w.-]+\.svg\?v=[\w.-]+$/);
      expect(url.endsWith(`?v=${ROUTER_TAB_ICON_REVISION}`)).toBe(true);
      expect(existsSync(join(PUBLIC_DIR, url.slice("/ui/".length).split("?")[0]))).toBe(true);
    }
  });

  it("uses the same font-independent 🧭 on tabs, dashboard, charts, feedback and GitHub", async () => {
    const { ROUTER_MARK_SRC } =
      await import("../shared/components/atoms/ExternalIcon/routerMarkImages");
    const svg = readFileSync(join(PUBLIC_DIR, "favicon.svg"), "utf8");
    expect(svg).toContain("🧭");
    expect(svg).toContain("<path");
    expect(svg).not.toMatch(/<text|<script|<image/);
    expect(ROUTER_MARK_SRC).toBe(
      `data:image/svg+xml;base64,${Buffer.from(svg).toString("base64")}`,
    );
    for (const asset of [
      "public/402-router-logo.svg",
      "../docs/assets/402-router-logo.svg",
      "../internal/api/feedback/static/weave.svg",
    ]) {
      expect(readFileSync(join(FRONTEND_DIR, asset), "utf8")).toBe(svg);
    }
  });

  it("exports Apple and legacy browser icons without replacing the SVG tab icon", async () => {
    const { ROUTER_TAB_ICON_REVISION, ROUTER_TAB_ICONS } = await import("./tabIcon");
    expect(ROUTER_TAB_ICONS.apple).toEqual({
      url: `/ui/apple-touch-icon.png?v=${ROUTER_TAB_ICON_REVISION}`,
      sizes: "180x180",
      type: "image/png",
    });
    const png = readFileSync(join(PUBLIC_DIR, "apple-touch-icon.png"));
    expect([png.readUInt32BE(16), png.readUInt32BE(20)]).toEqual([180, 180]);
    const ico = readFileSync(join(PUBLIC_DIR, "favicon.ico"));
    expect(ico.readUInt32LE(0)).toBe(65536);
    expect(ico.readUInt16LE(4)).toBeGreaterThanOrEqual(2);
  });

  it("keeps public/ free of stale tab icons and wires layout metadata to the mark", () => {
    const stale = filesUnder(PUBLIC_DIR)
      .filter(file => PUBLIC_TAB_ASSET.test(basename(file)))
      .map(file => basename(file));
    expect(stale.sort()).toEqual(["apple-touch-icon.png", "favicon.ico", "favicon.svg"]);

    const layout = readFileSync(join(APP_DIR, "layout.tsx"), "utf8");
    expect(layout).toContain('import { ROUTER_TAB_ICONS } from "./tabIcon";');
    expect(layout).toContain("icons: ROUTER_TAB_ICONS");
  });
});
