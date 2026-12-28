//! S3: the servers this app can run chats on (Settings > Sunucular).
//!
//! RFC 8252, the Hermes model: Rust makes a PKCE pair and a one-shot loopback
//! redirect, opens the server's own sign-in page in the system browser, and
//! redeems the one-time code it gets back with the verifier. The session goes
//! to the Keychain under the server's URL. The token never crosses IPC.
//!
//! The app is not "connected" to one server (S3): this Mac's backend and
//! gateway stay the app's own, and each chat picks its environment. A chat on a
//! server is sent there by target (api.rs) with that server's session. This
//! file keeps the list (connection_store.rs), signs in and out, and tests.
use crate::api::{ApiState, DEFAULT_BACKEND_URL, REMOTE_GATEWAY_PREFIX};
use crate::auth::SESSION_LABEL;
use crate::connection_store::{self, Saved, Store, LOCAL_ID};
use crate::google_auth::{b64url_encode, form, random_bytes, redirect_step, sha256, Redirect};
use serde::Serialize;
use serde_json::{json, Value};
use std::net::TcpListener;
use std::path::PathBuf;
use std::time::{Duration, Instant};
use tauri::State;

const FLOW_TIMEOUT: Duration = Duration::from_secs(5 * 60);
const PROBE_TIMEOUT: Duration = Duration::from_secs(8);

/// What Settings > Sunucular > Test reports: three separate answers, so a
/// failure says which part is wrong. Nothing from the server's replies crosses
/// IPC.
#[derive(Serialize, Debug, PartialEq)]
pub(crate) struct ConnectionTest {
    /// The address answers like an Amadeus server.
    server: bool,
    /// "valid", "expired" (signed in before, must sign in again), "none", or
    /// "unknown" when the server could not be reached.
    session: &'static str,
    /// The server's gateway answers for this session.
    gateway: bool,
}

fn home() -> Option<PathBuf> {
    std::env::var_os("HOME").map(PathBuf::from)
}

/// The saved servers, read once at startup.
pub(crate) fn saved_servers() -> Store {
    // Tests must not follow this Mac's real list.
    if cfg!(test) {
        return Store::default();
    }
    home().map(|home| connection_store::read_store(&home)).unwrap_or_default()
}

/// `https://host[:port]`, or plain http only for this Mac (a Docker stand-in
/// on localhost). No path, query, fragment or credentials: the URL is also the
/// Keychain account name for the session.
///
/// An address typed without a scheme gets one: http for this Mac, https for
/// everything else.
pub(crate) fn server_origin(raw: &str) -> Result<String, String> {
    let invalid = || "Geçerli bir sunucu adresi yaz (https://…)".to_owned();
    let url = reqwest::Url::parse(&with_scheme(raw.trim())).map_err(|_| invalid())?;
    let host = url.host_str().ok_or_else(invalid)?;
    let loopback = is_loopback(host);
    match url.scheme() {
        "https" => {}
        "http" if loopback => {}
        "http" => return Err("Uzak sunucu için https gerekli".into()),
        _ => return Err(invalid()),
    }
    if !url.username().is_empty()
        || url.password().is_some()
        || url.query().is_some()
        || url.fragment().is_some()
        || !matches!(url.path(), "" | "/")
    {
        return Err(invalid());
    }
    let origin = url.origin().ascii_serialization();
    if origin == DEFAULT_BACKEND_URL {
        return Err("Bu adres bu bilgisayarın kendi Amadeus'u".into());
    }
    Ok(origin)
}

fn is_loopback(host: &str) -> bool {
    matches!(host, "localhost" | "127.0.0.1" | "[::1]")
}

/// `host:port` would parse as scheme `host`, so only text with `://` is taken
/// as already having one.
fn with_scheme(raw: &str) -> String {
    if raw.is_empty() || raw.contains("://") {
        return raw.to_owned();
    }
    let loopback = reqwest::Url::parse(&format!("https://{raw}"))
        .ok()
        .and_then(|url| url.host_str().map(is_loopback))
        .unwrap_or(false);
    format!("{}://{raw}", if loopback { "http" } else { "https" })
}

impl ApiState {
    async fn remote_json(
        &self,
        method: reqwest::Method,
        url: String,
        body: Option<Value>,
    ) -> Result<(u16, Value), String> {
        let mut request = self.request_client.request(method, url).timeout(PROBE_TIMEOUT);
        if let Some(body) = body {
            request = request.json(&body);
        }
        let response = request
            .send()
            .await
            .map_err(|_| "Sunucuya bağlanılamadı".to_owned())?;
        let status = response.status().as_u16();
        Ok((status, response.json().await.unwrap_or(Value::Null)))
    }

