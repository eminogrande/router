/** Bump when the mark changes: public/ files are not content-hashed by the static export,
 * so the query string is what makes browsers fetch the new icon under /ui/. */
export const ROUTER_TAB_ICON_REVISION = "compass-1";

// The favicon lives in public/ rather than the app directory so no file-based icon
// metadata can be injected ahead of this one. Older browsers can still request /favicon.ico.
export const ROUTER_TAB_ICONS = {
  apple: {
    url: `/ui/apple-touch-icon.png?v=${ROUTER_TAB_ICON_REVISION}`,
    sizes: "180x180",
    type: "image/png",
  },
  icon: [
    {
      url: `/ui/favicon.svg?v=${ROUTER_TAB_ICON_REVISION}`,
      type: "image/svg+xml",
      sizes: "any",
    },
  ],
};
