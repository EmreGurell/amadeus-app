//! M10-112 phase C: "Sign in with Google" for the desktop app.
//!
//! Authorization code + PKCE on a one-shot loopback redirect
//! (`http://127.0.0.1:<random port>`), opened in the system browser. Rust
//! exchanges the code, checks `state` and `nonce`, and hands only the ID token
//! to the backend, which verifies it itself. The desktop client id/secret live
//! in the Keychain; the session is stored like a password login. Nothing here
//! returns a token, the client secret or the Google email over IPC.
use crate::api::ApiState;
use crate::auth::{refresh_gateway, ProviderPoll, SESSION_LABEL};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use std::collections::HashMap;
use std::io::{Read, Write};
use std::net::{TcpListener, TcpStream};
use std::sync::Mutex;
use std::time::{Duration, Instant};
use tauri::State;

const CONFIG_SERVICE: &str = "local.amadeus.google.oauth";
const CONFIG_ACCOUNT: &str = "desktop-client";
// The Gmail integration already uses this Desktop OAuth client on this Mac.
const IMPORT_FILE: &str = ".amadeus/secrets/gmail-oauth-client.json";
const AUTH_URL: &str = "https://accounts.google.com/o/oauth2/v2/auth";
const TOKEN_URL: &str = "https://oauth2.googleapis.com/token";
const FLOW_TIMEOUT: Duration = Duration::from_secs(5 * 60);
const PENDING_TTL: Duration = Duration::from_secs(10 * 60);
const MAX_REQUEST_BYTES: usize = 8192;
const REQUEST_READ_LIMIT: Duration = Duration::from_secs(3);

#[derive(Clone, Deserialize, Serialize)]
struct ClientConfig {
    client_id: String,
    client_secret: String,
}

impl ClientConfig {
    fn valid(&self) -> bool {
        let id = &self.client_id;
        id.ends_with(".apps.googleusercontent.com")
            && id.len() < 200
            && id
                .bytes()
                .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'.')
            && !self.client_secret.is_empty()
            && self.client_secret.len() < 200
    }
}

#[derive(Default)]
pub(crate) struct GoogleState {
    // First-run flows waiting for the user to confirm a username.
    pending: Mutex<HashMap<String, (String, Instant)>>,
}

impl GoogleState {
    fn keep(&self, flow_id: &str, id_token: String) {
        let mut pending = self.pending.lock().unwrap();
        pending.retain(|_, (_, at)| at.elapsed() < PENDING_TTL);
        pending.insert(flow_id.to_owned(), (id_token, Instant::now()));
    }
    fn take(&self, flow_id: &str) -> Option<String> {
        let mut pending = self.pending.lock().unwrap();
        pending.retain(|_, (_, at)| at.elapsed() < PENDING_TTL);
        pending.remove(flow_id).map(|(token, _)| token)
    }
}

#[derive(Serialize)]
pub(crate) struct GoogleStatus {
    // This Mac has the desktop client in its Keychain.
    client: bool,
    // The backend trusts a client id for ID token audience checks.
    backend: bool,
}

// ---------------------------------------------------------------- crypto helpers

pub(crate) fn random_bytes<const N: usize>() -> Result<[u8; N], String> {
    let mut bytes = [0u8; N];
    getrandom::fill(&mut bytes).map_err(|_| "Güvenli rastgele değer üretilemedi".to_owned())?;
    Ok(bytes)
}

#[cfg(target_os = "macos")]
pub(crate) fn sha256(data: &[u8]) -> Result<[u8; 32], String> {
    // CommonCrypto ships with macOS; no extra crate for one digest.
    extern "C" {
        fn CC_SHA256(data: *const std::ffi::c_void, len: u32, md: *mut u8) -> *mut u8;
    }
    let len = u32::try_from(data.len()).map_err(|_| "Veri çok büyük".to_owned())?;
    let mut digest = [0u8; 32];
    unsafe { CC_SHA256(data.as_ptr().cast(), len, digest.as_mut_ptr()) };
    Ok(digest)
}

#[cfg(not(target_os = "macos"))]
pub(crate) fn sha256(data: &[u8]) -> Result<[u8; 32], String> {
    use sha2::Digest;
    Ok(sha2::Sha256::digest(data).into())
}

