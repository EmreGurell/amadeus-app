import type { HTMLAttributes } from "react";

/** Carries the Beautiful UI token scope (`.bui`) so its tokens never leak into the app theme. */
export function BeautifulUI({ className, ...props }: HTMLAttributes<HTMLDivElement>) {
  return <div {...props} className={className ? `bui ${className}` : "bui"} />;
}
