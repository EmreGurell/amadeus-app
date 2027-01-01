import { apiJson } from "@/lib/api";
import { devicesApi } from "@/lib/devices-api";

// The encrypted link that lets a phone reach this computer through the owner's server
// (backend src/phone-link). Always this computer's own backend, whichever server the window shows.
export interface PhoneLinkStatus {
  enabled: boolean;
  state: "connecting" | "online" | "refused" | "outdated" | null;
  server_url: string | null;
  phones: { device_id: string }[];
}

export const phoneLinkApi = {
  status: () => apiJson<PhoneLinkStatus>("backend", "GET", "/phone-link"),
  // The server lets this computer in with a pairing code of its own, asked for as its owner.
  turnOn: async (server: { id: string; url: string }) => {
    const { code } = await devicesApi.createEnrollment(server.id);
    return apiJson<PhoneLinkStatus>("backend", "PUT", "/phone-link", { server_url: server.url, code });
  },
  turnOff: () => apiJson<PhoneLinkStatus>("backend", "DELETE", "/phone-link"),
  createPairing: () => apiJson<{ link: string }>("backend", "POST", "/phone-link/pairings"),
};