const B64URL: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";

pub(crate) fn b64url_encode(bytes: &[u8]) -> String {
    let mut out = String::with_capacity(bytes.len() * 4 / 3 + 3);
    for chunk in bytes.chunks(3) {
        let n = (u32::from(chunk[0]) << 16)
            | (u32::from(*chunk.get(1).unwrap_or(&0)) << 8)
            | u32::from(*chunk.get(2).unwrap_or(&0));
        for i in 0..=chunk.len() {
            out.push(B64URL[((n >> (18 - 6 * i)) & 63) as usize] as char);
        }
    }
    out
}

fn b64url_decode(text: &str) -> Option<Vec<u8>> {
    let mut out = Vec::with_capacity(text.len() * 3 / 4);
    let (mut acc, mut bits) = (0u32, 0u32);
    for byte in text.trim_end_matches('=').bytes() {
        let value = B64URL.iter().position(|&c| c == byte)? as u32;
        acc = (acc << 6) | value;
        bits += 6;
        if bits >= 8 {
            bits -= 8;
            out.push((acc >> bits) as u8);
            acc &= (1 << bits) - 1;
        }
    }
    Some(out)
}

fn percent_encode(text: &str) -> String {
    let mut out = String::with_capacity(text.len());
    for byte in text.bytes() {
        if byte.is_ascii_alphanumeric() || matches!(byte, b'-' | b'.' | b'_' | b'~') {
            out.push(byte as char);
        } else {
            out.push_str(&format!("%{byte:02X}"));
        }
    }
    out
}

fn percent_decode(text: &str) -> Option<String> {
    let bytes = text.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        match bytes[i] {
            b'%' => {
                let hex = std::str::from_utf8(bytes.get(i + 1..i + 3)?).ok()?;
                out.push(u8::from_str_radix(hex, 16).ok()?);
                i += 3;
            }
            b'+' => {
                out.push(b' ');
                i += 1;
            }
            byte => {
                out.push(byte);
                i += 1;
            }
        }
    }
    String::from_utf8(out).ok()
}

pub(crate) fn form(pairs: &[(&str, &str)]) -> String {
    pairs
        .iter()
        .map(|(key, value)| format!("{}={}", percent_encode(key), percent_encode(value)))
        .collect::<Vec<_>>()
        .join("&")
}

// ---------------------------------------------------------------- loopback

#[derive(Debug, PartialEq)]
pub(crate) enum Redirect {
    Code(String),
    Denied,
    Timeout,
    Cancelled,
}

fn query_params(target: &str) -> HashMap<String, String> {
    let query = target.split_once('?').map(|(_, q)| q).unwrap_or("");
    query
        .split('&')
        .filter_map(|pair| {
            let (key, value) = pair.split_once('=').unwrap_or((pair, ""));
            Some((percent_decode(key)?, percent_decode(value)?))
        })
        .collect()
}

fn respond(stream: &mut TcpStream, status: &str, body: &str) {
    let page = format!(
        "<!doctype html><meta charset=\"utf-8\"><title>Amadeus</title>\
         <body style=\"font:15px -apple-system,sans-serif;background:#121110;color:#f0f0f1;\
         display:grid;place-items:center;height:90vh\"><p>{body}</p></body>"
    );
    let _ = write!(
        stream,
        "HTTP/1.1 {status}\r\nContent-Type: text/html; charset=utf-8\r\n\
         Content-Length: {}\r\nCache-Control: no-store\r\nConnection: close\r\n\r\n{page}",
        page.len()
    );
}

