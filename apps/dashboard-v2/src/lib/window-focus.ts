// Whether the person is looking at this window; a system notification is for when they are not.
export function windowFocused(): boolean {
  return document.visibilityState !== "hidden" && document.hasFocus();
}
