import { createContext, useContext } from "react";
import { LOCAL_ENV } from "@/lib/connection-client";

export const AutomationEnvironment = createContext(LOCAL_ENV);
export function useAutomationEnvironment(): string { return useContext(AutomationEnvironment); }
