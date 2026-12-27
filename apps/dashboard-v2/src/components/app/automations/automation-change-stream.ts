import { subscribeToChangeStream, type ChangeStreamApi } from "../change-stream.ts";

export type AutomationApiStream = ChangeStreamApi;

export function subscribeToAutomationChanges(apiStream: AutomationApiStream, onRefresh: () => void): () => void {
  return subscribeToChangeStream(apiStream, {
    collections: ["tasks", "rules"],
    onRefresh,
    onChange: (_event, refresh) => refresh(),
  });
}