    // An Amadeus server answers /auth/status; one with no account yet cannot
    // be signed in to (the owner is declared when the server is set up).
    async fn probe_server(&self, origin: &str) -> Result<(), String> {
        let (status, body) = self
            .remote_json(reqwest::Method::GET, format!("{origin}/auth/status"), None)
            .await?;
        match body.get("setup_required").and_then(Value::as_bool) {
            Some(false) if status == 200 => Ok(()),
            Some(true) if status == 200 => Err("Bu sunucuda henüz hesap yok. Sunucuyu kurarken AMADEUS_OWNER_USERNAME ve AMADEUS_OWNER_PASSWORD_HASH ver.".into()),
            _ => Err("Bu adreste bir Amadeus sunucusu bulunamadı".into()),
        }
    }

    async fn bearer_status(&self, url: String, token: &str) -> u16 {
        self.request_client
            .get(url)
            .bearer_auth(token)
            .timeout(PROBE_TIMEOUT)
            .send()
            .await
            .map(|response| response.status().as_u16())
            .unwrap_or(0)
    }

    // Read-only: the check never signs the user out or changes the stored
    // session, except that a swap with the refresh token is allowed (it is
    // what the next request would do anyway).
    async fn test_remote(&self, origin: &str) -> Result<ConnectionTest, String> {
        let origin = origin.to_owned();
        let (status, body) = self
            .remote_json(reqwest::Method::GET, format!("{origin}/auth/status"), None)
            .await
            .unwrap_or((0, Value::Null));
        if status != 200 || body.get("setup_required").is_none() {
            return Ok(ConnectionTest { server: false, session: "unknown", gateway: false });
        }
        let Some(mut token) = self.fresh_session_token(&origin).await? else {
            return Ok(ConnectionTest { server: true, session: "none", gateway: false });
        };
        let mut me = self.bearer_status(format!("{origin}/auth/me"), &token).await;
        if me == 401 && matches!(self.renew_session_at(&origin, Some(&token)).await, Ok(true)) {
            if let Some(renewed) = self.auth.token(&origin).await? {
                token = renewed;
                me = self.bearer_status(format!("{origin}/auth/me"), &token).await;
            }
        }
        let session = match me {
            200 => "valid",
            401 => "expired",
            _ => "unknown",
        };
        let gateway = session == "valid"
            && self
                .bearer_status(format!("{origin}{REMOTE_GATEWAY_PREFIX}/v1/chat/turns?active=1"), &token)
                .await
                == 200;
        Ok(ConnectionTest { server: true, session, gateway })
    }
}

/// One line of the servers list. The address is shown as typed in Settings;
/// the session token never leaves Rust.
#[derive(Serialize)]
pub(crate) struct ServerView {
    id: String,
    name: String,
    url: String,
    /// A session is stored for this server (it may still have expired).
    signed_in: bool,
}

#[derive(Serialize)]
pub(crate) struct ServerList {
    servers: Vec<ServerView>,
    /// Where new chats start: `local` or a server id.
    default_env: String,
}

impl ApiState {
    async fn server_list(&self) -> Result<ServerList, String> {
        let store = self.servers();
        let mut servers = Vec::with_capacity(store.servers.len());
        for saved in &store.servers {
            let signed_in = self.auth.token(&saved.url).await?.is_some();
            servers.push(ServerView { id: saved.id.clone(), name: saved.name.clone(), url: saved.url.clone(), signed_in });
        }
        Ok(ServerList { servers, default_env: store.default_env_id().to_owned() })
    }

    /// Changes the saved list and makes the change visible to requests.
    fn change_servers<T>(&self, change: impl FnOnce(&mut Store) -> Result<T, String>) -> Result<T, String> {
        let home = home().ok_or("HOME ortam değişkeni bulunamadı")?;
        connection_store::update_store(&home, change, |store| self.set_servers(store.clone()))
    }

    fn saved_server(&self, id: &str) -> Result<Saved, String> {
        self.servers().find(id).cloned().ok_or_else(|| "Sunucu bulunamadı".to_owned())
    }

