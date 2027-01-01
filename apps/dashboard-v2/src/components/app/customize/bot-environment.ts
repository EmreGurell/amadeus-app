import { createContext, useContext } from "react";
import { LOCAL_ENV } from "@/lib/connection-client";

// Where the bot pages read and write: this computer or a saved server. `available` is false once that server is
// removed or signed out; the pages then say so instead of sending anything.
export interface BotEnvironmentValue { env: string; available: boolean }

export const BotEnvironment = createContext<BotEnvironmentValue>({ env: LOCAL_ENV, available: true });
export function useBotEnvironment(): BotEnvironmentValue { return useContext(BotEnvironment); }