// Reads one request line; anything else on the socket is ignored. The whole
// read is bounded (not each chunk), so a client trickling bytes cannot keep
// the flow from seeing cancel or its own timeout.
fn request_target(stream: &mut TcpStream) -> Option<String> {
    stream.set_nonblocking(false).ok()?;
    let deadline = Instant::now() + REQUEST_READ_LIMIT;
    let mut buffer = Vec::new();
    let mut chunk = [0u8; 1024];
    while !buffer.windows(4).any(|w| w == b"\r\n\r\n") && buffer.len() < MAX_REQUEST_BYTES {
        let left = deadline.checked_duration_since(Instant::now())?;
        stream.set_read_timeout(Some(left.max(Duration::from_millis(1)))).ok()?;
        let read = stream.read(&mut chunk).ok()?;
        if read == 0 {
            break;
        }
        buffer.extend_from_slice(&chunk[..read]);
    }
    let text = String::from_utf8_lossy(&buffer);
    let mut line = text.lines().next()?.split(' ');
    match (line.next(), line.next()) {
        (Some("GET"), Some(target)) => Some(target.to_owned()),
        _ => None,
    }
}

// One accept attempt. Requests that do not carry our `state` (favicon, a
// stray tab, someone else's page) are answered and ignored, so they cannot
// end or hijack the flow. None = nothing decisive yet.
pub(crate) fn redirect_step(listener: &TcpListener, expected_state: &str) -> Option<Redirect> {
    let (mut stream, _) = listener.accept().ok()?;
    let target = request_target(&mut stream)?;
    let params = query_params(&target);
    if params.get("state").map(String::as_str) != Some(expected_state) {
        respond(&mut stream, "404 Not Found", "Bu adres Amadeus girişi için.");
        return None;
    }
    if let Some(code) = params.get("code").filter(|code| !code.is_empty()) {
        respond(&mut stream, "200 OK", "Giriş tamamlandı. Amadeus'a dönebilirsin.");
        return Some(Redirect::Code(code.clone()));
    }
    respond(&mut stream, "200 OK", "Giriş iptal edildi. Amadeus'a dönebilirsin.");
    Some(Redirect::Denied)
}

#[cfg(test)]
fn await_redirect(
    listener: &TcpListener,
    expected_state: &str,
    deadline: Instant,
    cancelled: &dyn Fn() -> bool,
) -> Redirect {
    listener.set_nonblocking(true).unwrap();
    loop {
        if cancelled() {
            return Redirect::Cancelled;
        }
        if Instant::now() >= deadline {
            return Redirect::Timeout;
        }
        if let Some(redirect) = redirect_step(listener, expected_state) {
            return redirect;
        }
        std::thread::sleep(Duration::from_millis(20));
    }
}

fn id_token_claims(id_token: &str) -> Option<Value> {
    let payload = id_token.split('.').nth(1)?;
    serde_json::from_slice(&b64url_decode(payload)?).ok()
}

// ---------------------------------------------------------------- flow

impl ApiState {
    async fn google_config(&self) -> Result<Option<ClientConfig>, String> {
        Ok(self
            .auth
            .stored(CONFIG_SERVICE, CONFIG_ACCOUNT)
            .await?
            .and_then(|raw| serde_json::from_str::<ClientConfig>(&raw).ok())
            .filter(ClientConfig::valid))
    }

    async fn google_backend_configured(&self) -> Result<bool, String> {
        let status = self
            .auth_json(reqwest::Method::GET, "/auth/providers/google/status", None, None)
            .await?;
        Ok(status.get("configured").and_then(Value::as_bool).unwrap_or(false))
    }

    // Copies the Desktop client the Gmail integration already uses into the
    // Keychain and tells the backend which audience to accept.
    async fn google_import_inner(&self, home: &std::path::Path) -> Result<(), String> {
        let raw = std::fs::read_to_string(home.join(IMPORT_FILE))
            .map_err(|_| "Bu bilgisayarda Google istemci dosyası bulunamadı".to_owned())?;
        let config: ClientConfig = serde_json::from_str(&raw)
            .ok()
            .filter(ClientConfig::valid)
            .ok_or("Google istemci dosyası geçersiz")?;
        let body = json!({ "client_id": config.client_id });
        // The token and the address it goes to belong to one server.
        let _operation = self.auth_lock().await?;
        let _ = match self.auth.token(&self.backend_url()).await? {
            Some(token) => {
                self.auth_json(
                    reqwest::Method::POST,
                    "/auth/providers/google/config",
                    Some(&token),
                    Some(body),
                )
                .await?
            }
            // Recovery without a session (new Mac, cleared Keychain): if the
            // backend already trusts a client, only this Mac's copy is set.
            // A wrong client then simply fails the backend audience check.
            None if self.google_backend_configured().await? => Value::Null,
            None => {
                self.auth_json(
                    reqwest::Method::POST,
                    "/auth/providers/google/setup-config",
                    None,
                    Some(body),
                )
                .await?
            }
        };
        let serialized = serde_json::to_string(&config).map_err(|_| "Google ayarı kaydedilemedi")?;
        self.auth
            .persist(CONFIG_SERVICE, CONFIG_ACCOUNT, Some(serialized))
            .await
    }

