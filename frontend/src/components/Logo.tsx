import Link from "next/link";

interface LogoProps {
  href?: string;
}

// Text-only wordmark: this fork ships no third-party logo image.
export function Logo({ href = "/" }: LogoProps) {
  return (
    <Link href={href} className="inline-flex shrink-0" aria-label="402 Router">
      <span className="font-display text-sm font-semibold text-foreground">402 Router</span>
    </Link>
  );
}
