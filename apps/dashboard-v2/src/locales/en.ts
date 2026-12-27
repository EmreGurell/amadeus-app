import type { Catalog } from "@amadeus/chat-core/i18n";
import app from "./en-app";
import services from "./en-services";

const en: Catalog = { ...services, ...app };
export default en;
