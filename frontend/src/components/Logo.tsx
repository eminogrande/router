import { ExternalIcon, ExternalIconType } from "@/shared/components/atoms/ExternalIcon";

import Link from "next/link";

interface LogoProps {
  href?: string;
}

export function Logo({ href = "/" }: LogoProps) {
  return (
    <Link href={href} className="inline-flex shrink-0 items-center gap-2" aria-label="402 Router">
      <ExternalIcon type={ExternalIconType.WeaveRouter} className="size-8" alt="" />
      <span className="font-display text-sm font-semibold text-foreground">402 Router</span>
    </Link>
  );
}
