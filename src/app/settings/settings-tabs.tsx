"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";
import { cn } from "@/lib/utils";

const TABS = [
  { href: "/settings/integrations", label: "Integrations" },
  { href: "/settings/ai-model", label: "AI model" },
];

export function SettingsTabs() {
  const pathname = usePathname();
  return (
    <nav className="mx-auto flex w-full max-w-5xl gap-1 px-4 pt-6 sm:px-6">
      {TABS.map((tab) => {
        const active = pathname.startsWith(tab.href);
        return (
          <Link
            key={tab.href}
            href={tab.href}
            aria-current={active ? "page" : undefined}
            className={cn(
              "rounded-full px-3 py-1 text-sm font-medium transition-colors",
              active
                ? "bg-foreground text-background"
                : "text-foreground/70 hover:bg-muted hover:text-foreground",
            )}
          >
            {tab.label}
          </Link>
        );
      })}
    </nav>
  );
}
