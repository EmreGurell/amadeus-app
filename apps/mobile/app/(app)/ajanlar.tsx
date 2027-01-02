import { Redirect, useFocusEffect, useRouter } from 'expo-router';
import { useCallback, useMemo, useState } from 'react';
import { Alert } from 'react-native';
import type { Agent } from '../../src/domain/entities.ts';
import { agentsView } from '../../src/presentation/agents-view.ts';
import { AgentsList } from '../../src/presentation/components/AgentsList.tsx';
import { PopMenu } from '../../src/presentation/components/PopMenu.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { confirmDelete } from '../../src/presentation/confirm-delete.ts';
import { container } from '../../src/presentation/container.ts';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { useControlList } from '../../src/presentation/hooks/use-control-list.ts';
import { icons } from '../../src/presentation/navigation.ts';

export default function Agents() {
  const router = useRouter();
  const { config } = useConnectionConfig();
  const control = useControlList(config ?? null);
  const view = useMemo(() => agentsView(control.tasks, control.agents), [control.tasks, control.agents]);
  const [menu, setMenu] = useState<{ bot: Agent; y: number; open: boolean } | null>(null);
  // Back from a bot's page: what was changed there shows at once.
  useFocusEffect(useCallback(() => { void control.refresh(); }, [config?.baseUrl, config?.deviceToken]));
  const chat = (agent: Agent) => router.dismissTo(`/?agent=${encodeURIComponent(agent.id)}&fresh=${Date.now()}` as never);
  const close = () => setMenu((now) => now && { ...now, open: false });
  const remove = async (bot: Agent) => {
    close();
    await new Promise((resolve) => setTimeout(resolve, 400));
    if (!config || !await confirmDelete('Bot silinsin mi?', `“${bot.name}” kalıcı olarak silinir. Onunla yaptığın sohbetler kalır.`)) return;
    try { await container.bots.remove(config, bot.id); }
    catch (error) { Alert.alert('Bot silinemedi', error instanceof Error ? error.message : undefined); }
    void control.refresh();
  };
  if (config === null) return <Redirect href="/pairing" />;
  if (!config) return null;
  return <Screen tabs>
    <ScreenHeader title="Ajanlar" actions={[{ icon: icons.search, label: 'Ara', onPress: () => router.push('/sohbetler?ara=1' as never) }, { icon: icons.add, label: 'Yeni bot', onPress: () => router.push('/bot' as never) }]} />
    <AgentsList view={view} agents={control.agents} config={config} error={control.error}
      onTask={(row) => router.push({ pathname: '/tasks/[id]', params: { id: String(row.task.id), agentName: row.name } })}
      onAgent={chat} onMenu={(bot, y) => setMenu({ bot, y, open: true })} />
    {menu && <PopMenu visible={menu.open} y={menu.y} title={menu.bot.name} onClose={close} items={[
      { icon: 'SquarePen', label: 'Yeni sohbet', onPress: () => { close(); chat(menu.bot); } },
      { icon: 'Pencil', label: 'Düzenle', onPress: () => { close(); router.push(`/bot?id=${encodeURIComponent(menu.bot.id)}` as never); } },
      { icon: 'Trash2', label: 'Sil', danger: true, onPress: () => void remove(menu.bot) },
    ]} />}
  </Screen>;
}
