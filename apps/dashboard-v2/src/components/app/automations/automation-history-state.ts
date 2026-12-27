export function shouldShowAutomationHistoryLoading(hasLoadedHistory: boolean, append: boolean): boolean {
  return append || !hasLoadedHistory;
}
