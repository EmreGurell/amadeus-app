import * as React from "react";
import { Switch as SwitchPrimitive } from "radix-ui";
import { cn } from "cn";

function Switch({ className, ...props }: React.ComponentProps<typeof SwitchPrimitive.Root>) {
  return <SwitchPrimitive.Root
    className={cn("peer relative inline-flex h-5 w-9 shrink-0 cursor-pointer items-center rounded-full bg-[#48484a] transition-colors data-[state=checked]:bg-[var(--customize-accent)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-40", className)}
    {...props}
  >
    <SwitchPrimitive.Thumb className="pointer-events-none block size-4 translate-x-[2px] rounded-full bg-white transition-transform data-[state=checked]:translate-x-[18px] data-[state=checked]:bg-[var(--customize-primary-ink)]" />
  </SwitchPrimitive.Root>;
}

export { Switch };
