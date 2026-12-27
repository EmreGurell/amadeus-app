import { cn } from "cn"
import { Loader2Icon } from "@/components/icons"
import { t } from "@amadeus/chat-core/i18n";

function Spinner({ className, ...props }: React.ComponentProps<"svg">) {
  return (
    <Loader2Icon data-slot="spinner" role="status" aria-label={t("Loading")} className={cn("size-4 animate-spin", className)} {...props} />
  )
}

export { Spinner }
