import Link from "next/link";

interface LogoProps {
  href?: string;
}

// basePath is "/ui" (see next.config.ts). Hardcoded so it works in both
// next dev (where next/image's basePath rewrite isn't reliable with our
// unoptimized + dev-rewrites combo) and the static /ui export.
const LOGO_SRC = "/ui/402-router-logo.svg";

export function Logo({ href = "/" }: LogoProps) {
  return (
    <Link
      href={href}
      className="inline-flex shrink-0 items-center gap-2"
      aria-label="402 Router"
    >
      {/* eslint-disable-next-line @next/next/no-img-element */}
      <img
        src={LOGO_SRC}
        alt=""
        width={32}
        height={32}
        className="size-8 shrink-0 grow-0 rounded-lg"
      />
      <span className="font-display text-sm font-semibold text-foreground">402 Router</span>
    </Link>
  );
}
