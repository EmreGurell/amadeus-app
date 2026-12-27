// How a page the model wrote (H7.3d, Artifact) is kept apart from the app: untrusted HTML that may run its own scripts
// and reach nothing else. The frame it is given to has an opaque origin, so neither the app's document nor its storage
// is in reach; src-tauri/src/frame_guard.js takes away what WebKit itself puts in every frame.

// Never add to it: "allow-same-origin" beside "allow-scripts" would let the page take its own sandbox off.
export const ARTIFACT_SANDBOX = "allow-scripts";

export const ARTIFACT_CSP = ["default-src 'none'", "script-src 'unsafe-inline'", "style-src 'unsafe-inline'", "img-src data: blob:",
  "font-src data:", "media-src data: blob:", "connect-src 'none'", "frame-src 'none'", "form-action 'none'", "base-uri 'none'"].join("; ");

// No quotation mark of the policy ends the attribute: it has single ones only.
const POLICY = `<meta http-equiv="Content-Security-Policy" content="${ARTIFACT_CSP}"><meta http-equiv="x-dns-prefetch-control" content="off">`;
// A page that sets no background of its own is drawn on the browser's usual canvas, not on the app's dark panel.
const STYLE = "<style>html{color-scheme:light;background:Canvas}html,body{height:100%;margin:0;overflow:hidden}"
  + "iframe{display:block;width:100%;height:100%;border:0}</style>";

const HINTS = ["dns-prefetch", "preconnect", "prefetch", "preload", "modulepreload", "prerender"].map((rel) => `link[rel~="${rel}" i]`).join(",");

// WebKit looks a name up for <link rel="dns-prefetch"> and connects for "preconnect" whatever the policy says, and
// x-dns-prefetch-control does not stop it either (measured). So the links the page is written with are taken out here, and
// frame_guard.js refuses the usual ways a script adds one. A script set on it still gets through, with what a host name
// can carry: what the model wrote into the page and what the person does in it, as the frame can read nothing else.
// A page without such a link stays as it was written.
function withoutHints(html: string): string {
  const page = new DOMParser().parseFromString(html, "text/html");
  const links = page.querySelectorAll(HINTS);
  if (!links.length) return html;
  links.forEach((link) => link.remove());
  return page.documentElement.outerHTML;
}

// The document for the panel's frame:the client's own, holding the page in a second frame. Two, because a page's policy
// does not stop it from navigating its own frame, and an address can carry data out; what stops it is frame-src of the
// document around it, which the app itself does not have (tauri.conf.json, csp null). The policy comes first in both, and
// the page is only ever an attribute's value here, so nothing in it can get before the policy or out of its frame.
export function artifactDocument(html: string): string {
  const page = `${POLICY}${withoutHints(html)}`.replace(/&/g, "&amp;").replace(/"/g, "&quot;");
  return `${POLICY}${STYLE}<iframe sandbox="${ARTIFACT_SANDBOX}" allow="" referrerpolicy="no-referrer" srcdoc="${page}"></iframe>`;
}
