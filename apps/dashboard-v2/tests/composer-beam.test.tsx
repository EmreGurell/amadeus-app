/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { ComposerBeam } from "@/components/app/composer-beam";

let root: Root;
let container: HTMLDivElement;
const light = () => container.querySelector<HTMLElement>("[data-composer-beam]");
const render = (active: boolean) => act(async () => { root.render(<ComposerBeam active={active}><textarea /></ComposerBeam>); });
const animationEnd = (element: Element) => act(async () => {
  // React listens for the prefixed name where the DOM has no AnimationEvent, as in jsdom.
  for (const type of ["animationend", "webkitAnimationEnd"]) element.dispatchEvent(new Event(type, { bubbles: true }));
});

describe("ComposerBeam", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.append(container);
    root = createRoot(container);
  });
  afterEach(async () => { await act(async () => { root.unmount(); }); document.body.innerHTML = ""; });

  it("draws nothing while no turn runs", async () => {
    await render(false);
    expect(light()).toBeNull();
    expect(container.querySelector("textarea")).not.toBeNull();
  });

  it("lights up with a turn, fades when it ends, then leaves the page", async () => {
    await render(true);
    expect(light()?.dataset.composerBeam).toBe("active");
    expect(light()?.getAttribute("aria-hidden")).toBe("true");
    await render(false);
    expect(light()?.dataset.composerBeam).toBe("fading");
    await animationEnd(light()!);
    expect(light()).toBeNull();
  });

  it("is not taken away by the end of an animation inside it, nor when a new turn starts during the fade", async () => {
    await render(true);
    await render(false);
    await animationEnd(light()!.querySelector(".composer-beam-spin")!);
    expect(light()?.dataset.composerBeam).toBe("fading");
    await render(true);
    expect(light()?.dataset.composerBeam).toBe("active");
    await animationEnd(light()!);
    expect(light()?.dataset.composerBeam).toBe("active");
  });

  it("keeps the composer's field mounted through all of it", async () => {
    await render(false);
    const field = container.querySelector("textarea");
    await render(true);
    await render(false);
    await animationEnd(light()!);
    expect(container.querySelector("textarea")).toBe(field);
  });
});
