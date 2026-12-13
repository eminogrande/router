/** Bump when the mark changes: public/ files are not content-hashed by the static export,
 * so the query string is what makes browsers fetch the new icon under /ui/. */
export const ROUTER_TAB_ICON_REVISION = "402-yellow-1";

// The favicon lives in public/ rather than the app directory so no file-based icon
// metadata can be injected ahead of this one. The viewBox is a 16px grid, which keeps
// the 402 sharp on a 16px tab.
export const ROUTER_TAB_ICONS: {
  icon: { sizes: string; type: string; url: string }[];
} = {
  icon: [
    {
      url: `/ui/favicon.svg?v=${ROUTER_TAB_ICON_REVISION}`,
      type: "image/svg+xml",
      sizes: "any",
    },
  ],
};