    /// Browser sign-in to `origin` up to the point a session exists: probe,
    /// PKCE, system browser, one-shot redirect, code exchange. Returns the
    /// server's session reply. Nothing is stored yet.
    async fn browser_sign_in(&self, app: &tauri::AppHandle, origin: &str, flow_id: &str) -> Result<Value, String> {
        use tauri_plugin_opener::OpenerExt;
        if flow_id.is_empty() || flow_id.len() > 64 {
            return Err("Geçersiz giriş isteği".into());
        }
        self.probe_server(origin).await?;
        let verifier = b64url_encode(&random_bytes::<32>()?);
        let challenge = b64url_encode(&sha256(verifier.as_bytes())?);
        let expected_state = b64url_encode(&random_bytes::<16>()?);
        let listener = TcpListener::bind("127.0.0.1:0").map_err(|_| "Yerel giriş adresi açılamadı")?;
        let port = listener.local_addr().map_err(|_| "Yerel giriş adresi açılamadı")?.port();
        let redirect_uri = format!("http://127.0.0.1:{port}/callback");
        let authorize = format!(
            "{origin}/auth/native/authorize?{}",
            form(&[
                ("code_challenge", &challenge),
                ("code_challenge_method", "S256"),
                ("redirect_uri", &redirect_uri),
                ("state", &expected_state),
            ])
        );
        // Cancelled during the checks above: no browser tab for a dead flow.
        if self.auth.take_cancelled(flow_id) {
            return Err("Giriş iptal edildi".into());
        }
        app.opener()
            .open_url(authorize, None::<String>)
            .map_err(|_| "Tarayıcı açılamadı".to_owned())?;

        listener
            .set_nonblocking(true)
            .map_err(|_| "Yerel giriş adresi açılamadı")?;
        let deadline = Instant::now() + FLOW_TIMEOUT;
        let redirect = loop {
            if self.auth.is_cancelled(flow_id) {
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
            Redirect::Denied => return Err("Giriş tarayıcıda iptal edildi".into()),
            Redirect::Timeout => return Err("Giriş zaman aşımına uğradı; yeniden dene".into()),
            Redirect::Cancelled => {
                self.auth.take_cancelled(flow_id);
                return Err("Giriş iptal edildi".into());
            }
        };
        let (status, reply) = self
            .remote_json(
                reqwest::Method::POST,
                format!("{origin}/auth/native/token"),
                Some(json!({ "code": code, "code_verifier": verifier, "label": SESSION_LABEL })),
            )
            .await?;
        let has_token = reply.get("token").and_then(Value::as_str).is_some_and(|token| status == 200 && !token.is_empty());
        if !has_token {
            return Err("Sunucu girişi tamamlanamadı".into());
        }
        Ok(reply)
    }

    /// Closes a session this app just opened and will not keep.
    async fn revoke(&self, origin: &str, token: &str) {
        let _ = self
            .request_client
            .post(format!("{origin}/auth/logout"))
            .bearer_auth(token)
            .timeout(PROBE_TIMEOUT)
            .send()
            .await;
    }

    /// Stores the session of a finished sign-in, unless the user cancelled
    /// meanwhile (then the session is closed again). Caller holds the
    /// operation lock.
    async fn keep_session(&self, origin: &str, flow_id: &str, reply: &Value) -> Result<(), String> {
        let token = reply.get("token").and_then(Value::as_str).unwrap_or_default().to_owned();
        if self.auth.take_cancelled(flow_id) {
            self.revoke(origin, &token).await;
            return Err("Giriş iptal edildi".into());
        }
        if let Err(error) = self
            .auth
            .save_with_refresh(origin, token.clone(), crate::auth::refresh_credential_of(reply))
            .await
        {
            self.revoke(origin, &token).await;
            return Err(error);
        }
        // Cancel can land while the Keychain write waits (an approval prompt).
        if self.auth.take_cancelled(flow_id) {
            let _ = self.auth.forget_session(origin).await;
            self.revoke(origin, &token).await;
            return Err("Giriş iptal edildi".into());
        }
        Ok(())
    }

    /// Ends this Mac's session on a server (best effort on the server) and
    /// forgets it here.
    async fn sign_out_server(&self, origin: &str) -> Result<(), String> {
        // Not while a request swaps the refresh token: the logout would race
        // it for the same token and could end up on a session already retired.
        let _refreshing = self.auth.refresh_gate.lock().await;
        self.sign_out_stored(origin).await;
        self.auth.forget_session(origin).await
    }
}

fn host_name(origin: &str) -> String {
    reqwest::Url::parse(origin).ok().and_then(|url| url.host_str().map(str::to_owned)).unwrap_or_else(|| origin.to_owned())
}

#[tauri::command]
pub(crate) async fn server_list(state: State<'_, ApiState>) -> Result<ServerList, String> {
    state.server_list().await
}

/// Adds a server: sign in in the browser, then save it. Address and name are
/// checked first, so a repeat never opens a browser tab.
#[tauri::command]
pub(crate) async fn server_add(
    app: tauri::AppHandle,
    state: State<'_, ApiState>,
    url: String,
    name: Option<String>,
    flow_id: String,
) -> Result<ServerList, String> {
    let origin = server_origin(&url)?;
    if origin == state.backend_url() {
        return Err("Bu adres bu bilgisayarın kendi Amadeus'u".into());
    }
    let name = connection_store::clean_name(name.as_deref().filter(|name| !name.trim().is_empty()).unwrap_or(&host_name(&origin)))?;
    // The same checks the save will make, before any browser tab opens.
    let mut probe = state.servers();
    probe.add("check".into(), &name, &origin)?;
    let reply = state.browser_sign_in(&app, &origin, &flow_id).await?;

    let _operation = state.auth.operation.lock().await;
    state.keep_session(&origin, &flow_id, &reply).await?;
    let token = reply.get("token").and_then(Value::as_str).unwrap_or_default().to_owned();
    let id = connection_store::new_id()?;
    if let Err(error) = state.change_servers(|store| store.add(id, &name, &origin)) {
        // The session is only undone if this sign-in made it: an address that
        // was added meanwhile keeps the session that replaced its own.
        if state.servers().find_url(&origin).is_none() {
            let _ = state.auth.forget_session(&origin).await;
            state.revoke(&origin, &token).await;
        }
        return Err(error);
    }
    drop(_operation);
    state.server_list().await
}

/// Signs in again to a saved server (its session ended or was never made).
#[tauri::command]
pub(crate) async fn server_sign_in(
    app: tauri::AppHandle,
    state: State<'_, ApiState>,
    id: String,
    flow_id: String,
) -> Result<ServerList, String> {
    let saved = state.saved_server(&id)?;
    let reply = state.browser_sign_in(&app, &saved.url, &flow_id).await?;
    let _operation = state.auth.operation.lock().await;
    // Removed or readdressed while the browser was open: the session belongs
    // to an address that is no longer this entry's.
    let still_there = state.servers().find(&id).is_some_and(|now| now.url == saved.url);
    if !still_there {
        let token = reply.get("token").and_then(Value::as_str).unwrap_or_default().to_owned();
        state.revoke(&saved.url, &token).await;
        return Err("Sunucu bu sırada değişti; yeniden dene".into());
    }
    state.keep_session(&saved.url, &flow_id, &reply).await?;
    drop(_operation);
    state.server_list().await
}

#[tauri::command]
pub(crate) async fn server_sign_out(state: State<'_, ApiState>, id: String) -> Result<ServerList, String> {
    let saved = state.saved_server(&id)?;
    let _operation = state.auth.operation.lock().await;
    state.sign_out_server(&saved.url).await?;
    drop(_operation);
    state.server_list().await
}

#[tauri::command]
pub(crate) async fn server_rename(state: State<'_, ApiState>, id: String, name: String) -> Result<ServerList, String> {
    state.change_servers(|store| store.rename(&id, &name))?;
    state.server_list().await
}

/// Removes a server from the list. This Mac's session there is closed; the
/// server's own accounts and chats are not touched.
#[tauri::command]
pub(crate) async fn server_remove(state: State<'_, ApiState>, id: String) -> Result<ServerList, String> {
    let saved = state.saved_server(&id)?;
    let _operation = state.auth.operation.lock().await;
    // The local session goes first: if the Keychain refuses, the entry stays
    // and the removal can be tried again.
    state.sign_out_server(&saved.url).await?;
    state.change_servers(|store| store.remove(&id))?;
    drop(_operation);
    state.server_list().await
}

/// Where new chats start: `local` or a server id.
#[tauri::command]
pub(crate) async fn server_set_default(state: State<'_, ApiState>, id: String) -> Result<ServerList, String> {
    state.change_servers(|store| store.set_default_env(&id))?;
    state.server_list().await
}

#[tauri::command]
pub(crate) async fn server_test(state: State<'_, ApiState>, id: String) -> Result<ConnectionTest, String> {
    if id == LOCAL_ID {
        return Err("Test yalnız kayıtlı sunucular için".into());
    }
    let saved = state.saved_server(&id)?;
    state.test_remote(&saved.url).await
}

#[tauri::command]
pub(crate) async fn connection_cancel(state: State<'_, ApiState>, flow_id: String) -> Result<(), String> {
    state.auth.cancel_flow(&flow_id);
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn server_origin_accepts_https_and_local_http_only() {
        assert_eq!(server_origin("https://amadeus.example.test/").unwrap(), "https://amadeus.example.test");
        assert_eq!(server_origin(" https://amadeus.example.test:8443 ").unwrap(), "https://amadeus.example.test:8443");
        assert_eq!(server_origin("http://localhost:3200").unwrap(), "http://localhost:3200");
        assert_eq!(server_origin("http://127.0.0.1:3200/").unwrap(), "http://127.0.0.1:3200");
        // No scheme: http for loopback, https for the rest.
        assert_eq!(server_origin("amadeus.example.test").unwrap(), "https://amadeus.example.test");
        assert_eq!(server_origin(" amadeus.example.test:8443/ ").unwrap(), "https://amadeus.example.test:8443");
        assert_eq!(server_origin("localhost:3200").unwrap(), "http://localhost:3200");
        assert_eq!(server_origin("127.0.0.1:3200").unwrap(), "http://127.0.0.1:3200");
        assert_eq!(server_origin("[::1]:3200").unwrap(), "http://[::1]:3200");
        for bad in [
            "amadeus.example.test/path",
            "user:pw@amadeus.example.test",
            "not a host",
            DEFAULT_BACKEND_URL.trim_start_matches("http://"),
            "http://amadeus.example.test",
            "ftp://amadeus.example.test",
            "https://user:pw@amadeus.example.test",
            "https://amadeus.example.test/path",
            "https://amadeus.example.test/?x=1",
            "https://amadeus.example.test/#x",
            DEFAULT_BACKEND_URL,
            "",
        ] {
            assert!(server_origin(bad).is_err(), "{bad} should be refused");
        }
    }

    /// A server on loopback that answers each request from `routes`
    /// (path prefix, status, body) and counts them.
    fn fixture_server(routes: Vec<(&'static str, u16, &'static str)>) -> String {
        use std::io::{Read, Write};
        let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let origin = format!("http://{}", listener.local_addr().unwrap());
        std::thread::spawn(move || {
            for stream in listener.incoming() {
                let Ok(mut stream) = stream else { break };
                let mut buffer = [0u8; 4096];
                let read = stream.read(&mut buffer).unwrap_or(0);
                let head = String::from_utf8_lossy(&buffer[..read]).to_string();
                let path = head.split_whitespace().nth(1).unwrap_or("").to_owned();
                let authorized = head.to_lowercase().contains("authorization: bearer good-session");
                let (status, body) = routes
                    .iter()
                    .find(|(prefix, ..)| path.starts_with(prefix))
                    .map(|(prefix, status, body)| {
                        // Everything but /auth/status needs the right session.
                        if *prefix == "/auth/status" || authorized { (*status, *body) } else { (401, "{}") }
                    })
                    .unwrap_or((404, "{}"));
                let _ = write!(
                    stream,
                    "HTTP/1.1 {status} X\r\ncontent-type: application/json\r\ncontent-length: {}\r\nconnection: close\r\n\r\n{body}",
                    body.len()
                );
            }
        });
        origin
    }
    fn run<T>(operation: impl std::future::Future<Output = T>) -> T {
        tokio::runtime::Builder::new_current_thread().enable_all().build().unwrap().block_on(operation)
    }
    fn api_for(origin: &str, token: Option<&str>) -> ApiState {
        let mut api = ApiState::new().unwrap();
        api.set_test_backend_url(origin);
        api.auth = crate::auth::tests::memory_auth_for(origin, token);
        api
    }

    #[test]
    fn the_test_reports_server_session_and_gateway_separately() {
        let origin = fixture_server(vec![
            ("/auth/status", 200, r#"{"setup_required":false}"#),
            ("/auth/me", 200, "{}"),
            ("/gateway/v1/chat/turns", 200, "[]"),
        ]);
        let api = api_for(&origin, Some("good-session"));
        assert_eq!(run(api.test_remote(&origin)), Ok(ConnectionTest { server: true, session: "valid", gateway: true }));

        let no_gateway = fixture_server(vec![
            ("/auth/status", 200, r#"{"setup_required":false}"#),
            ("/auth/me", 200, "{}"),
            ("/gateway/", 502, "{}"),
        ]);
        let api = api_for(&no_gateway, Some("good-session"));
        assert_eq!(run(api.test_remote(&no_gateway)), Ok(ConnectionTest { server: true, session: "valid", gateway: false }));

        let api = api_for(&origin, Some("old-session"));
        assert_eq!(run(api.test_remote(&origin)), Ok(ConnectionTest { server: true, session: "expired", gateway: false }));
        // An expired session is only reported, never erased by a check.
        assert!(run(api.auth.token(&origin)).unwrap().is_some());

        let api = api_for(&origin, None);
        assert_eq!(run(api.test_remote(&origin)), Ok(ConnectionTest { server: true, session: "none", gateway: false }));

        let not_amadeus = fixture_server(vec![("/auth/status", 404, "{}")]);
        let api = api_for(&not_amadeus, Some("good-session"));
        assert_eq!(run(api.test_remote(&not_amadeus)), Ok(ConnectionTest { server: false, session: "unknown", gateway: false }));

        let api = api_for("http://127.0.0.1:1", Some("good-session"));
        assert_eq!(run(api.test_remote("http://127.0.0.1:1")), Ok(ConnectionTest { server: false, session: "unknown", gateway: false }));
    }

    #[test]
    fn leaving_a_server_whose_session_token_expired_renews_then_signs_out() {
        use std::io::{Read, Write};
        use std::sync::{Arc, Mutex};
        let seen: Arc<Mutex<Vec<String>>> = Arc::default();
        let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let origin = format!("http://{}", listener.local_addr().unwrap());
        let log = seen.clone();
        std::thread::spawn(move || {
            for stream in listener.incoming() {
                let Ok(mut stream) = stream else { break };
                let mut buffer = [0u8; 4096];
                let read = stream.read(&mut buffer).unwrap_or(0);
                let head = String::from_utf8_lossy(&buffer[..read]).to_lowercase();
                let path = head.split_whitespace().nth(1).unwrap_or("").to_owned();
                let bearer = head.lines().find_map(|l| l.strip_prefix("authorization: bearer ")).unwrap_or("").to_owned();
                log.lock().unwrap().push(format!("{path} {bearer}"));
                let (status, body) = match (path.as_str(), bearer.as_str()) {
                    ("/auth/logout", "session-one") => (401, "{}".to_owned()),
                    ("/auth/logout", "session-two") => (204, String::new()),
                    ("/auth/refresh", _) => (200, r#"{"token":"session-two","refresh_token":"refresh-two","user":{"id":"u","username":"n"},"expires_at":"2099-01-01T00:00:00.000Z"}"#.to_owned()),
                    _ => (404, "{}".to_owned()),
                };
                let _ = write!(stream, "HTTP/1.1 {status} X\r\ncontent-length: {}\r\nconnection: close\r\n\r\n{body}", body.len());
            }
        });
        let api = api_for(DEFAULT_BACKEND_URL, None);
        run(async {
            api.auth
                .save_with_refresh(&origin, "session-one".into(), Some(crate::auth::RefreshCredential { refresh_token: "refresh-one".into(), access_expires_at: 1 }))
                .await
                .unwrap();
            // The cache now belongs to another server, as after a switch.
            api.auth.save(DEFAULT_BACKEND_URL, "home".into()).await.unwrap();
            api.sign_out_stored(&origin).await;
        });
        assert_eq!(
            *seen.lock().unwrap(),
            vec!["/auth/logout session-one", "/auth/refresh ", "/auth/logout session-two"]
        );
    }

    #[test]
    fn signing_out_of_a_server_closes_its_session_and_leaves_the_others_alone() {
        let server = fixture_server(vec![("/auth/logout", 204, "")]);
        let api = api_for(DEFAULT_BACKEND_URL, Some("good-session"));
        run(async {
            api.auth.save(&server, "good-session".into()).await.unwrap();
            api.sign_out_server(&server).await.unwrap();
            assert!(api.auth.token(&server).await.unwrap().is_none());
            // This Mac's own session was not touched.
            assert_eq!(api.auth.token(DEFAULT_BACKEND_URL).await.unwrap().as_deref(), Some("good-session"));
        });
    }

    #[test]
    fn a_host_name_is_the_default_name_of_a_server() {
        assert_eq!(host_name("https://amadeus.example.test:8443"), "amadeus.example.test");
        assert_eq!(host_name("http://localhost:3200"), "localhost");
    }
}
