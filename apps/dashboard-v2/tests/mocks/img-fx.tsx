import type { ReactNode } from "react";

let renderError: Error | null = null;

export function setImageGenerationRenderError(error: Error | null) {
  renderError = error;
}

export function ImageGeneration({ children }: { children: ReactNode }) {
  if (renderError) throw renderError;
  return <div data-testid="img-fx-mock">{children}</div>;
}