    async fn exchange_code(
        &self,
        config: &ClientConfig,
        code: &str,
        verifier: &str,
        redirect_uri: &str,
    ) -> Result<String, String> {
        #[cfg(test)]
        if let Some(mock) = &self.auth_http_mock {
            let response = mock.respond(reqwest::Method::POST, "google:token", None, Some(json!({ "code": code, "code_verifier": verifier })))?;
            let body: Value = response.json().await.map_err(|_| "Google yanıtı geçersiz")?;
            return body.get("id_token").and_then(Value::as_str).map(str::to_owned).ok_or_else(|| "Google yanıtı geçersiz".to_owned());
        }
        let response = self
            .request_client
            .post(TOKEN_URL)
            .header("Content-Type", "application/x-www-form-urlencoded")
            .body(form(&[
                ("code", code),
                ("client_id", &config.client_id),
                ("client_secret", &config.client_secret),
                ("redirect_uri", redirect_uri),
                ("grant_type", "authorization_code"),
                ("code_verifier", verifier),
            ]))
            .send()
            .await
            .map_err(|_| "Google'a bağlanılamadı".to_owned())?;
        if !response.status().is_success() {
            return Err("Google girişi tamamlanamadı".into());
        }
        let body: Value = response
            .json()
            .await
            .map_err(|_| "Google yanıtı geçersiz".to_owned())?;
        body.get("id_token")
            .and_then(Value::as_str)
            .map(str::to_owned)
            .ok_or_else(|| "Google yanıtı geçersiz".to_owned())
    }

    // After the browser part: nonce/audience sanity check, then the backend.
    async fn google_finish(
        &self,
        google: &GoogleState,
        config: &ClientConfig,
        flow_id: &str,
        intent: &str,
        id_token: String,
        nonce: &str,
    ) -> Result<(ProviderPoll, bool), String> {
        let claims = id_token_claims(&id_token).ok_or("Google yanıtı geçersiz")?;
        if claims.get("nonce").and_then(Value::as_str) != Some(nonce)
            || claims.get("aud").and_then(Value::as_str) != Some(config.client_id.as_str())
        {
            return Err("Google yanıtı doğrulanamadı".into());
        }
        let _operation = self.auth_lock().await?;
        // Cancelled while the browser or code exchange finished: change nothing.
        if self.auth.take_cancelled(flow_id) {
            return Ok((ProviderPoll::Error, false));
        }
        if intent == "link" {
            let token = self.session_token().await?;
            let reply = self
                .auth_json(
                    reqwest::Method::POST,
                    "/auth/providers/google/link",
                    Some(&token),
                    Some(json!({ "id_token": id_token })),
                )
                .await?;
            return Ok(match reply.get("status").and_then(Value::as_str) {
                Some("linked") => (ProviderPoll::Linked, false),
                Some("linked_elsewhere") => (ProviderPoll::LinkedElsewhere, false),
                _ => (ProviderPoll::Error, false),
            });
        }
        let reply = self
            .auth_json(
                reqwest::Method::POST,
                "/auth/providers/google/login",
                None,
                Some(json!({ "id_token": id_token, "label": SESSION_LABEL })),
            )
            .await?;
        match reply.get("status").and_then(Value::as_str) {
            Some("signed_in") => {
                let session = reply.get("session").cloned().unwrap_or(Value::Null);
                match self.adopt_unless_cancelled(flow_id, session).await {
                    Ok((reply, changed)) => Ok((reply.signed_in(), changed)),
                    Err(_) => Ok((ProviderPoll::Error, false)),
                }
            }
            Some("not_linked") => Ok((ProviderPoll::NotLinked, false)),
            Some("verified") => {
                google.keep(flow_id, id_token);
                Ok((
                    ProviderPoll::Verified {
                        suggested_username: reply
                            .get("suggested_username")
                            .and_then(Value::as_str)
                            .unwrap_or("amadeus")
                            .to_owned(),
                    },
                    false,
                ))
            }
            _ => Ok((ProviderPoll::Error, false)),
        }
    }
}

