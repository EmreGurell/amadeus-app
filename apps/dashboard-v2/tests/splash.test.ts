import { readFileSync } from "node:fs";
import { LAUNCH_TEXTS, showLaunchStep, type LaunchStep } from "@/splash/splash";

describe("the small window at the start", () => {
  const page = () => new DOMParser().parseFromString(readFileSync("splash.html", "utf8"), "text/html");
  const view = (step: LaunchStep, language: "tr" | "en" = "tr") => {
    const document = page(); showLaunchStep(document, step, language);
    return { text: document.querySelector("#text")!.textContent, bar: document.querySelector<HTMLElement>("#bar")!, skip: document.querySelector<HTMLButtonElement>("#skip")! };
  };

  it("shows how much of the update has come, in the language of the app", () => {
    const tr = view({ kind: "downloading", version: "1.3.0", percent: 42 });
    expect(tr.text).toBe("Güncelleme indiriliyor: %42");
    expect(tr.bar.style.getPropertyValue("--share")).toBe("0.42"); expect(tr.bar.className).toBe("");
    expect(view({ kind: "downloading", version: "1.3.0", percent: 42 }, "en").text).toBe("Downloading update: 42%");
  });

  it("can be put off only while the update is on its way", () => {
    const hidden = (step: LaunchStep) => view(step).skip.hidden;
    expect(hidden({ kind: "downloading", version: "1.3.0", percent: null })).toBe(false);
    for (const kind of ["checking", "installing", "first", "starting"] as const) {
      expect(hidden({ kind })).toBe(true); expect(view({ kind }).text).toBe(LAUNCH_TEXTS.tr[kind]);
    }
  });
});
