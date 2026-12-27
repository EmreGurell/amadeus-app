import { Package } from "@/components/icons";
import { CustomizeSection } from "@/components/app/customize/customize-list";
import { CustomizeCard } from "@/components/app/customize/customize-card";
import { STORE_GRID } from "@/components/app/customize/store-tab";
import { PluginConnections } from "@/components/app/customize/plugin-connections";
import { PluginUpdate } from "@/components/app/customize/plugin-update";
import type { DashboardPlugin } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

export function PluginsSection({ plugins, onToggle, onRemove, onChanged }: {
  plugins: DashboardPlugin[];
  onToggle: (plugin: DashboardPlugin, active: boolean) => Promise<void>;
  onRemove: (plugin: DashboardPlugin) => Promise<void>;
  onChanged: () => Promise<void>;
}) {
  if (plugins.length === 0) return null;
  return (
    <div className="mt-8">
      <CustomizeSection count={plugins.length} title={t("Eklentiler")}>
        <ul className={STORE_GRID}>{plugins.map((plugin) => (
          <CustomizeCard
            key={plugin.id}
            checked={plugin.active}
            icon={<Package aria-hidden="true" size={18} strokeWidth={1.5} />}
            onRemove={() => onRemove(plugin)}
            onToggle={(active) => onToggle(plugin, active)}
            removeLabel={t("Kaldır")}
            statusText={plugin.active ? t("Etkin") : t("Devre dışı")}
            subtitle={t("{part}{skillcount} beceri · {source}", { part: plugin.commit ? `${plugin.commit} · ` : "", skillcount: plugin.skill_count, source: plugin.source })}
            title={plugin.name}
            toggleLabel={`${plugin.name}: ${plugin.active ? t("Devre dışı bırak") : t("Etkinleştir")}`}
            warning={plugin.cleanup_failed
              ? t("Temizlik başarısız · yeniden kaldırmayı dene")
              : plugin.unfinished_update
                ? t("Yarım kalmış bir güncelleme var; 'Güncellemeyi denetle' ile tamamla.")
                : undefined}
          >
            <PluginUpdate onChanged={onChanged} plugin={plugin} />
            <PluginConnections onChanged={onChanged} plugin={plugin} />
          </CustomizeCard>
        ))}</ul>
      </CustomizeSection>
    </div>
  );
}
