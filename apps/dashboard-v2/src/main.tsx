import "./index.css";
import { loadLanguage } from "./lib/i18n";

// The language first: every other module may use a translated text the moment it is loaded.
void loadLanguage().then(() => import("./boot"));
