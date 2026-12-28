// What the small window at the start says (src-tauri/src/launch.rs). It has its
// own few words: the app's catalog is far larger than this whole page.
export type LaunchStep =
  | { kind: "checking" }
  | { kind: "downloading"; version: string; percent: number | null }
  | { kind: "installing" }
  /** The app itself, not an update of it. */
  | { kind: "first" }
  | { kind: "starting" };

export const LAUNCH_TEXTS = {
  tr: {
    checking: "Güncellemeler denetleniyor…",
    downloading: (percent: number | null) => percent === null ? "Güncelleme indiriliyor…" : `Güncelleme indiriliyor: %${percent}`,
    installing: "Güncelleme kuruluyor…",
    first: "Amadeus kuruluyor…",
    starting: "Açılıyor…",
    skip: "Şimdi değil",
  },
  en: {
    checking: "Checking for updates…",
    downloading: (percent: number | null) => percent === null ? "Downloading update…" : `Downloading update: ${percent}%`,
    installing: "Installing update…",
    first: "Installing Amadeus…",
    starting: "Starting…",
    skip: "Not now",
  },
};

export function showLaunchStep(page: ParentNode, step: LaunchStep, language: keyof typeof LAUNCH_TEXTS): void {
  const texts = LAUNCH_TEXTS[language];
  const percent = step.kind === "downloading" ? step.percent : null;
  page.querySelector("#text")!.textContent = step.kind === "downloading" ? texts.downloading(percent) : texts[step.kind];
  const bar = page.querySelector<HTMLElement>("#bar")!;
  bar.classList.toggle("unknown", percent === null);
  bar.style.setProperty("--share", String((percent ?? 0) / 100));
  if (percent === null) bar.removeAttribute("aria-valuenow"); else bar.setAttribute("aria-valuenow", String(percent));
  const skip = page.querySelector<HTMLButtonElement>("#skip")!;
  skip.textContent = texts.skip;
  // Before that there is nothing to put off, after it no way back.
  skip.hidden = step.kind !== "downloading";
}
