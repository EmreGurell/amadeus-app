import { useMemo, type ReactNode } from "react";
import { BotEnvironment } from "@/components/app/customize/bot-environment";
import { environmentUsable } from "@/components/app/environment-select";
import { LOCAL_ENV, useServers } from "@/lib/connection-client";

const LOCAL_VALUE = { env: LOCAL_ENV, available: true };

function ServerBotEnvironment({ env, children }: { env: string; children: ReactNode }) {
  const { list } = useServers();
  const value = useMemo(() => ({ env, available: environmentUsable(list, env) }), [env, list]);
  return <BotEnvironment.Provider value={value}>{children}</BotEnvironment.Provider>;
}

// The server list is only read for a server's bots; this computer is always there.
export function BotEnvironmentProvider({ env, children }: { env: string; children: ReactNode }) {
  if (env === LOCAL_ENV) return <BotEnvironment.Provider value={LOCAL_VALUE}>{children}</BotEnvironment.Provider>;
  return <ServerBotEnvironment env={env}>{children}</ServerBotEnvironment>;
}
