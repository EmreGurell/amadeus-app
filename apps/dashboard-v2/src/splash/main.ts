import { Channel, invoke } from "@tauri-apps/api/core";
import { chooseLanguage } from "@/lib/i18n";
import { showLaunchStep, type LaunchStep } from "./splash";

// ?step=…: the window that installs on Windows (finish_update.rs) has one thing to say and nobody to ask.
const params = new URLSearchParams(window.location.search);
const given = params.get("language");
const language = given === "tr" || given === "en" ? given : chooseLanguage(window.localStorage, navigator.language ?? "");
const show = (step: LaunchStep) => showLaunchStep(document, step, language);

document.documentElement.lang = language;
document.addEventListener("contextmenu", (event) => event.preventDefault());

const step = params.get("step");
if (step === "installing" || step === "first") show({ kind: step });
else {
  show({ kind: "checking" });
  document.querySelector("#skip")!.addEventListener("click", () => void invoke("launch_skip"));
  const onStep = new Channel<LaunchStep>();
  onStep.onmessage = show;
  void invoke("launch_watch", { language, onStep });
}
