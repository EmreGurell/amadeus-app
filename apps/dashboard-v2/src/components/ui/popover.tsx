import { withNativeOverlay } from "./native-overlay";
import type { ComponentProps } from "react";
import { Popover as Primitive } from "radix-ui";
import { cn } from "cn";
import { SessionPortal } from "@/components/ui/session-visibility";

export const Popover = withNativeOverlay(Primitive.Root);
export const PopoverTrigger = Primitive.Trigger;
export function PopoverContent({ className, sideOffset = 8, ...props }: ComponentProps<typeof Primitive.Content>) {
  return <SessionPortal><Primitive.Portal><Primitive.Content sideOffset={sideOffset}
    className={cn("z-50 max-h-[min(480px,80vh)] max-w-[calc(100vw-2rem)] overflow-y-auto rounded-lg bg-popover p-3 text-[12px] text-popover-foreground shadow-md ring-1 ring-foreground/10 outline-none", className)} {...props} /></Primitive.Portal></SessionPortal>;
}