#[tauri::command]
pub(crate) async fn auth_google_status(state: State<'_, ApiState>) -> Result<GoogleStatus, String> {
    Ok(GoogleStatus {
        client: state.google_config().await?.is_some(),
        backend: state.google_backend_configured().await?,
    })
}

#[derive(Default, Deserialize, Serialize)]
pub(crate) struct SignInOptions {
    google: bool,
    github: bool,
}

/// The providers this server can finish a sign-in with; a server that does not
/// know the question offers none, and the password form stays.
#[tauri::command]
pub(crate) async fn auth_sign_in_options(state: State<'_, ApiState>) -> Result<SignInOptions, String> {
    Ok(state
        .auth_json(reqwest::Method::GET, "/auth/providers", None, None)
        .await
        .ok()
        .and_then(|reply| serde_json::from_value(reply).ok())
        .unwrap_or_default())
}

#[tauri::command]
pub(crate) async fn auth_google_import_config(state: State<'_, ApiState>) -> Result<GoogleStatus, String> {
    async move {
        let home = std::env::var_os("HOME").ok_or("HOME ortam değişkeni bulunamadı")?;
        state.google_import_inner(std::path::Path::new(&home)).await?;
        Ok(GoogleStatus { client: true, backend: true })
    }
    .await
}

#[tauri::command]
pub(crate) async fn auth_google_sign_in(
    app: tauri::AppHandle,
    state: State<'_, ApiState>,
    google: State<'_, GoogleState>,
    flow_id: String,
    intent: String,
) -> Result<ProviderPoll, String> {
    async move {
        use tauri_plugin_opener::OpenerExt;
        if !matches!(intent.as_str(), "login" | "setup" | "link") || flow_id.len() > 64 {
            return Err("Geçersiz giriş isteği".into());
        }
        let config = state
            .google_config()
            .await?
            .ok_or("Google girişi bu bilgisayarda ayarlanmamış")?;
        let verifier = b64url_encode(&random_bytes::<32>()?);
        let challenge = b64url_encode(&sha256(verifier.as_bytes())?);
        let expected_state = b64url_encode(&random_bytes::<16>()?);
        let nonce = b64url_encode(&random_bytes::<16>()?);
        let listener = TcpListener::bind("127.0.0.1:0").map_err(|_| "Yerel giriş adresi açılamadı")?;
        let port = listener.local_addr().map_err(|_| "Yerel giriş adresi açılamadı")?.port();
        let redirect_uri = format!("http://127.0.0.1:{port}");
        let url = format!(
            "{AUTH_URL}?{}",
            form(&[
                ("client_id", &config.client_id),
                ("redirect_uri", &redirect_uri),
                ("response_type", "code"),
                ("scope", "openid"),
                ("code_challenge", &challenge),
                ("code_challenge_method", "S256"),
                ("state", &expected_state),
                ("nonce", &nonce),
                ("prompt", "select_account"),
            ])
        );
        app.opener()
            .open_url(url, None::<String>)
            .map_err(|_| "Tarayıcı açılamadı".to_owned())?;

        listener
            .set_nonblocking(true)
            .map_err(|_| "Yerel giriş adresi açılamadı")?;
        let deadline = Instant::now() + FLOW_TIMEOUT;
        let redirect = loop {
            if state.auth.is_cancelled(&flow_id) {
                break Redirect::Cancelled;
            }
            if Instant::now() >= deadline {
                break Redirect::Timeout;
            }
            if let Some(redirect) = redirect_step(&listener, &expected_state) {
                break redirect;
            }
            tokio::time::sleep(Duration::from_millis(100)).await;
        };
        drop(listener);
        let code = match redirect {
            Redirect::Code(code) => code,
            Redirect::Denied => return Ok(ProviderPoll::Denied),
            Redirect::Timeout => return Ok(ProviderPoll::Expired),
            Redirect::Cancelled => {
                state.auth.take_cancelled(&flow_id);
                return Ok(ProviderPoll::Error);
            }
        };
        let id_token = state.exchange_code(&config, &code, &verifier, &redirect_uri).await?;
        let (poll, changed) = state
            .google_finish(&google, &config, &flow_id, &intent, id_token, &nonce)
            .await?;
        refresh_gateway(&app, changed).await;
        Ok(poll)
    }
    .await
}

