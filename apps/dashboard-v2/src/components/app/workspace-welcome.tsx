import {
  DropdownMenu, DropdownMenuContent, DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { t } from "@amadeus/chat-core/i18n";

const NO_PROJECT = "none";

export interface WelcomeProjectMenu {
  options: { id: number; name: string }[];
  selectedId: number | null;
  onSelect: (id: number | null) => void;
}

// The heading of an empty chat. With a project it names the project, and `projectMenu` lets the name switch it.
export function WorkspaceWelcome({ projectName, projectMenu }: { projectName?: string; projectMenu?: WelcomeProjectMenu }) {
  const project = projectName?.trim();
  return <div className="mx-auto mb-6 flex w-full max-w-xl flex-col items-center px-6 text-center">
    <h2 className="max-w-full select-none text-balance break-words text-[28px] font-normal leading-tight tracking-tight text-foreground">
      {project ? <>{projectMenu ? <ProjectName name={project} menu={projectMenu} /> : project}{" "}{t("için ne yapalım?")}</> : t("Ne üzerinde çalışalım?")}
    </h2>
  </div>;
}

function ProjectName({ name, menu }: { name: string; menu: WelcomeProjectMenu }) {
  return <DropdownMenu>
    <DropdownMenuTrigger aria-label={t("Projeyi değiştir: {name}", { name })}
      className="inline max-w-full rounded-sm break-words whitespace-normal underline decoration-text-dim decoration-dotted decoration-1 underline-offset-[6px] outline-none transition-colors hover:text-muted-foreground focus-visible:ring-1 focus-visible:ring-ring">
      {name}
    </DropdownMenuTrigger>
    <DropdownMenuContent align="center" className="max-h-[320px] overflow-y-auto">
      <DropdownMenuRadioGroup value={menu.selectedId === null ? NO_PROJECT : String(menu.selectedId)}
        onValueChange={(value) => menu.onSelect(value === NO_PROJECT ? null : Number(value))}>
        {menu.options.map((option) => <DropdownMenuRadioItem key={option.id} value={String(option.id)}>{option.name}</DropdownMenuRadioItem>)}
        <DropdownMenuRadioItem value={NO_PROJECT}>{t("Klasörsüz")}</DropdownMenuRadioItem>
      </DropdownMenuRadioGroup>
    </DropdownMenuContent>
  </DropdownMenu>;
}
