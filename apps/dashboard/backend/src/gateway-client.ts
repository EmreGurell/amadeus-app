// Shared helpers for talking to the gateway's HTTP API. Kept out of the
// renderer entirely - the gateway bearer token never reaches the desktop
// app's (Tauri) webview; for calls routed through here only this backend
// holds it.
const DEFAULT_GATEWAY_URL = 'http://localhost:8080';

export function gatewayUrl(): string {
  return process.env.AMADEUS_GATEWAY_URL || DEFAULT_GATEWAY_URL;
}

// Empty AMADEUS_GATEWAY_TOKEN matches the gateway's own "auth disabled"
// local-dev default (see apps/gateway/cmd/gateway/main.go) - never send an
// Authorization header in that case rather than sending an empty one.
export function gatewayAuthHeaders(): Record<string, string> {
  const token = process.env.AMADEUS_GATEWAY_TOKEN;
  return token ? { Authorization: `Bearer ${token}` } : {};
}