#[tauri::command]
pub(crate) async fn auth_google_setup(
    app: tauri::AppHandle,
    state: State<'_, ApiState>,
    google: State<'_, GoogleState>,
    flow_id: String,
    username: String,
) -> Result<ProviderPoll, String> {
    async move {
        let id_token = google
            .take(&flow_id)
            .ok_or("Google girişinin süresi doldu; yeniden dene")?;
        let reply = {
            let _operation = state.auth_lock().await?;
            let reply = state
                .auth_json(
                    reqwest::Method::POST,
                    "/auth/providers/google/setup",
                    None,
                    Some(json!({ "id_token": id_token, "username": username, "label": SESSION_LABEL })),
                )
                .await;
            match reply {
                Ok(reply) => state.adopt_unless_cancelled(&flow_id, reply).await,
                Err(error) => {
                    // A bad username keeps the verified token for another try.
                    google.keep(&flow_id, id_token);
                    Err(error)
                }
            }
        };
        let (reply, changed) = reply?;
        refresh_gateway(&app, changed).await;
        Ok(reply.signed_in())
    }
    .await
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn base64url_round_trips_and_matches_rfc_4648() {
        assert_eq!(b64url_encode(b""), "");
        assert_eq!(b64url_encode(b"f"), "Zg");
        assert_eq!(b64url_encode(b"foob"), "Zm9vYg");
        assert_eq!(b64url_encode(&[0xfb, 0xff]), "-_8");
        for len in 0..40u8 {
            let data: Vec<u8> = (0..len).map(|i| i.wrapping_mul(37)).collect();
            assert_eq!(b64url_decode(&b64url_encode(&data)).unwrap(), data);
        }
        assert!(b64url_decode("not*base64").is_none());
    }

    #[test]
    fn pkce_challenge_matches_rfc_7636_example() {
        // RFC 7636 appendix B.
        let verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk";
        assert_eq!(
            b64url_encode(&sha256(verifier.as_bytes()).unwrap()),
            "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
        );
    }

    #[test]
    fn percent_coding_and_query_parsing() {
        assert_eq!(percent_encode("a b/c?d"), "a%20b%2Fc%3Fd");
        let params = query_params("/?code=4%2F0Ab%2Bc&state=xyz&scope=openid+email");
        assert_eq!(params["code"], "4/0Ab+c");
        assert_eq!(params["scope"], "openid email");
        assert!(percent_decode("%zz").is_none());
    }

    fn get(port: u16, target: &str) -> String {
        let mut stream = TcpStream::connect(("127.0.0.1", port)).unwrap();
        write!(stream, "GET {target} HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n").unwrap();
        let mut reply = String::new();
        let _ = stream.read_to_string(&mut reply);
        reply
    }

    #[test]
    fn loopback_ignores_foreign_requests_and_returns_the_code_for_our_state() {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = listener.local_addr().unwrap().port();
        let client = std::thread::spawn(move || {
            let favicon = get(port, "/favicon.ico");
            let forged = get(port, "/?code=evil&state=other");
            let ours = get(port, "/?code=good-code&state=expected");
            (favicon, forged, ours)
        });
        let result = await_redirect(&listener, "expected", Instant::now() + Duration::from_secs(10), &|| false);
        let (favicon, forged, ours) = client.join().unwrap();
        assert_eq!(result, Redirect::Code("good-code".into()));
        assert!(favicon.starts_with("HTTP/1.1 404") && forged.starts_with("HTTP/1.1 404"));
        assert!(ours.starts_with("HTTP/1.1 200") && ours.contains("Amadeus'a dönebilirsin"));
    }

    #[test]
    fn a_trickling_connection_is_dropped_within_the_read_limit() {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = listener.local_addr().unwrap().port();
        let client = std::thread::spawn(move || {
            let mut stream = TcpStream::connect(("127.0.0.1", port)).unwrap();
            for _ in 0..40 {
                if stream.write_all(b"G").is_err() {
                    break;
                }
                std::thread::sleep(Duration::from_millis(200));
            }
        });
        let started = Instant::now();
        listener.set_nonblocking(true).unwrap();
        while redirect_step(&listener, "s").is_none() && started.elapsed() < Duration::from_secs(1) {
            std::thread::sleep(Duration::from_millis(10));
        }
        assert!(started.elapsed() < REQUEST_READ_LIMIT + Duration::from_secs(1));
        client.join().unwrap();
    }

    #[test]
    fn loopback_reports_denial_timeout_and_cancel() {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = listener.local_addr().unwrap().port();
        let client = std::thread::spawn(move || get(port, "/?error=access_denied&state=s"));
        assert_eq!(await_redirect(&listener, "s", Instant::now() + Duration::from_secs(10), &|| false), Redirect::Denied);
        client.join().unwrap();
        assert_eq!(await_redirect(&listener, "s", Instant::now(), &|| false), Redirect::Timeout);
        assert_eq!(await_redirect(&listener, "s", Instant::now() + Duration::from_secs(10), &|| true), Redirect::Cancelled);
    }

    #[test]
    fn client_config_validation_rejects_odd_values() {
        let ok = ClientConfig { client_id: "123-abc.apps.googleusercontent.com".into(), client_secret: "s".into() };
        assert!(ok.valid());
        assert!(!ClientConfig { client_id: "evil.example".into(), ..ok.clone() }.valid());
        assert!(!ClientConfig { client_id: "a b.apps.googleusercontent.com".into(), ..ok.clone() }.valid());
        assert!(!ClientConfig { client_secret: String::new(), ..ok }.valid());
    }

    fn token_with(claims: Value) -> String {
        format!("e30.{}.sig", b64url_encode(claims.to_string().as_bytes()))
    }

    #[test]
    fn finish_checks_nonce_and_audience_before_the_backend_and_never_returns_the_token() {
        use crate::auth::tests::{memory_auth, MockAuthHttp};
        let run = |f: std::pin::Pin<Box<dyn std::future::Future<Output = ()>>>| {
            tokio::runtime::Builder::new_current_thread().enable_all().build().unwrap().block_on(f)
        };
        run(Box::pin(async {
            let config = ClientConfig { client_id: "123-abc.apps.googleusercontent.com".into(), client_secret: "s".into() };
            let google = GoogleState::default();
            let mut api = ApiState::new().unwrap();
            api.set_test_backend_url(crate::api::DEFAULT_BACKEND_URL);
            api.auth = memory_auth(None);
            api.auth_http_mock = Some(MockAuthHttp::new_for_tests(vec![(
                "POST",
                "/auth/providers/google/login",
                None,
                200,
                json!({"status":"verified","suggested_username":"amadeus"}),
            )]));
            let wrong_nonce = token_with(json!({"nonce":"other","aud":config.client_id}));
            assert!(api.google_finish(&google, &config, "f", "login", wrong_nonce, "n").await.is_err());
            let wrong_aud = token_with(json!({"nonce":"n","aud":"999-x.apps.googleusercontent.com"}));
            assert!(api.google_finish(&google, &config, "f", "login", wrong_aud, "n").await.is_err());
            let good = token_with(json!({"nonce":"n","aud":config.client_id}));
            let (poll, _) = api.google_finish(&google, &config, "f", "setup", good.clone(), "n").await.unwrap();
            let ipc = serde_json::to_string(&poll).unwrap();
            assert_eq!(ipc, r#"{"status":"verified","suggested_username":"amadeus"}"#);
            assert_eq!(google.take("f").as_deref(), Some(good.as_str()));
            api.auth_http_mock.as_ref().unwrap().assert_finished_for_tests();
        }));
    }
}
