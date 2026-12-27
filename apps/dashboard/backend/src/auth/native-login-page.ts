import { AMADEUS_MARK_SVG } from './amadeus-mark';

// H2: the server's own sign-in page, opened in the system browser by the
// desktop app. Same warm palette and layout as the desktop sign-in screen
// (apps/dashboard-v2/src/components/app/auth-screen.css), single column, no
// framework. Everything inline under a per-response nonce.
const STYLE = `
:root { color-scheme: dark; --bg: #121110; --field: #1b1a18; --stroke: #2b2926; --text: #f0f0f1; --muted: #aaa49c; --dim: #6f6a63; --error: #f87171; }
* { box-sizing: border-box; }
html, body { margin: 0; min-height: 100dvh; background: var(--bg); color: var(--text); font: 13px/1.3 Inter, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; }
main { display: flex; flex-direction: column; align-items: center; min-height: 100dvh; padding: 0 16px;
  background-image: radial-gradient(circle at 12px 12px, rgb(255 243 224 / 6%) .7px, transparent .8px); background-size: 22px 22px; }
.stack { width: 360px; max-width: 100%; margin-top: max(72px, calc(50dvh - 230px)); }
.mark { display: block; width: 48px; height: 48px; margin: 0 auto 24px; }
header { margin-bottom: 28px; text-align: center; }
h1 { margin: 0; font-size: 22px; font-weight: 600; line-height: 26px; }
header p { margin: 10px 0 0; color: var(--muted); font-size: 13px; line-height: 16px; }
form { display: flex; flex-direction: column; gap: 16px; }
label { display: flex; flex-direction: column; gap: 8px; color: var(--muted); font-size: 12px; font-weight: 500; line-height: 14px; }
input { display: block; height: 40px; width: 100%; padding: 0 14px; border: 1px solid var(--stroke); border-radius: 10px; background: var(--field); color: var(--text); font: inherit; }
input::placeholder { color: var(--dim); }
input:focus-visible { border-color: #4a4b52; outline: 1px solid rgb(107 108 114 / 35%); outline-offset: 3px; }
input[aria-invalid="true"] { border-color: rgb(248 113 113 / 70%); }
.error { margin: -4px 0 0; color: var(--error); font-size: 12px; line-height: 14px; }
.error:empty { display: none; }
button { width: 100%; height: 40px; margin-top: 4px; border: 1px solid #f0f0f1; border-radius: 10px; background: #f0f0f1; color: #16171a; font: inherit; font-weight: 600; cursor: pointer; }
button:hover { background: #fff; }
a.provider { display: flex; align-items: center; justify-content: center; height: 40px; border: 1px solid var(--stroke); border-radius: 10px; background: var(--field); color: var(--text); font-weight: 600; text-decoration: none; }
a.provider:hover { border-color: #4a4b52; }
.providers { display: flex; flex-direction: column; gap: 10px; margin-top: 20px; }
.or { margin: 0; color: var(--dim); font-size: 11px; text-align: center; }
button:disabled { border-color: var(--stroke); background: #1a1817; color: var(--dim); cursor: default; }
.notice { color: var(--muted); text-align: center; line-height: 18px; }
footer { margin-top: auto; padding: 40px 0 30px; color: var(--dim); font-size: 11px; line-height: 14px; }
`;

const SCRIPT = `
const form = document.querySelector('form');
const error = document.querySelector('.error');
const button = form.querySelector('button');
form.addEventListener('submit', async (event) => {
  event.preventDefault();
  error.textContent = '';
  button.disabled = true;
  button.textContent = 'Lütfen bekle…';
  for (const input of form.querySelectorAll('input')) input.removeAttribute('aria-invalid');
  try {
    const response = await fetch('password', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ username: form.username.value, password: form.password.value }),
    });
    const body = await response.json().catch(() => ({}));
    if (response.ok && typeof body.redirect === 'string') {
      document.querySelector('.stack').innerHTML =
        '<p class="notice" role="status">Giriş tamam. Amadeus’a dönebilirsin.</p>';
      window.location.assign(body.redirect);
      return;
    }
    if (response.status === 401) {
      form.password.setAttribute('aria-invalid', 'true');
      form.password.value = '';
      form.password.focus();
    }
    error.textContent = typeof body.message === 'string' ? body.message : 'Giriş yapılamadı. Yeniden dene.';
  } catch {
    error.textContent = 'Sunucuya ulaşılamadı. Bağlantını kontrol edip yeniden dene.';
  }
  button.disabled = false;
  button.textContent = 'Giriş yap';
});
`;

const MARK = `data:image/svg+xml;base64,${Buffer.from(AMADEUS_MARK_SVG).toString('base64')}`;

function page(nonce: string, body: string, script: boolean): string {
  return `<!doctype html>
<html lang="tr">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="referrer" content="no-referrer">
<title>Amadeus'a giriş yap</title>
<style nonce="${nonce}">${STYLE}</style>
</head>
<body>
<main>
<div class="stack">
<img class="mark" src="${MARK}" width="48" height="48" alt="Amadeus">
${body}
</div>
<footer>Amadeus sunucusu</footer>
</main>
${script ? `<script nonce="${nonce}">${SCRIPT}</script>` : ''}
</body>
</html>`;
}

function escapeHtml(text: string): string {
  return text.replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);
}

export function loginPage(
  nonce: string,
  providers: { id: string; label: string }[] = [],
): string {
  // Plain links: the provider round trip needs no script on this page.
  const links = providers.length
    ? `<div class="providers"><p class="or">veya</p>${providers
        .map(
          (p) =>
            `<a class="provider" href="oauth/${encodeURIComponent(p.id)}/start">${escapeHtml(p.label)} ile giriş yap</a>`,
        )
        .join('')}</div>`
    : '';
  return page(
    nonce,
    `<header><h1>Amadeus'a giriş yap</h1><p>Bu sunucudaki hesabınla giriş yap; bitince Amadeus'a dönersin.</p></header>
<form novalidate>
<label>Kullanıcı adı<input name="username" autocomplete="username" autocapitalize="none" spellcheck="false" required autofocus></label>
<label>Parola<input name="password" type="password" autocomplete="current-password" required></label>
<p class="error" role="alert"></p>
<button type="submit">Giriş yap</button>
</form>${links}`,
    true,
  );
}

export function expiredPage(nonce: string): string {
  return page(
    nonce,
    `<header><h1>Bu giriş isteğinin süresi doldu</h1><p>Amadeus'a dön ve girişi oradan yeniden başlat.</p></header>`,
    false,
  );
}

export function errorPage(nonce: string, message: string): string {
  return page(
    nonce,
    `<header><h1>Giriş yapılamadı</h1><p>${escapeHtml(message)}</p></header>`,
    false,
  );
}

export function pageHeaders(nonce: string): Record<string, string> {
  return {
    'Content-Type': 'text/html; charset=utf-8',
    'Cache-Control': 'no-store',
    'Content-Security-Policy': [
      "default-src 'none'",
      `style-src 'nonce-${nonce}'`,
      `script-src 'nonce-${nonce}'`,
      'img-src data:',
      "connect-src 'self'",
      "form-action 'none'",
      "frame-ancestors 'none'",
      "base-uri 'none'",
    ].join('; '),
    'X-Frame-Options': 'DENY',
    'X-Content-Type-Options': 'nosniff',
    'Referrer-Policy': 'no-referrer',
  };
}
