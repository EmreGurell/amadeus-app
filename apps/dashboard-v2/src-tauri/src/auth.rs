//! Credentials stay in Rust. IPC exposes account metadata, never bearer tokens.
use crate::api::{ApiState, DEFAULT_BACKEND_URL};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use std::sync::Arc;
use std::time::Duration;
use tauri::{Emitter, State};
use tokio::sync::{Mutex, OnceCell};

pub(crate) const SESSION_EXPIRED_EVENT: &str = "backend-session-expired";
const SESSION_SERVICE: &str = "local.amadeus.desktop.session";
// S2: the refresh token and when the session token it goes with runs out, one
// JSON entry per server next to the session token.
const REFRESH_SERVICE: &str = "local.amadeus.desktop.refresh";
// A session token this close to its end is swapped before the next request.
const RENEW_BEFORE_MS: i64 = 5 * 60_000;
// Keep service-only lookups of the existing gateway bearer unambiguous.
const GATEWAY_BACKEND_SERVICE: &str = "local.amadeus.gateway.backend";
const GATEWAY_DEVICE_NAME: &str = "Amadeus local gateway";
pub(crate) const SESSION_LABEL: &str = "Amadeus desktop";

pub(crate) trait CredentialStore: Send + Sync {
    fn read(&self, service: &str, account: &str) -> Result<Option<String>, String>;
    fn write(&self, service: &str, account: &str, secret: &str) -> Result<(), String>;
    fn delete(&self, service: &str, account: &str) -> Result<(), String>;
}
struct KeychainStore;

// The Keychain on macOS, the Credential Manager on Windows.
#[cfg(any(target_os = "macos", windows))]
fn entry(service: &str, account: &str) -> Result<keyring::Entry, String> {
    keyring::Entry::new(service, account).map_err(|_| "Keychain kaydı açılamadı".into())
}

#[cfg(any(target_os = "macos", windows))]
impl CredentialStore for KeychainStore {
    fn read(&self, service: &str, account: &str) -> Result<Option<String>, String> {
        match entry(service, account)?.get_password() {
            Ok(secret) => Ok(Some(secret)),
            Err(keyring::Error::NoEntry) => Ok(None),
            Err(_) => Err("Keychain kimlik bilgisi okunamadı".into()),
        }
    }
    fn write(&self, service: &str, account: &str, secret: &str) -> Result<(), String> {
        entry(service, account)?
            .set_password(secret)
            .map_err(|_| "Keychain kimlik bilgisi kaydedilemedi".into())
    }
    fn delete(&self, service: &str, account: &str) -> Result<(), String> {
        match entry(service, account)?.delete_credential() {
            Ok(()) | Err(keyring::Error::NoEntry) => Ok(()),
            Err(_) => Err("Keychain kimlik bilgisi silinemedi".into()),
        }
    }
}

#[cfg(not(any(target_os = "macos", windows)))]
impl CredentialStore for KeychainStore {
    fn read(&self, _: &str, _: &str) -> Result<Option<String>, String> {
        Err("Güvenli oturum depolama bu sistemde desteklenmiyor".into())
    }
    fn write(&self, _: &str, _: &str, _: &str) -> Result<(), String> {
        Err("Güvenli oturum depolama bu sistemde desteklenmiyor".into())
    }
    fn delete(&self, _: &str, _: &str) -> Result<(), String> {
        Err("Güvenli oturum depolama bu sistemde desteklenmiyor".into())
    }
}

// A session read from the Keychain, kept per server (S3): this Mac's backend
// and every saved server a chat may be talking to at the same time.
#[derive(Default)]
struct CachedSession {
    token: Option<String>,
    refresh: Option<RefreshCredential>,
}
#[derive(Clone, Deserialize, Serialize, PartialEq, Debug)]
pub(crate) struct RefreshCredential {
    pub(crate) refresh_token: String,
    /// Unix milliseconds at which the session token stops working.
    pub(crate) access_expires_at: i64,
}

pub(crate) struct AuthState {
    store: Arc<dyn CredentialStore>,
    session: Mutex<std::collections::HashMap<String, CachedSession>>,
    // Serialize setup/login/logout and gateway enrollment, including Keychain I/O.
    pub(crate) operation: Mutex<()>,
    // One refresh at a time: the server retires a refresh token on use, so two
    // concurrent calls with the same one would look like a replay.
    pub(crate) refresh_gate: Mutex<()>,
    app: OnceCell<tauri::AppHandle>,
    // Provider flows the UI abandoned: a late approval must not sign in.
    cancelled_flows: std::sync::Mutex<std::collections::HashSet<String>>,
    // Tests point this at a temp file; the app uses the backend's default.
    local_key_path: Option<std::path::PathBuf>,
}

impl Default for AuthState {
    fn default() -> Self {
        Self::with_store(Arc::new(KeychainStore))
    }
}

impl AuthState {
    fn with_store(store: Arc<dyn CredentialStore>) -> Self {
        Self {
            store,
            session: Mutex::new(Default::default()),
            operation: Mutex::new(()),
            refresh_gate: Mutex::new(()),
            app: OnceCell::new(),
            cancelled_flows: Default::default(),
            local_key_path: None,
        }
    }
    // The owner key the local backend wrote for this OS user (Hermes model:
    // the app signs in to its own backend without a login screen).
    fn local_owner_key(&self) -> Option<String> {
        let path = self.local_key_path.clone().or_else(|| {
            std::env::var_os("AMADEUS_LOCAL_OWNER_KEY_PATH")
                .map(std::path::PathBuf::from)
                .or_else(|| {
                    let home = std::path::PathBuf::from(std::env::var_os("HOME")?);
                    Some(if cfg!(feature = "standalone") {
                        crate::bundled::owner_key_path(&home)
                    } else {
                        home.join(".amadeus/secrets/local-owner.key")
                    })
                })
        })?;
        let key = std::fs::read_to_string(path).ok()?.trim().to_owned();
        (key.len() == 43
            && key
                .bytes()
                .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_'))
        .then_some(key)
    }
    pub(crate) fn cancel_flow(&self, flow_id: &str) {
        let mut cancelled = self.cancelled_flows.lock().unwrap();
        // Flow ids are random and short-lived; bound the set, not the ids.
        if cancelled.len() >= 64 {
            cancelled.clear();
        }
        cancelled.insert(flow_id.to_owned());
    }
    pub(crate) fn is_cancelled(&self, flow_id: &str) -> bool {
        self.cancelled_flows.lock().unwrap().contains(flow_id)
    }
    pub(crate) fn take_cancelled(&self, flow_id: &str) -> bool {
        self.cancelled_flows.lock().unwrap().remove(flow_id)
    }
    pub(crate) fn set_app(&self, app: tauri::AppHandle) {
        let _ = self.app.set(app);
    }
    /// The token this app and its gateway share. A package makes its own at the
    /// first start.
    #[cfg(feature = "standalone")]
    pub(crate) async fn local_gateway_token(&self) -> Option<String> {
        use crate::bundled::{GATEWAY_TOKEN_ACCOUNT, GATEWAY_TOKEN_SERVICE};
        match self.stored(GATEWAY_TOKEN_SERVICE, GATEWAY_TOKEN_ACCOUNT).await {
            Ok(Some(token)) if !token.is_empty() => return Some(token),
            Ok(_) => {}
            // Unreadable is not absent: a new token would lock out the gateway
            // that is running with the old one.
            Err(error) => {
                eprintln!("Gateway anahtarı okunamadı: {error}");
                return None;
            }
        }
        let token =
            crate::google_auth::b64url_encode(&crate::google_auth::random_bytes::<32>().ok()?);
        self.persist(GATEWAY_TOKEN_SERVICE, GATEWAY_TOKEN_ACCOUNT, Some(token.clone()))
            .await
            .ok()?;
        Some(token)
    }
    #[cfg(all(target_os = "macos", not(feature = "standalone")))]
    pub(crate) async fn local_gateway_token(&self) -> Option<String> {
        crate::api::keychain_token().await
    }
    #[cfg(not(any(target_os = "macos", feature = "standalone")))]
    pub(crate) async fn local_gateway_token(&self) -> Option<String> {
        None
    }
    pub(crate) async fn gateway_device_token(&self) -> Result<Option<String>, String> {
        self.stored(GATEWAY_BACKEND_SERVICE, DEFAULT_BACKEND_URL).await
    }
    pub(crate) async fn stored(&self, service: &'static str, account: &str) -> Result<Option<String>, String> {
        let store = self.store.clone();
        let account = account.to_owned();
        tokio::task::spawn_blocking(move || store.read(service, &account))
            .await
            .map_err(|_| "Keychain işlemi tamamlanamadı".to_owned())?
    }
    pub(crate) async fn persist(
        &self,
        service: &'static str,
        account: &str,
        token: Option<String>,
    ) -> Result<(), String> {
        let store = self.store.clone();
        let account = account.to_owned();
        tokio::task::spawn_blocking(move || match token {
            Some(token) => store.write(service, &account, &token),
            None => store.delete(service, &account),
        })
        .await
        .map_err(|_| "Keychain işlemi tamamlanamadı".to_owned())?
    }
    pub(crate) async fn token(&self, backend: &str) -> Result<Option<String>, String> {
        let mut sessions = self.session.lock().await;
        if !sessions.contains_key(backend) {
            let token = self.stored(SESSION_SERVICE, backend).await?;
            // A refresh entry that cannot be read only means no silent renewal.
            let refresh = self
                .stored(REFRESH_SERVICE, backend)
                .await
                .ok()
                .flatten()
                .and_then(|raw| serde_json::from_str(&raw).ok());
            sessions.insert(backend.to_owned(), CachedSession { token, refresh });
        }
        Ok(sessions[backend].token.clone())
    }
    #[cfg(test)]
    pub(crate) async fn save(&self, backend: &str, token: String) -> Result<(), String> {
        self.save_with_refresh(backend, token, None).await
    }
    pub(crate) async fn save_with_refresh(
        &self,
        backend: &str,
        token: String,
        refresh: Option<RefreshCredential>,
    ) -> Result<(), String> {
        let mut sessions = self.session.lock().await;
        self.persist(SESSION_SERVICE, backend, Some(token.clone()))
            .await?;
        let raw = refresh.as_ref().and_then(|r| serde_json::to_string(r).ok());
        if let Err(error) = self.persist(REFRESH_SERVICE, backend, raw).await {
            // A stale refresh token beside a new session would be replayed,
            // and a restart would pair it with the wrong session.
            let _ = self.persist(REFRESH_SERVICE, backend, None).await;
            sessions.insert(backend.to_owned(), CachedSession { token: Some(token), refresh: None });
            return Err(error);
        }
        sessions.insert(backend.to_owned(), CachedSession { token: Some(token), refresh });
        Ok(())
    }
    /// Replaces the session only if it is still `expected`: the check and the
    /// write happen under one lock, so a sign-in or sign-out that slipped in
    /// while a refresh was out is never overwritten. False: not stored.
    pub(crate) async fn save_if_current(
        &self,
        backend: &str,
        expected: &str,
        token: String,
        refresh: RefreshCredential,
    ) -> Result<bool, String> {
        let mut sessions = self.session.lock().await;
        let loaded = sessions.contains_key(backend);
        let current = match sessions.get(backend) {
            Some(session) => session.token.clone(),
            None => self.stored(SESSION_SERVICE, backend).await?,
        };
        if current.as_deref() != Some(expected) {
            return Ok(false);
        }
        let raw = serde_json::to_string(&refresh).ok();
        let written = match self.persist(SESSION_SERVICE, backend, Some(token.clone())).await {
            Ok(()) => self.persist(REFRESH_SERVICE, backend, raw).await,
            Err(error) => Err(error),
        };
        if let Err(error) = written {
            // The server already retired the old refresh token. It must not
            // stay on disk (a restart would replay it and the server would
            // close the session), and this run keeps the new pair in memory.
            let _ = self.persist(REFRESH_SERVICE, backend, None).await;
            if !loaded {
                return Err(error);
            }
        }
        if loaded {
            sessions.insert(backend.to_owned(), CachedSession { token: Some(token), refresh: Some(refresh) });
        }
        Ok(true)
    }
    /// The refresh credential of the cached session of `backend`.
    pub(crate) async fn refresh_credential(&self, backend: &str) -> Option<RefreshCredential> {
        self.session.lock().await.get(backend).and_then(|session| session.refresh.clone())
    }
    // A late 401 from an old request must not delete a newer login. `announce`:
    // tell the app its own sign-in ended (this Mac's backend only; a saved
    // server's ended session shows in that server's entry).
    pub(crate) async fn unauthorized(
        &self,
        backend: &str,
        sent_token: Option<&str>,
        announce: bool,
    ) -> Result<bool, String> {
        let mut sessions = self.session.lock().await;
        let Some(session) = sessions.get_mut(backend).filter(|session| session.token.as_deref() == sent_token) else {
            return Ok(false);
        };
        session.token = None;
        session.refresh = None;
        let _ = self.persist(REFRESH_SERVICE, backend, None).await;
        let result = self.persist(SESSION_SERVICE, backend, None).await;
        if announce {
            if let Some(app) = self.app.get() {
                let _ = app.emit(SESSION_EXPIRED_EVENT, ());
            }
        }
        result?;
        Ok(true)
    }
    /// Another server's stored refresh credential, without touching the cache.
    pub(crate) async fn stored_refresh(&self, backend: &str) -> Option<RefreshCredential> {
        self.stored(REFRESH_SERVICE, backend)
            .await
            .ok()
            .flatten()
            .and_then(|raw| serde_json::from_str(&raw).ok())
    }
    // Another server's stored session, without touching the cached one.
    pub(crate) async fn stored_session(&self, backend: &str) -> Result<Option<String>, String> {
        self.stored(SESSION_SERVICE, backend).await
    }
    pub(crate) async fn forget_session(&self, backend: &str) -> Result<(), String> {
        let mut sessions = self.session.lock().await;
        if let Some(session) = sessions.get_mut(backend) {
            session.token = None;
            session.refresh = None;
        }
        let _ = self.persist(REFRESH_SERVICE, backend, None).await;
        self.persist(SESSION_SERVICE, backend, None).await
    }
    pub(crate) async fn clear(&self, backend: &str) -> Result<(), String> {
        let mut sessions = self.session.lock().await;
        sessions.insert(backend.to_owned(), CachedSession::default());
        let _ = self.persist(REFRESH_SERVICE, backend, None).await;
        self.persist(SESSION_SERVICE, backend, None).await
    }
}

#[derive(Deserialize, Serialize)]
pub(crate) struct AccountIdentity {
    kind: String,
    id: String,
    name: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    linked_providers: Option<Vec<String>>,
}
#[derive(Deserialize, Serialize)]
pub(crate) struct ProviderFlow {
    flow_id: String,
    user_code: String,
    verification_uri: String,
    expires_in: u64,
    interval: u64,
}
#[derive(Deserialize, Serialize)]
pub(crate) struct LinkedProvider {
    provider: String,
    handle: Option<String>,
}
#[derive(Deserialize, Serialize)]
pub(crate) struct AccountView {
    id: String,
    username: String,
    has_password: bool,
    providers: Vec<LinkedProvider>,
}
/// Poll outcome for the UI. A session reply never crosses IPC: Rust stores
/// the token and reports only `signed_in` with the account metadata.
#[derive(Serialize)]
#[serde(tag = "status", rename_all = "snake_case")]
pub(crate) enum ProviderPoll {
    Pending,
    Expired,
    Denied,
    Error,
    NotLinked,
    Linked,
    LinkedElsewhere,
    Verified { suggested_username: String },
    SignedIn { user: SessionUser, expires_at: String },
}
#[derive(Deserialize)]
struct SessionReply {
    token: String,
    user: SessionUser,
    expires_at: String,
    // Absent from a server that predates refresh tokens: the session then
    // simply runs out.
    #[serde(default)]
    refresh_token: Option<String>,
}
impl SessionReply {
    fn refresh_credential(&self) -> Option<RefreshCredential> {
        let refresh_token = self.refresh_token.clone().filter(|t| !t.is_empty())?;
        let expires = chrono_ms(&self.expires_at)?;
        Some(RefreshCredential { refresh_token, access_expires_at: expires })
    }
}
/// The refresh credential in a raw session reply (the browser sign-in reads
/// its reply as a plain value), if the server sent one.
pub(crate) fn refresh_credential_of(reply: &Value) -> Option<RefreshCredential> {
    serde_json::from_value::<SessionReply>(reply.clone()).ok()?.refresh_credential()
}
/// `2026-09-17T10:00:00.000Z` (what the backend's JSON dates look like) as
/// Unix milliseconds. No date crate in this app, and only UTC is ever sent.
fn chrono_ms(iso: &str) -> Option<i64> {
    let (date, time) = iso.strip_suffix('Z')?.split_once('T')?;
    let mut d = date.split('-');
    let (year, month, day) = (
        d.next()?.parse::<i64>().ok()?,
        d.next()?.parse::<i64>().ok()?,
        d.next()?.parse::<i64>().ok()?,
    );
    let (clock, fraction) = time.split_once('.').unwrap_or((time, "0"));
    let mut t = clock.split(':');
    let (hour, minute, second) = (
        t.next()?.parse::<i64>().ok()?,
        t.next()?.parse::<i64>().ok()?,
        t.next()?.parse::<i64>().ok()?,
    );
    if d.next().is_some() || t.next().is_some() || !(1..=12).contains(&month) || !(1..=31).contains(&day)
        || hour > 23 || minute > 59 || second > 60 || fraction.is_empty()
        || !fraction.bytes().all(|b| b.is_ascii_digit())
    {
        return None;
    }
    let millis: i64 = format!("{:0<3}", &fraction[..fraction.len().min(3)]).parse().ok()?;
    // Days from civil (Howard Hinnant's algorithm).
    let y = if month <= 2 { year - 1 } else { year };
    let era = y.div_euclid(400);
    let yoe = y - era * 400;
    let doy = (153 * (if month > 2 { month - 3 } else { month + 9 }) + 2) / 5 + day - 1;
    let doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    let days = era * 146097 + doe - 719468;
    Some(((days * 24 + hour) * 60 + minute) * 60_000 + second * 1000 + millis)
}
fn now_ms() -> i64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_millis() as i64)
        .unwrap_or(0)
}
#[derive(Deserialize, Serialize)]
pub(crate) struct SessionUser {
    id: String,
    username: String,
}
#[derive(Serialize)]
pub(crate) struct LoginReply {
    user: SessionUser,
    expires_at: String,
}
impl LoginReply {
    pub(crate) fn signed_in(self) -> ProviderPoll {
        ProviderPoll::SignedIn {
            user: self.user,
            expires_at: self.expires_at,
        }
    }
}
#[derive(Serialize)]
pub(crate) struct AuthStatus {
    setup_required: bool,
    user: Option<AccountIdentity>,
    // This app owns the backend on this Mac: no login screen, no lock screen.
    local: bool,
}

impl ApiState {
    // Only fixed Rust-owned paths may call this: never return raw auth bodies to IPC.
    pub(crate) async fn auth_http(
        &self,
        method: reqwest::Method,
        path: &str,
        token: Option<&str>,
        body: Option<Value>,
    ) -> Result<reqwest::Response, String> {
        self.auth_http_at(&self.backend_url(), method, path, token, body).await
    }
    /// Like `auth_http`, for a server fixed by the caller: a credential that
    /// belongs to one server must not follow a connection switch to another.
    pub(crate) async fn auth_http_at(
        &self,
        base: &str,
        method: reqwest::Method,
        path: &str,
        token: Option<&str>,
        body: Option<Value>,
    ) -> Result<reqwest::Response, String> {
        #[cfg(test)]
        if let Some(mock) = &self.auth_http_mock {
            return mock.respond(method, path, token, body);
        }
        if !crate::own_services::reachable(base) {
            return Err("Backend kimlik doğrulama bağlantısı kurulamadı".into());
        }
        let mut request = self.request_client.request(
            method,
            format!("{}{path}", base.trim_end_matches('/')),
        );
        if let Some(token) = token {
            request = request.bearer_auth(token);
        }
        if let Some(body) = body {
            request = request.json(&body);
        }
        request
            .send()
            .await
            .map_err(|_| "Backend kimlik doğrulama bağlantısı kurulamadı".into())
    }
    pub(crate) async fn auth_json(
        &self,
        method: reqwest::Method,
        path: &str,
        token: Option<&str>,
        body: Option<Value>,
    ) -> Result<Value, String> {
        let mut sent = token.map(str::to_owned);
        let mut renewed = false;
        let response = loop {
            let response = self
                .auth_http(method.clone(), path, sent.as_deref(), body.clone())
                .await?;
            if response.status() == reqwest::StatusCode::UNAUTHORIZED && sent.is_some() {
                // The session token may only have run out: swap it once and
                // repeat. A failed swap call is an error, not a sign-out.
                if !renewed && self.renew_session(sent.as_deref()).await? {
                    renewed = true;
                    let next = self.auth.token(&self.backend_url()).await?;
                    if next.is_some() && next != sent {
                        sent = next;
                        continue;
                    }
                }
                self.auth.unauthorized(&self.backend_url(), sent.as_deref(), true).await?;
            }
            break response;
        };
        let status = response.status();
        if !status.is_success() {
            // Server/proxy errors may echo input: expose only a fixed message and status.
            return Err(format!(
                "Kimlik doğrulama işlemi başarısız (HTTP {})",
                status.as_u16()
            ));
        }
        response
            .json()
            .await
            .map_err(|_| "Backend kimlik doğrulama yanıtı geçersiz".into())
    }
    async fn ensure_gateway_credential(&self, session: &str) -> Result<bool, String> {
        if self.backend_url().trim_end_matches('/') != DEFAULT_BACKEND_URL {
            return Ok(false);
        }
        if let Some(token) = self
            .auth
            .stored(GATEWAY_BACKEND_SERVICE, DEFAULT_BACKEND_URL)
            .await?
        {
            let response = self
                .auth_http(reqwest::Method::GET, "/auth/me", Some(&token), None)
                .await?;
            if response.status().is_success() {
                return Ok(false);
            }
            if response.status() != reqwest::StatusCode::UNAUTHORIZED {
                return Err("Gateway kimlik bilgisi doğrulanamadı".into());
            }
        }
        let enrollment = self
            .auth_json(
                reqwest::Method::POST,
                "/devices/enrollments",
                Some(session),
                None,
            )
            .await?;
        let code = enrollment
            .get("code")
            .and_then(Value::as_str)
            .ok_or("Gateway eşleştirme kodu alınamadı")?;
        let device = self
            .auth_json(
                reqwest::Method::POST,
                "/devices/enroll",
                None,
                Some(json!({"code": code, "name": GATEWAY_DEVICE_NAME, "platform": "other"})),
            )
            .await?;
        let token = device
            .get("token")
            .and_then(Value::as_str)
            .filter(|s| !s.is_empty())
            .ok_or("Gateway kimlik bilgisi alınamadı")?;
        let id = device
            .get("device")
            .and_then(|d| d.get("id"))
            .and_then(Value::as_str)
            .filter(|id| id.len() == 16 && id.bytes().all(|b| b.is_ascii_hexdigit()))
            .ok_or("Gateway cihaz kimliği geçersiz")?;
        if let Err(error) = self
            .auth
            .persist(
                GATEWAY_BACKEND_SERVICE,
                DEFAULT_BACKEND_URL,
                Some(token.to_owned()),
            )
            .await
        {
            let _ = self
                .auth_http(
                    reqwest::Method::DELETE,
                    &format!("/devices/{id}"),
                    Some(session),
                    None,
                )
                .await;
            return Err(error);
        }
        Ok(true)
    }
    async fn login_inner(
        &self,
        username: String,
        password: String,
        setup: bool,
    ) -> Result<(LoginReply, bool), String> {
        let _operation = self.auth_lock().await?;
        let path = if setup { "/auth/setup" } else { "/auth/login" };
        let reply = self
            .auth_json(
                reqwest::Method::POST,
                path,
                None,
                Some(
                    json!({"username": username, "password": password, "label": SESSION_LABEL}),
                ),
            )
            .await?;
        self.adopt_session(reply).await
    }
    // Caller holds the operation lock.
    async fn adopt_session(&self, reply: Value) -> Result<(LoginReply, bool), String> {
        let reply: SessionReply = serde_json::from_value(reply)
            .map_err(|_| "Backend oturum yanıtı geçersiz".to_owned())?;
        if reply.token.is_empty() {
            return Err("Backend oturum yanıtı geçersiz".into());
        }
        if let Err(error) = self
            .auth
            .save_with_refresh(&self.backend_url(), reply.token.clone(), reply.refresh_credential())
            .await
        {
            let _ = self
                .auth_http(
                    reqwest::Method::POST,
                    "/auth/logout",
                    Some(&reply.token),
                    None,
                )
                .await;
            return Err(error);
        }
        let changed = self.ensure_gateway_credential(&reply.token).await?;
        Ok((
            LoginReply {
                user: reply.user,
                expires_at: reply.expires_at,
            },
            changed,
        ))
    }
}

// GitHub's device flow runs on the backend; Google's browser flow runs in
// google_auth.rs and only shares cancel and unlink with these commands.
fn device_flow_path(provider: &str, rest: &str) -> Result<String, String> {
    if provider != "github" {
        return Err("Bu giriş yöntemi henüz desteklenmiyor".into());
    }
    provider_path(provider, rest)
}

fn provider_path(provider: &str, rest: &str) -> Result<String, String> {
    match provider {
        "github" => Ok(format!("/auth/providers/github/{rest}")),
        "google" => Ok(format!("/auth/providers/google/{rest}")),
        _ => Err("Bu giriş yöntemi henüz desteklenmiyor".into()),
    }
}

impl ApiState {
    pub(crate) async fn session_token(&self) -> Result<String, String> {
        self.fresh_session_token(&self.backend_url())
            .await?
            .ok_or_else(|| "Oturum bulunamadı".to_owned())
    }
    // A session the user abandoned is closed on the backend, never stored.
    pub(crate) async fn revoke_reply_session(&self, session: &Value) {
        if let Some(token) = session.get("token").and_then(Value::as_str) {
            let _ = self
                .auth_http(reqwest::Method::POST, "/auth/logout", Some(token), None)
                .await;
        }
    }
    // Cancel can also land while the session is being stored; undo it then.
    pub(crate) async fn adopt_unless_cancelled(
        &self,
        flow_id: &str,
        reply: Value,
    ) -> Result<(LoginReply, bool), String> {
        if self.auth.take_cancelled(flow_id) {
            self.revoke_reply_session(&reply).await;
            return Err("Giriş iptal edildi".into());
        }
        let adopted = self.adopt_session(reply.clone()).await;
        if self.auth.take_cancelled(flow_id) {
            let _ = self.auth.clear(&self.backend_url()).await;
            self.revoke_reply_session(&reply).await;
            return Err("Giriş iptal edildi".into());
        }
        adopted
    }
    async fn provider_cancel_inner(&self, provider: &str, flow_id: &str) -> Result<(), String> {
        self.auth.cancel_flow(flow_id);
        if provider == "google" {
            // Rust owns the whole Google flow; the backend holds no state.
            return Ok(());
        }
        let response = self
            .auth_http(
                reqwest::Method::POST,
                &provider_path(provider, "cancel")?,
                None,
                Some(json!({ "flow_id": flow_id })),
            )
            .await?;
        if !response.status().is_success() {
            return Err("Giriş iptali backend'e iletilemedi".into());
        }
        Ok(())
    }
    async fn provider_start_inner(
        &self,
        provider: &str,
        intent: &str,
    ) -> Result<ProviderFlow, String> {
        let reply = match intent {
            "login" | "setup" => {
                self.auth_json(
                    reqwest::Method::POST,
                    &device_flow_path(provider, "start")?,
                    None,
                    Some(json!({ "intent": intent })),
                )
                .await?
            }
            "link" => {
                let _operation = self.auth_lock().await?;
                let token = self.session_token().await?;
                self.auth_json(
                    reqwest::Method::POST,
                    &device_flow_path(provider, "link/start")?,
                    Some(&token),
                    None,
                )
                .await?
            }
            _ => return Err("Geçersiz giriş isteği".into()),
        };
        let flow: ProviderFlow = serde_json::from_value(reply)
            .map_err(|_| "Backend giriş yanıtı geçersiz".to_owned())?;
        // The UI opens this in the system browser: only the provider's own page.
        if !flow.verification_uri.starts_with("https://github.com/") {
            return Err("Backend giriş yanıtı geçersiz".into());
        }
        Ok(flow)
    }
    async fn provider_poll_inner(
        &self,
        provider: &str,
        flow_id: &str,
        link: bool,
    ) -> Result<(ProviderPoll, bool), String> {
        let _operation = self.auth_lock().await?;
        let reply = if link {
            let token = self.session_token().await?;
            self.auth_json(
                reqwest::Method::POST,
                &device_flow_path(provider, "link/poll")?,
                Some(&token),
                Some(json!({ "flow_id": flow_id })),
            )
            .await?
        } else {
            self.auth_json(
                reqwest::Method::POST,
                &device_flow_path(provider, "poll")?,
                None,
                Some(json!({ "flow_id": flow_id, "label": SESSION_LABEL })),
            )
            .await?
        };
        let status = reply.get("status").and_then(Value::as_str).unwrap_or("");
        let poll = match status {
            "pending" => ProviderPoll::Pending,
            "expired" => ProviderPoll::Expired,
            "denied" => ProviderPoll::Denied,
            "not_linked" => ProviderPoll::NotLinked,
            "linked" if link => ProviderPoll::Linked,
            "linked_elsewhere" if link => ProviderPoll::LinkedElsewhere,
            "verified" if !link => ProviderPoll::Verified {
                suggested_username: reply
                    .get("suggested_username")
                    .and_then(Value::as_str)
                    .unwrap_or_default()
                    .to_owned(),
            },
            "signed_in" if !link => {
                let session = reply.get("session").cloned().unwrap_or(Value::Null);
                let Ok((reply, changed)) = self.adopt_unless_cancelled(flow_id, session).await
                else {
                    return Ok((ProviderPoll::Error, false));
                };
                return Ok((
                    ProviderPoll::SignedIn {
                        user: reply.user,
                        expires_at: reply.expires_at,
                    },
                    changed,
                ));
            }
            _ => ProviderPoll::Error,
        };
        Ok((poll, false))
    }
    async fn provider_setup_inner(
        &self,
        provider: &str,
        flow_id: &str,
        username: &str,
    ) -> Result<(LoginReply, bool), String> {
        let _operation = self.auth_lock().await?;
        let reply = self
            .auth_json(
                reqwest::Method::POST,
                &device_flow_path(provider, "setup")?,
                None,
                Some(json!({ "flow_id": flow_id, "username": username, "label": SESSION_LABEL })),
            )
            .await?;
        self.adopt_unless_cancelled(flow_id, reply).await
    }
}

pub(crate) async fn refresh_gateway(app: &tauri::AppHandle, changed: bool) {
    if changed {
        use tauri::Manager;
        app.state::<crate::services::ServiceManager>()
            .gateway_credential_changed(app, app.state::<ApiState>().gateway_url())
            .await;
    }
}

#[tauri::command]
pub(crate) async fn auth_setup(
    app: tauri::AppHandle,
    state: State<'_, ApiState>,
    username: String,
    password: String,
) -> Result<LoginReply, String> {
    async move {
        let (reply, changed) = state.login_inner(username, password, true).await?;
        refresh_gateway(&app, changed).await;
        Ok(reply)
    }
    .await
}
#[tauri::command]
pub(crate) async fn auth_login(
    app: tauri::AppHandle,
    state: State<'_, ApiState>,
    username: String,
    password: String,
) -> Result<LoginReply, String> {
    async move {
        let (reply, changed) = state.login_inner(username, password, false).await?;
        refresh_gateway(&app, changed).await;
        Ok(reply)
    }
    .await
}
impl ApiState {
    /// POST /auth/logout for the stored session of `backend` (the current
    /// connection). A session token that has expired is swapped first, or the
    /// server would answer 401 and leave the session, and the refresh token
    /// with it, alive for another 30 days. None: nothing is stored.
    pub(crate) async fn sign_out_on_server(
        &self,
        backend: &str,
    ) -> Option<Result<reqwest::Response, String>> {
        let token = match self.auth.token(backend).await {
            Ok(Some(token)) => token,
            Ok(None) => return None,
            Err(error) => return Some(Err(error)),
        };
        let logout = |token: String| async move {
            self.auth_http_at(backend, reqwest::Method::POST, "/auth/logout", Some(&token), None)
                .await
        };
        let first = match logout(token.clone()).await {
            Ok(response) => response,
            Err(error) => return Some(Err(error)),
        };
        if first.status() != reqwest::StatusCode::UNAUTHORIZED {
            return Some(Ok(first));
        }
        // A refused refresh token means the session is already closed on the
        // server; a failed call means it may still be open, and says so.
        match self.renew_session(Some(&token)).await {
            Ok(true) => {}
            Ok(false) => return Some(Ok(first)),
            Err(error) => return Some(Err(error)),
        }
        match self.auth.token(backend).await {
            Ok(Some(next)) if next != token => Some(logout(next).await),
            _ => Some(Ok(first)),
        }
    }
    /// Signs out of a server this app is leaving, from the Keychain alone (the
    /// cache already belongs to the next server). An expired session token is
    /// swapped with the refresh token first, so the server really closes the
    /// session. Best effort: an unreachable server cannot be helped here.
    pub(crate) async fn sign_out_stored(&self, backend: &str) {
        if !crate::own_services::reachable(backend) {
            return;
        }
        let Ok(Some(token)) = self.auth.stored_session(backend).await else {
            return;
        };
        let logout = |token: String| async move {
            self.request_client
                .post(format!("{}/auth/logout", backend.trim_end_matches('/')))
                .bearer_auth(token)
                .timeout(Duration::from_secs(8))
                .send()
                .await
        };
        let Ok(first) = logout(token).await else {
            return;
        };
        if first.status() != reqwest::StatusCode::UNAUTHORIZED {
            return;
        }
        let Some(credential) = self.auth.stored_refresh(backend).await else {
            return;
        };
        let Ok(response) = self
            .request_client
            .post(format!("{}/auth/refresh", backend.trim_end_matches('/')))
            .json(&json!({ "refresh_token": credential.refresh_token }))
            .timeout(Duration::from_secs(8))
            .send()
            .await
        else {
            return;
        };
        if !response.status().is_success() {
            return;
        }
        if let Ok(reply) = response.json::<SessionReply>().await {
            let _ = logout(reply.token).await;
        }
    }
    /// Swaps the stored refresh token for a new session. `sent` is the session
    /// token the caller used: if the cached one differs, another call already
    /// swapped it. Ok(false) means there is nothing to renew with, or the
    /// server refused the refresh token: the session is over. A network or
    /// server failure is an Err and leaves everything as it was.
    pub(crate) async fn renew_session(&self, sent: Option<&str>) -> Result<bool, String> {
        self.renew_session_at(&self.backend_url(), sent).await
    }
    /// `renew_session` for any saved server, not only this Mac's backend.
    pub(crate) async fn renew_session_at(&self, backend: &str, sent: Option<&str>) -> Result<bool, String> {
        let _gate = self.auth.refresh_gate.lock().await;
        let Some(current) = self.auth.token(backend).await? else {
            return Ok(false);
        };
        if Some(current.as_str()) != sent {
            return Ok(true);
        }
        let Some(credential) = self.auth.refresh_credential(backend).await else {
            return Ok(false);
        };
        let response = self
            .auth_http_at(
                backend,
                reqwest::Method::POST,
                "/auth/refresh",
                None,
                Some(json!({ "refresh_token": credential.refresh_token })),
            )
            .await?;
        if response.status() == reqwest::StatusCode::UNAUTHORIZED {
            return Ok(false);
        }
        if !response.status().is_success() {
            return Err(format!("Oturum yenilenemedi (HTTP {})", response.status().as_u16()));
        }
        let reply: SessionReply = response
            .json()
            .await
            .map_err(|_| "Oturum yenileme yanıtı geçersiz".to_owned())?;
        let Some(next) = reply.refresh_credential().filter(|_| !reply.token.is_empty()) else {
            return Err("Oturum yenileme yanıtı geçersiz".into());
        };
        // A sign-out or a new sign-in while the call was out wins: the pair
        // just issued is not stored, and its session is closed again.
        if !self
            .auth
            .save_if_current(backend, &current, reply.token.clone(), next)
            .await?
        {
            let _ = self
                .auth_http_at(backend, reqwest::Method::POST, "/auth/logout", Some(&reply.token), None)
                .await;
        }
        Ok(true)
    }
    /// The session token for `backend`, swapped first when it is about to
    /// run out. A failed swap is not an error here: the old token may still
    /// work, and a real 401 comes back through `observe_response`.
    pub(crate) async fn fresh_session_token(&self, backend: &str) -> Result<Option<String>, String> {
        let token = self.auth.token(backend).await?;
        if let Some(credential) = self.auth.refresh_credential(backend).await {
            if credential.access_expires_at - now_ms() < RENEW_BEFORE_MS {
                let _ = self.renew_session_at(backend, token.as_deref()).await;
                return self.auth.token(backend).await;
            }
        }
        Ok(token)
    }
    fn backend_is_local(&self) -> bool {
        self.backend_url().trim_end_matches('/') == DEFAULT_BACKEND_URL
    }
    async fn me(&self, token: &str) -> Result<Option<AccountIdentity>, String> {
        let response = self
            .auth_http(reqwest::Method::GET, "/auth/me", Some(token), None)
            .await?;
        if response.status() == reqwest::StatusCode::UNAUTHORIZED {
            return Ok(None);
        }
        if !response.status().is_success() {
            return Err("Backend oturumu doğrulanamadı".into());
        }
        response
            .json::<AccountIdentity>()
            .await
            .map(Some)
            .map_err(|_| "Backend hesap yanıtı geçersiz".into())
    }
    // Caller holds the operation lock.
    async fn local_sign_in(&self) -> Result<(String, bool), String> {
        let key = self
            .auth
            .local_owner_key()
            .ok_or("Bu bilgisayarın Amadeus anahtarı okunamadı")?;
        let reply = self
            .auth_json(
                reqwest::Method::POST,
                "/auth/local/session",
                None,
                Some(json!({ "key": key, "label": SESSION_LABEL })),
            )
            .await?;
        let token = reply
            .get("token")
            .and_then(Value::as_str)
            .map(str::to_owned)
            .unwrap_or_default();
        let (_, changed) = self.adopt_session(reply).await?;
        Ok((token, changed))
    }
    async fn status_inner(&self) -> Result<(AuthStatus, bool), String> {
        let _operation = self.auth_lock().await?;
        let local = self.backend_is_local();
        let mut changed = false;
        let mut user = None;
        if let Some(mut token) = self.fresh_session_token(&self.backend_url()).await? {
            user = self.me(&token).await?;
            if user.is_none() && self.renew_session(Some(&token)).await? {
                if let Some(renewed) = self.auth.token(&self.backend_url()).await? {
                    token = renewed;
                    user = self.me(&token).await?;
                }
            }
            if user.is_none() {
                if local {
                    // Silent renewal below; no "session expired" for the UI.
                    self.auth.clear(&self.backend_url()).await?;
                } else {
                    self.auth.unauthorized(&self.backend_url(), Some(&token), true).await?;
                }
            } else {
                changed = self.ensure_gateway_credential(&token).await?;
            }
        }
        if user.is_none() && local {
            let (token, signed_in_changed) = self.local_sign_in().await?;
            changed |= signed_in_changed;
            user = self.me(&token).await?;
            if user.is_none() {
                return Err("Yerel oturum açılamadı".into());
            }
        }
        let setup_required = if user.is_some() {
            false
        } else {
            self.auth_json(reqwest::Method::GET, "/auth/status", None, None)
                .await?
                .get("setup_required")
                .and_then(Value::as_bool)
                .ok_or("Backend hesap durumu geçersiz")?
        };
        Ok((
            AuthStatus {
                setup_required,
                user,
                local,
            },
            changed,
        ))
    }
}

#[tauri::command]
pub(crate) async fn auth_status(
    app: tauri::AppHandle,
    state: State<'_, ApiState>,
) -> Result<AuthStatus, String> {
    let (status, changed) = state.status_inner().await?;
    refresh_gateway(&app, changed).await;
    Ok(status)
}
#[tauri::command]
pub(crate) async fn auth_rename(
    state: State<'_, ApiState>,
    username: String,
) -> Result<AccountView, String> {
    async move {
        // Same lock as a server switch: the token and the address it goes to
        // must belong to the same server.
        let _operation = state.auth_lock().await?;
        let token = state.session_token().await?;
        let reply = state
            .auth_json(
                reqwest::Method::POST,
                "/auth/username",
                Some(&token),
                Some(json!({ "username": username })),
            )
            .await?;
        serde_json::from_value(reply).map_err(|_| "Backend hesap yanıtı geçersiz".into())
    }
    .await
}
#[tauri::command]
pub(crate) async fn auth_provider_start(
    state: State<'_, ApiState>,
    provider: String,
    intent: String,
) -> Result<ProviderFlow, String> {
    async move {
        state.provider_start_inner(&provider, &intent).await
    }
    .await
}
#[tauri::command]
pub(crate) async fn auth_provider_poll(
    app: tauri::AppHandle,
    state: State<'_, ApiState>,
    provider: String,
    flow_id: String,
    link: bool,
) -> Result<ProviderPoll, String> {
    async move {
        let (poll, changed) = state.provider_poll_inner(&provider, &flow_id, link).await?;
        refresh_gateway(&app, changed).await;
        Ok(poll)
    }
    .await
}
#[tauri::command]
pub(crate) async fn auth_provider_cancel(
    state: State<'_, ApiState>,
    provider: String,
    flow_id: String,
) -> Result<(), String> {
    state.provider_cancel_inner(&provider, &flow_id).await
}
#[tauri::command]
pub(crate) async fn auth_provider_setup(
    app: tauri::AppHandle,
    state: State<'_, ApiState>,
    provider: String,
    flow_id: String,
    username: String,
) -> Result<LoginReply, String> {
    async move {
        let (reply, changed) = state
            .provider_setup_inner(&provider, &flow_id, &username)
            .await?;
        refresh_gateway(&app, changed).await;
        Ok(reply)
    }
    .await
}
#[tauri::command]
pub(crate) async fn auth_account(state: State<'_, ApiState>) -> Result<AccountView, String> {
    async move {
        // Same lock as a server switch: the token and the address it goes to
        // must belong to the same server.
        let _operation = state.auth_lock().await?;
        let token = state.session_token().await?;
        let reply = state
            .auth_json(reqwest::Method::GET, "/auth/account", Some(&token), None)
            .await?;
        serde_json::from_value(reply).map_err(|_| "Backend hesap yanıtı geçersiz".into())
    }
    .await
}
#[tauri::command]
pub(crate) async fn auth_provider_unlink(
    state: State<'_, ApiState>,
    provider: String,
) -> Result<AccountView, String> {
    async move {
        // Same lock as a server switch: the token and the address it goes to
        // must belong to the same server.
        let _operation = state.auth_lock().await?;
        let token = state.session_token().await?;
        let reply = state
            .auth_json(
                reqwest::Method::DELETE,
                &provider_path(&provider, "link")?,
                Some(&token),
                None,
            )
            .await?;
        serde_json::from_value(reply).map_err(|_| "Backend hesap yanıtı geçersiz".into())
    }
    .await
}
#[tauri::command]
pub(crate) async fn auth_set_password(
    state: State<'_, ApiState>,
    password: String,
    current_password: Option<String>,
) -> Result<(), String> {
    async move {
        // Same lock as a server switch: the token and the address it goes to
        // must belong to the same server.
        let _operation = state.auth_lock().await?;
        let token = state.session_token().await?;
        let response = state
            .auth_http(
                reqwest::Method::POST,
                "/auth/password",
                Some(&token),
                Some(json!({ "password": password, "current_password": current_password })),
            )
            .await?;
        if response.status().is_success() {
            return Ok(());
        }
        // A wrong current password is a 401 here, not an expired session.
        Err(format!(
            "Kimlik doğrulama işlemi başarısız (HTTP {})",
            response.status().as_u16()
        ))
    }
    .await
}
#[tauri::command]
pub(crate) async fn auth_logout(state: State<'_, ApiState>) -> Result<(), String> {
    async move {
        let _operation = state.auth_lock().await?;
        let signed_out = state.sign_out_on_server(&state.backend_url()).await;
        let result = if let Some(outcome) = signed_out {
            match outcome
            {
                Ok(response)
                    if response.status().is_success()
                        || response.status() == reqwest::StatusCode::UNAUTHORIZED =>
                {
                    Ok(())
                }
                Ok(_) => Err("Backend oturumu kapatılamadı; yerel oturum silindi".into()),
                Err(_) => Err("Backend'e ulaşılamadı; yerel oturum silindi".into()),
            }
        } else {
            Ok(())
        };
        state.auth.clear(&state.backend_url()).await?;
        result
    }
    .await
}

#[cfg(test)]
pub(crate) mod tests {
    use super::*;
    use std::{
        collections::HashMap,
        sync::{
            atomic::{AtomicBool, Ordering},
            Mutex as SyncMutex,
        },
    };

    pub(crate) struct MockAuthHttp {
        expected: SyncMutex<
            std::collections::VecDeque<(
                &'static str,
                &'static str,
                Option<&'static str>,
                u16,
                Value,
            )>,
        >,
        bodies: SyncMutex<Vec<Option<Value>>>,
    }
    impl MockAuthHttp {
        fn new(
            expected: Vec<(&'static str, &'static str, Option<&'static str>, u16, Value)>,
        ) -> Self {
            Self {
                expected: SyncMutex::new(expected.into()),
                bodies: SyncMutex::new(Vec::new()),
            }
        }
        pub(crate) fn respond(
            &self,
            method: reqwest::Method,
            path: &str,
            token: Option<&str>,
            body: Option<Value>,
        ) -> Result<reqwest::Response, String> {
            let (expected_method, expected_path, expected_token, status, reply) = self
                .expected
                .lock()
                .unwrap()
                .pop_front()
                .expect("unexpected auth HTTP call");
            assert_eq!(method.as_str(), expected_method);
            assert_eq!(path, expected_path);
            assert!(
                token == expected_token,
                "wrong credential used for auth HTTP call"
            );
            self.bodies.lock().unwrap().push(body);
            Ok(tauri::http::Response::builder()
                .status(status)
                .body(serde_json::to_string(&reply).unwrap())
                .unwrap()
                .into())
        }
        fn assert_finished(&self) {
            assert!(self.expected.lock().unwrap().is_empty());
        }
        pub(crate) fn new_for_tests(
            expected: Vec<(&'static str, &'static str, Option<&'static str>, u16, Value)>,
        ) -> Self {
            Self::new(expected)
        }
        pub(crate) fn assert_finished_for_tests(&self) {
            self.assert_finished();
        }
    }

    #[derive(Default)]
    pub(crate) struct MemoryStore {
        secrets: SyncMutex<HashMap<(String, String), String>>,
        fail: AtomicBool,
        fail_gateway_write: AtomicBool,
    }
    impl CredentialStore for MemoryStore {
        fn read(&self, service: &str, account: &str) -> Result<Option<String>, String> {
            if self.fail.load(Ordering::SeqCst) {
                return Err("storage unavailable".into());
            }
            Ok(self
                .secrets
                .lock()
                .unwrap()
                .get(&(service.into(), account.into()))
                .cloned())
        }
        fn write(&self, service: &str, account: &str, token: &str) -> Result<(), String> {
            if service == GATEWAY_BACKEND_SERVICE && self.fail_gateway_write.load(Ordering::SeqCst)
            {
                return Err("storage unavailable".into());
            }
            if self.fail.load(Ordering::SeqCst) {
                return Err("storage unavailable".into());
            }
            self.secrets
                .lock()
                .unwrap()
                .insert((service.into(), account.into()), token.into());
            Ok(())
        }
        fn delete(&self, service: &str, account: &str) -> Result<(), String> {
            if self.fail.load(Ordering::SeqCst) {
                return Err("storage unavailable".into());
            }
            self.secrets
                .lock()
                .unwrap()
                .remove(&(service.into(), account.into()));
            Ok(())
        }
    }
    pub(crate) fn memory_auth(token: Option<&str>) -> AuthState {
        memory_auth_for(DEFAULT_BACKEND_URL, token)
    }
    pub(crate) fn memory_auth_for(backend: &str, token: Option<&str>) -> AuthState {
        let store = Arc::new(MemoryStore::default());
        if let Some(token) = token {
            store.write(SESSION_SERVICE, backend, token).unwrap();
        }
        AuthState::with_store(store)
    }
    fn run(operation: impl std::future::Future<Output = ()>) {
        tokio::runtime::Builder::new_current_thread()
            .enable_all()
            .build()
            .unwrap()
            .block_on(operation);
    }
    #[test]
    fn session_survives_restart_is_scoped_to_backend_and_logout_deletes_it() {
        run(async {
            let store = Arc::new(MemoryStore::default());
            let auth = AuthState::with_store(store.clone());
            auth.save(DEFAULT_BACKEND_URL, "fixture-session".into())
                .await
                .unwrap();
            let restarted = AuthState::with_store(store.clone());
            assert!(restarted
                .token(DEFAULT_BACKEND_URL)
                .await
                .unwrap()
                .is_some());
            let other = AuthState::with_store(store.clone());
            assert!(other
                .token("https://backend.example")
                .await
                .unwrap()
                .is_none());
            restarted.clear(DEFAULT_BACKEND_URL).await.unwrap();
            assert!(store
                .read(SESSION_SERVICE, DEFAULT_BACKEND_URL)
                .unwrap()
                .is_none());
            assert!(restarted
                .token(DEFAULT_BACKEND_URL)
                .await
                .unwrap()
                .is_none());
        });
    }
    #[test]
    fn late_unauthorized_does_not_erase_new_login_but_current_unauthorized_does() {
        run(async {
            let auth = memory_auth(Some("old-fixture"));
            auth.token(DEFAULT_BACKEND_URL).await.unwrap();
            auth.save(DEFAULT_BACKEND_URL, "new-fixture".into())
                .await
                .unwrap();
            assert!(!auth
                .unauthorized(DEFAULT_BACKEND_URL, Some("old-fixture"), true)
                .await
                .unwrap());
            assert!(auth.token(DEFAULT_BACKEND_URL).await.unwrap().is_some());
            assert!(auth
                .unauthorized(DEFAULT_BACKEND_URL, Some("new-fixture"), true)
                .await
                .unwrap());
            assert!(auth.token(DEFAULT_BACKEND_URL).await.unwrap().is_none());
            assert!(auth
                .stored(SESSION_SERVICE, DEFAULT_BACKEND_URL)
                .await
                .unwrap()
                .is_none());
        });
    }
    #[test]
    fn keychain_failure_is_an_error_and_expired_session_stays_cleared_in_memory() {
        run(async {
            let store = Arc::new(MemoryStore::default());
            let auth = AuthState::with_store(store.clone());
            auth.save(DEFAULT_BACKEND_URL, "fixture-session".into())
                .await
                .unwrap();
            store.fail.store(true, Ordering::SeqCst);
            assert!(auth
                .save(DEFAULT_BACKEND_URL, "replacement-fixture".into())
                .await
                .is_err());
            assert!(auth
                .unauthorized(DEFAULT_BACKEND_URL, Some("fixture-session"), true)
                .await
                .is_err());
            assert!(auth.token(DEFAULT_BACKEND_URL).await.unwrap().is_none());
            assert!(AuthState::with_store(store)
                .token(DEFAULT_BACKEND_URL)
                .await
                .is_err());
        });
    }
    #[test]
    fn login_ipc_serialization_exposes_only_account_metadata() {
        let backend_reply = json!({"token":"secret-fixture", "user":{"id":"fixture-id", "username":"fixture-user"}, "expires_at":"2026-11-15T00:00:00Z"});
        let session: SessionReply = serde_json::from_value(backend_reply).unwrap();
        let ipc = serde_json::to_value(LoginReply {
            user: session.user,
            expires_at: session.expires_at,
        })
        .unwrap();
        assert_eq!(
            ipc,
            json!({"user":{"id":"fixture-id", "username":"fixture-user"},"expires_at":"2026-11-15T00:00:00Z"})
        );
        assert!(!ipc.to_string().contains(&session.token));
    }

    fn session_reply() -> Value {
        json!({"token":"session-fixture", "user":{"id":"fixture-id", "username":"fixture-user"}, "expires_at":"2026-11-15T00:00:00Z"})
    }
    fn enrollment_reply() -> Value {
        json!({"token":"device-fixture", "device":{"id":"0123456789abcdef"}})
    }
    fn test_api(
        store: Arc<MemoryStore>,
        expected: Vec<(&'static str, &'static str, Option<&'static str>, u16, Value)>,
    ) -> ApiState {
        let mut api = ApiState::new().unwrap();
        api.set_test_backend_url(DEFAULT_BACKEND_URL);
        api.auth = AuthState::with_store(store);
        api.auth_http_mock = Some(MockAuthHttp::new(expected));
        api
    }
    fn credential(refresh: &str, expires: i64) -> RefreshCredential {
        RefreshCredential { refresh_token: refresh.into(), access_expires_at: expires }
    }
    fn refreshed_reply() -> Value {
        json!({"token":"session-two", "refresh_token":"refresh-two", "user":{"id":"fixture-id", "username":"fixture-user"}, "expires_at":"2026-09-18T10:00:00.000Z", "refresh_expires_at":"2026-10-17T10:00:00.000Z"})
    }
    #[test]
    fn server_dates_become_unix_milliseconds() {
        assert_eq!(chrono_ms("1970-01-01T00:00:00Z"), Some(0));
        assert_eq!(chrono_ms("2026-09-17T10:00:00.000Z"), Some(1_789_639_200_000));
        assert_eq!(chrono_ms("2000-02-29T23:59:59.12Z"), Some(951_868_799_120));
        for bad in ["", "2026-09-17", "2026-09-17T10:00:00", "2026-13-17T10:00:00Z", "2026-09-17T25:00:00Z", "x-y-zT1:2:3Z", "2026-09-17T10:00:00.Z"] {
            assert_eq!(chrono_ms(bad), None, "{bad}");
        }
    }
    #[test]
    fn a_session_reply_keeps_its_refresh_token_and_survives_a_server_without_one() {
        let with: SessionReply = serde_json::from_value(refreshed_reply()).unwrap();
        assert_eq!(with.refresh_credential(), Some(credential("refresh-two", 1_789_725_600_000)));
        assert_eq!(refresh_credential_of(&refreshed_reply()), Some(credential("refresh-two", 1_789_725_600_000)));
        assert_eq!(refresh_credential_of(&session_reply()), None);
        assert_eq!(refresh_credential_of(&json!({"token":"x"})), None);
        let without: SessionReply = serde_json::from_value(session_reply()).unwrap();
        assert_eq!(without.refresh_credential(), None);
    }
    #[test]
    fn renewing_swaps_the_pair_and_survives_a_restart() {
        run(async {
            let store = Arc::new(MemoryStore::default());
            let api = test_api(
                store.clone(),
                vec![("POST", "/auth/refresh", None, 200, refreshed_reply())],
            );
            api.auth
                .save_with_refresh(DEFAULT_BACKEND_URL, "session-one".into(), Some(credential("refresh-one", 1)))
                .await
                .unwrap();
            assert_eq!(api.renew_session(Some("session-one")).await, Ok(true));
            assert_eq!(api.auth.token(DEFAULT_BACKEND_URL).await.unwrap().as_deref(), Some("session-two"));
            let sent = api.auth_http_mock.as_ref().unwrap().bodies.lock().unwrap().clone();
            assert_eq!(sent, vec![Some(json!({"refresh_token":"refresh-one"}))]);
            api.auth_http_mock.as_ref().unwrap().assert_finished();
            // A new process reads both entries back.
            let restarted = AuthState::with_store(store);
            assert_eq!(restarted.token(DEFAULT_BACKEND_URL).await.unwrap().as_deref(), Some("session-two"));
            assert_eq!(
                restarted.refresh_credential(DEFAULT_BACKEND_URL).await,
                Some(credential("refresh-two", 1_789_725_600_000))
            );
        });
    }
    #[test]
    fn a_caller_with_an_already_replaced_token_does_not_spend_the_refresh_token_again() {
        run(async {
            let api = test_api(Arc::new(MemoryStore::default()), vec![]);
            api.auth
                .save_with_refresh(DEFAULT_BACKEND_URL, "session-two".into(), Some(credential("refresh-two", 1)))
                .await
                .unwrap();
            // The 401 it saw was for the token that was just replaced.
            assert_eq!(api.renew_session(Some("session-one")).await, Ok(true));
            api.auth_http_mock.as_ref().unwrap().assert_finished();
        });
    }
    #[test]
    fn a_refused_refresh_ends_the_session_but_a_failed_call_does_not() {
        run(async {
            let api = test_api(
                Arc::new(MemoryStore::default()),
                vec![
                    ("POST", "/auth/refresh", None, 500, json!({})),
                    ("POST", "/auth/refresh", None, 401, json!({})),
                ],
            );
            api.auth
                .save_with_refresh(DEFAULT_BACKEND_URL, "session-one".into(), Some(credential("refresh-one", 1)))
                .await
                .unwrap();
            assert!(api.renew_session(Some("session-one")).await.is_err());
            assert!(api.auth.token(DEFAULT_BACKEND_URL).await.unwrap().is_some());
            assert!(api.auth.refresh_credential(DEFAULT_BACKEND_URL).await.is_some());
            assert_eq!(api.renew_session(Some("session-one")).await, Ok(false));
            // The caller then reports the 401: that clears both entries.
            api.auth.unauthorized(DEFAULT_BACKEND_URL, Some("session-one"), true).await.unwrap();
            assert!(api.auth.token(DEFAULT_BACKEND_URL).await.unwrap().is_none());
            assert!(api.auth.refresh_credential(DEFAULT_BACKEND_URL).await.is_none());
        });
    }
    #[test]
    fn an_account_call_with_an_expired_token_is_repeated_once_with_the_new_one() {
        run(async {
            let api = test_api(
                Arc::new(MemoryStore::default()),
                vec![
                    ("GET", "/auth/account", Some("session-one"), 401, json!({})),
                    ("POST", "/auth/refresh", None, 200, refreshed_reply()),
                    ("GET", "/auth/account", Some("session-two"), 200, json!({"id":"a"})),
                ],
            );
            api.auth
                .save_with_refresh(DEFAULT_BACKEND_URL, "session-one".into(), Some(credential("refresh-one", 1)))
                .await
                .unwrap();
            let reply = api
                .auth_json(reqwest::Method::GET, "/auth/account", Some("session-one"), None)
                .await
                .unwrap();
            assert_eq!(reply, json!({"id":"a"}));
            api.auth_http_mock.as_ref().unwrap().assert_finished();
            assert_eq!(api.auth.token(DEFAULT_BACKEND_URL).await.unwrap().as_deref(), Some("session-two"));
        });
    }
    #[test]
    fn a_failed_refresh_call_keeps_the_stored_session_and_a_refusal_ends_it() {
        run(async {
            let api = test_api(
                Arc::new(MemoryStore::default()),
                vec![
                    ("GET", "/auth/account", Some("session-one"), 401, json!({})),
                    ("POST", "/auth/refresh", None, 503, json!({})),
                    ("GET", "/auth/account", Some("session-one"), 401, json!({})),
                    ("POST", "/auth/refresh", None, 401, json!({})),
                ],
            );
            api.auth
                .save_with_refresh(DEFAULT_BACKEND_URL, "session-one".into(), Some(credential("refresh-one", 1)))
                .await
                .unwrap();
            let call = || api.auth_json(reqwest::Method::GET, "/auth/account", Some("session-one"), None);
            assert!(call().await.is_err());
            assert!(api.auth.token(DEFAULT_BACKEND_URL).await.unwrap().is_some());
            assert!(api.auth.refresh_credential(DEFAULT_BACKEND_URL).await.is_some());
            assert!(call().await.is_err());
            assert!(api.auth.token(DEFAULT_BACKEND_URL).await.unwrap().is_none());
            assert!(api.auth.refresh_credential(DEFAULT_BACKEND_URL).await.is_none());
        });
    }
    #[test]
    fn signing_out_with_an_expired_token_renews_first_so_the_server_closes_the_session() {
        run(async {
            let api = test_api(
                Arc::new(MemoryStore::default()),
                vec![
                    ("POST", "/auth/logout", Some("session-one"), 401, json!({})),
                    ("POST", "/auth/refresh", None, 200, refreshed_reply()),
                    ("POST", "/auth/logout", Some("session-two"), 204, json!(null)),
                ],
            );
            api.auth
                .save_with_refresh(DEFAULT_BACKEND_URL, "session-one".into(), Some(credential("refresh-one", 1)))
                .await
                .unwrap();
            let response = api.sign_out_on_server(DEFAULT_BACKEND_URL).await.unwrap().unwrap();
            assert_eq!(response.status().as_u16(), 204);
            api.auth_http_mock.as_ref().unwrap().assert_finished();
            // Nothing stored: nothing to sign out of.
            api.auth.clear(DEFAULT_BACKEND_URL).await.unwrap();
            assert!(api.sign_out_on_server(DEFAULT_BACKEND_URL).await.is_none());
        });
    }
    #[test]
    fn a_renewed_pair_is_stored_only_over_the_session_it_was_made_for() {
        run(async {
            let store = Arc::new(MemoryStore::default());
            let auth = AuthState::with_store(store.clone());
            auth.save_with_refresh(DEFAULT_BACKEND_URL, "session-one".into(), Some(credential("refresh-one", 1)))
                .await
                .unwrap();
            // A newer sign-in replaced it meanwhile: the renewed pair loses.
            auth.save_with_refresh(DEFAULT_BACKEND_URL, "session-new".into(), Some(credential("refresh-new", 1)))
                .await
                .unwrap();
            assert!(!auth
                .save_if_current(DEFAULT_BACKEND_URL, "session-one", "session-two".into(), credential("refresh-two", 2))
                .await
                .unwrap());
            assert_eq!(auth.token(DEFAULT_BACKEND_URL).await.unwrap().as_deref(), Some("session-new"));
            assert!(auth
                .save_if_current(DEFAULT_BACKEND_URL, "session-new", "session-two".into(), credential("refresh-two", 2))
                .await
                .unwrap());
            assert_eq!(auth.refresh_credential(DEFAULT_BACKEND_URL).await, Some(credential("refresh-two", 2)));
            // The cache moved to another server meanwhile: the Keychain entry is still updated.
            auth.save("https://other.example.test", "other-session".into()).await.unwrap();
            assert!(auth
                .save_if_current(DEFAULT_BACKEND_URL, "session-two", "session-three".into(), credential("refresh-three", 3))
                .await
                .unwrap());
            assert_eq!(
                AuthState::with_store(store.clone()).token(DEFAULT_BACKEND_URL).await.unwrap().as_deref(),
                Some("session-three")
            );
            assert_eq!(
                AuthState::with_store(store).refresh_credential(DEFAULT_BACKEND_URL).await,
                None, // not loaded yet: read through token() first
            );
        });
    }
    #[test]
    fn a_keychain_failure_after_a_renewal_keeps_the_new_pair_in_memory() {
        run(async {
            let store = Arc::new(MemoryStore::default());
            let auth = AuthState::with_store(store.clone());
            auth.save_with_refresh(DEFAULT_BACKEND_URL, "session-one".into(), Some(credential("refresh-one", 1)))
                .await
                .unwrap();
            store.fail.store(true, Ordering::SeqCst);
            assert!(auth
                .save_if_current(DEFAULT_BACKEND_URL, "session-one", "session-two".into(), credential("refresh-two", 2))
                .await
                .unwrap());
            assert_eq!(auth.token(DEFAULT_BACKEND_URL).await.unwrap().as_deref(), Some("session-two"));
            // The spent refresh token is not what the next call sends.
            assert_eq!(auth.refresh_credential(DEFAULT_BACKEND_URL).await, Some(credential("refresh-two", 2)));
            // Nothing of the spent pair is left once the Keychain works again.
            store.fail.store(false, Ordering::SeqCst);
            auth.clear(DEFAULT_BACKEND_URL).await.unwrap();
            assert!(store.read(REFRESH_SERVICE, DEFAULT_BACKEND_URL).unwrap().is_none());
        });
    }
    #[test]
    fn a_session_without_a_refresh_token_cannot_be_renewed() {
        run(async {
            let api = test_api(Arc::new(MemoryStore::default()), vec![]);
            api.auth.save(DEFAULT_BACKEND_URL, "session-one".into()).await.unwrap();
            assert_eq!(api.renew_session(Some("session-one")).await, Ok(false));
        });
    }
    #[test]
    fn a_session_close_to_its_end_is_swapped_before_the_request_and_others_are_not() {
        run(async {
            let api = test_api(
                Arc::new(MemoryStore::default()),
                vec![("POST", "/auth/refresh", None, 200, refreshed_reply())],
            );
            let soon = now_ms() + 60_000;
            api.auth
                .save_with_refresh(DEFAULT_BACKEND_URL, "session-one".into(), Some(credential("refresh-one", soon)))
                .await
                .unwrap();
            assert_eq!(api.fresh_session_token(DEFAULT_BACKEND_URL).await.unwrap().as_deref(), Some("session-two"));
            // The new pair expires in 2026-09 (past now), so use a far one.
            api.auth
                .save_with_refresh(DEFAULT_BACKEND_URL, "session-three".into(), Some(credential("refresh-three", now_ms() + 3_600_000)))
                .await
                .unwrap();
            assert_eq!(api.fresh_session_token(DEFAULT_BACKEND_URL).await.unwrap().as_deref(), Some("session-three"));
            api.auth_http_mock.as_ref().unwrap().assert_finished();
        });
    }
    #[test]
    fn signing_out_clears_the_refresh_token_too() {
        run(async {
            let store = Arc::new(MemoryStore::default());
            let auth = AuthState::with_store(store.clone());
            auth.save_with_refresh(DEFAULT_BACKEND_URL, "session-one".into(), Some(credential("refresh-one", 1)))
                .await
                .unwrap();
            assert!(store.read(REFRESH_SERVICE, DEFAULT_BACKEND_URL).unwrap().is_some());
            auth.clear(DEFAULT_BACKEND_URL).await.unwrap();
            assert!(store.read(REFRESH_SERVICE, DEFAULT_BACKEND_URL).unwrap().is_none());
            auth.save_with_refresh(DEFAULT_BACKEND_URL, "session-one".into(), Some(credential("refresh-one", 1)))
                .await
                .unwrap();
            auth.forget_session(DEFAULT_BACKEND_URL).await.unwrap();
            assert!(store.read(REFRESH_SERVICE, DEFAULT_BACKEND_URL).unwrap().is_none());
        });
    }
    #[test]
    fn setup_and_login_store_session_and_enroll_gateway_without_exposing_tokens() {
        run(async {
            for setup in [true, false] {
                let store = Arc::new(MemoryStore::default());
                let api = test_api(
                    store.clone(),
                    vec![
                        (
                            "POST",
                            if setup { "/auth/setup" } else { "/auth/login" },
                            None,
                            200,
                            session_reply(),
                        ),
                        (
                            "POST",
                            "/devices/enrollments",
                            Some("session-fixture"),
                            201,
                            json!({"code":"TESTCODE"}),
                        ),
                        ("POST", "/devices/enroll", None, 200, enrollment_reply()),
                    ],
                );
                let (reply, changed) = api
                    .login_inner("fixture-user".into(), "password-fixture".into(), setup)
                    .await
                    .unwrap();
                assert!(changed);
                assert!(store
                    .read(SESSION_SERVICE, DEFAULT_BACKEND_URL)
                    .unwrap()
                    .is_some());
                assert!(store
                    .read(GATEWAY_BACKEND_SERVICE, DEFAULT_BACKEND_URL)
                    .unwrap()
                    .is_some());
                let ipc = serde_json::to_string(&reply).unwrap();
                assert!(!ipc.contains("session-fixture") && !ipc.contains("device-fixture"));
                let mock = api.auth_http_mock.as_ref().unwrap();
                mock.assert_finished();
                let bodies = mock.bodies.lock().unwrap();
                assert!(bodies[2].as_ref().unwrap()["code"] == "TESTCODE");
                assert!(bodies[2].as_ref().unwrap()["name"] == GATEWAY_DEVICE_NAME);
            }
        });
    }
    #[test]
    fn valid_gateway_device_is_reused_and_revoked_device_is_replaced() {
        run(async {
            let store = Arc::new(MemoryStore::default());
            store
                .write(
                    GATEWAY_BACKEND_SERVICE,
                    DEFAULT_BACKEND_URL,
                    "old-device-fixture",
                )
                .unwrap();
            let api = test_api(
                store.clone(),
                vec![
                    (
                        "GET",
                        "/auth/me",
                        Some("old-device-fixture"),
                        200,
                        json!({"kind":"device"}),
                    ),
                    (
                        "GET",
                        "/auth/me",
                        Some("old-device-fixture"),
                        401,
                        json!({}),
                    ),
                    (
                        "POST",
                        "/devices/enrollments",
                        Some("session-fixture"),
                        201,
                        json!({"code":"TESTCODE"}),
                    ),
                    ("POST", "/devices/enroll", None, 200, enrollment_reply()),
                ],
            );
            assert!(!api
                .ensure_gateway_credential("session-fixture")
                .await
                .unwrap());
            assert!(api
                .ensure_gateway_credential("session-fixture")
                .await
                .unwrap());
            assert!(
                store
                    .read(GATEWAY_BACKEND_SERVICE, DEFAULT_BACKEND_URL)
                    .unwrap()
                    .as_deref()
                    == Some("device-fixture")
            );
            api.auth_http_mock.as_ref().unwrap().assert_finished();
        });
    }
    #[test]
    fn failed_login_never_persists_backend_error_body_or_changes_credentials() {
        run(async {
            let store = Arc::new(MemoryStore::default());
            let api = test_api(
                store.clone(),
                vec![(
                    "POST",
                    "/auth/login",
                    None,
                    401,
                    json!({"message":"secret-fixture"}),
                )],
            );
            let error = api
                .login_inner("fixture-user".into(), "password-fixture".into(), false)
                .await
                .err()
                .unwrap();
            assert!(!error.contains("secret-fixture"));
            assert!(store.secrets.lock().unwrap().is_empty());
            api.auth_http_mock.as_ref().unwrap().assert_finished();
        });
    }

    fn flow_reply(uri: &str) -> Value {
        json!({"flow_id":"flow-fixture","user_code":"ABCD-1234","verification_uri":uri,"expires_in":900,"interval":5})
    }
    #[test]
    fn provider_sign_in_stores_session_in_rust_and_reports_only_metadata() {
        run(async {
            let store = Arc::new(MemoryStore::default());
            let api = test_api(
                store.clone(),
                vec![
                    ("POST", "/auth/providers/github/start", None, 201, flow_reply("https://github.com/login/device")),
                    ("POST", "/auth/providers/github/poll", None, 200, json!({"status":"pending"})),
                    ("POST", "/auth/providers/github/poll", None, 200, json!({"status":"signed_in","session":session_reply()})),
                    ("POST", "/devices/enrollments", Some("session-fixture"), 201, json!({"code":"TESTCODE"})),
                    ("POST", "/devices/enroll", None, 200, enrollment_reply()),
                ],
            );
            let flow = api.provider_start_inner("github", "login").await.unwrap();
            assert_eq!(flow.flow_id, "flow-fixture");
            let (poll, _) = api.provider_poll_inner("github", "flow-fixture", false).await.unwrap();
            assert_eq!(serde_json::to_value(&poll).unwrap(), json!({"status":"pending"}));
            let (poll, changed) = api.provider_poll_inner("github", "flow-fixture", false).await.unwrap();
            assert!(changed);
            let ipc = serde_json::to_string(&poll).unwrap();
            assert!(ipc.contains("\"status\":\"signed_in\"") && ipc.contains("fixture-user"));
            assert!(!ipc.contains("session-fixture") && !ipc.contains("device-fixture"));
            assert_eq!(
                store.read(SESSION_SERVICE, DEFAULT_BACKEND_URL).unwrap().as_deref(),
                Some("session-fixture")
            );
            let mock = api.auth_http_mock.as_ref().unwrap();
            mock.assert_finished();
            assert_eq!(mock.bodies.lock().unwrap()[0].as_ref().unwrap()["intent"], "login");
        });
    }
    #[test]
    fn provider_link_uses_the_session_and_link_replies_never_sign_in() {
        run(async {
            let store = Arc::new(MemoryStore::default());
            store.write(SESSION_SERVICE, DEFAULT_BACKEND_URL, "session-fixture").unwrap();
            let api = test_api(
                store.clone(),
                vec![
                    ("POST", "/auth/providers/github/link/start", Some("session-fixture"), 201, flow_reply("https://github.com/login/device")),
                    ("POST", "/auth/providers/github/link/poll", Some("session-fixture"), 200, json!({"status":"linked_elsewhere"})),
                    // A link poll must not adopt a session even if one appears.
                    ("POST", "/auth/providers/github/link/poll", Some("session-fixture"), 200, json!({"status":"signed_in","session":session_reply()})),
                ],
            );
            api.provider_start_inner("github", "link").await.unwrap();
            let (poll, _) = api.provider_poll_inner("github", "flow-fixture", true).await.unwrap();
            assert_eq!(serde_json::to_value(&poll).unwrap(), json!({"status":"linked_elsewhere"}));
            let (poll, changed) = api.provider_poll_inner("github", "flow-fixture", true).await.unwrap();
            assert!(!changed);
            assert_eq!(serde_json::to_value(&poll).unwrap(), json!({"status":"error"}));
            api.auth_http_mock.as_ref().unwrap().assert_finished();
        });
    }
    #[test]
    fn cancelled_provider_flow_revokes_a_late_session_instead_of_storing_it() {
        run(async {
            let store = Arc::new(MemoryStore::default());
            let api = test_api(
                store.clone(),
                vec![
                    ("POST", "/auth/providers/github/poll", None, 200, json!({"status":"signed_in","session":session_reply()})),
                    ("POST", "/auth/logout", Some("session-fixture"), 204, json!(null)),
                ],
            );
            api.auth.cancel_flow("flow-fixture");
            let (poll, changed) = api.provider_poll_inner("github", "flow-fixture", false).await.unwrap();
            assert!(!changed);
            assert_eq!(serde_json::to_value(&poll).unwrap(), json!({"status":"error"}));
            assert!(store.secrets.lock().unwrap().is_empty());
            api.auth_http_mock.as_ref().unwrap().assert_finished();
        });
    }
    #[test]
    fn cancel_reaches_the_backend_and_a_cancelled_setup_is_revoked_not_stored() {
        run(async {
            let store = Arc::new(MemoryStore::default());
            let api = test_api(
                store.clone(),
                vec![
                    ("POST", "/auth/providers/github/cancel", None, 204, json!(null)),
                    ("POST", "/auth/providers/github/setup", None, 201, session_reply()),
                    ("POST", "/auth/logout", Some("session-fixture"), 204, json!(null)),
                ],
            );
            api.provider_cancel_inner("github", "flow-fixture").await.unwrap();
            assert!(api.provider_setup_inner("github", "flow-fixture", "ada").await.is_err());
            assert!(store.secrets.lock().unwrap().is_empty());
            let mock = api.auth_http_mock.as_ref().unwrap();
            mock.assert_finished();
            assert_eq!(mock.bodies.lock().unwrap()[0].as_ref().unwrap()["flow_id"], "flow-fixture");
        });
    }
    #[test]
    fn provider_start_rejects_foreign_urls_unknown_providers_and_intents() {
        run(async {
            let api = test_api(
                Arc::new(MemoryStore::default()),
                vec![("POST", "/auth/providers/github/start", None, 201, flow_reply("https://evil.example/device"))],
            );
            assert!(api.provider_start_inner("github", "setup").await.is_err());
            assert!(api.provider_start_inner("google", "login").await.is_err());
            assert!(api.provider_start_inner("github", "admin").await.is_err());
            assert!(api.provider_start_inner("github", "link").await.is_err());
            api.auth_http_mock.as_ref().unwrap().assert_finished();
        });
    }
    #[test]
    fn provider_setup_confirms_username_and_stores_session() {
        run(async {
            let store = Arc::new(MemoryStore::default());
            let api = test_api(
                store.clone(),
                vec![
                    ("POST", "/auth/providers/github/poll", None, 200, json!({"status":"verified","suggested_username":"octo"})),
                    ("POST", "/auth/providers/github/setup", None, 201, session_reply()),
                    ("POST", "/devices/enrollments", Some("session-fixture"), 201, json!({"code":"TESTCODE"})),
                    ("POST", "/devices/enroll", None, 200, enrollment_reply()),
                ],
            );
            let (poll, _) = api.provider_poll_inner("github", "flow-fixture", false).await.unwrap();
            assert_eq!(serde_json::to_value(&poll).unwrap(), json!({"status":"verified","suggested_username":"octo"}));
            let (reply, _) = api.provider_setup_inner("github", "flow-fixture", "ada").await.unwrap();
            assert!(!serde_json::to_string(&reply).unwrap().contains("session-fixture"));
            assert!(store.read(SESSION_SERVICE, DEFAULT_BACKEND_URL).unwrap().is_some());
            let mock = api.auth_http_mock.as_ref().unwrap();
            mock.assert_finished();
            assert_eq!(mock.bodies.lock().unwrap()[1].as_ref().unwrap()["username"], "ada");
        });
    }

    fn local_api(
        store: Arc<MemoryStore>,
        key: Option<&str>,
        expected: Vec<(&'static str, &'static str, Option<&'static str>, u16, Value)>,
    ) -> (ApiState, std::path::PathBuf) {
        let dir = std::env::temp_dir().join(format!(
            "amadeus-owner-{}-{}",
            std::process::id(),
            OWNER_TEST_SEQ.fetch_add(1, Ordering::SeqCst)
        ));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("local-owner.key");
        if let Some(key) = key {
            std::fs::write(&path, format!("{key}\n")).unwrap();
        }
        let mut api = test_api(store, expected);
        api.auth.local_key_path = Some(path.clone());
        (api, dir)
    }
    static OWNER_TEST_SEQ: std::sync::atomic::AtomicUsize = std::sync::atomic::AtomicUsize::new(0);
    const OWNER_KEY: &str = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ";

    #[test]
    fn local_backend_signs_in_with_the_owner_key_without_a_login_screen() {
        run(async {
            let store = Arc::new(MemoryStore::default());
            let (api, dir) = local_api(
                store.clone(),
                Some(OWNER_KEY),
                vec![
                    ("POST", "/auth/local/session", None, 200, session_reply()),
                    ("POST", "/devices/enrollments", Some("session-fixture"), 201, json!({"code":"TESTCODE"})),
                    ("POST", "/devices/enroll", None, 200, enrollment_reply()),
                    ("GET", "/auth/me", Some("session-fixture"), 200, json!({"kind":"user","id":"fixture-id","name":"fixture-user"})),
                ],
            );
            let (status, changed) = api.status_inner().await.unwrap();
            assert!(changed);
            let ipc = serde_json::to_value(&status).unwrap();
            assert_eq!(ipc["local"], true);
            assert_eq!(ipc["setup_required"], false);
            assert_eq!(ipc["user"]["name"], "fixture-user");
            assert!(!ipc.to_string().contains(OWNER_KEY) && !ipc.to_string().contains("session-fixture"));
            let mock = api.auth_http_mock.as_ref().unwrap();
            assert_eq!(mock.bodies.lock().unwrap()[0].as_ref().unwrap()["key"], OWNER_KEY);
            mock.assert_finished();
            assert!(store.read(SESSION_SERVICE, DEFAULT_BACKEND_URL).unwrap().is_some());
            std::fs::remove_dir_all(dir).unwrap();
        });
    }

    #[test]
    fn an_expired_local_session_is_renewed_silently() {
        run(async {
            let store = Arc::new(MemoryStore::default());
            store.write(SESSION_SERVICE, DEFAULT_BACKEND_URL, "old-session").unwrap();
            store.write(GATEWAY_BACKEND_SERVICE, DEFAULT_BACKEND_URL, "device-fixture").unwrap();
            let (api, dir) = local_api(
                store.clone(),
                Some(OWNER_KEY),
                vec![
                    ("GET", "/auth/me", Some("old-session"), 401, json!({})),
                    ("POST", "/auth/local/session", None, 200, session_reply()),
                    ("GET", "/auth/me", Some("device-fixture"), 200, json!({"kind":"device"})),
                    ("GET", "/auth/me", Some("session-fixture"), 200, json!({"kind":"user","id":"fixture-id","name":"fixture-user"})),
                ],
            );
            let (status, _) = api.status_inner().await.unwrap();
            assert!(status.user.is_some());
            assert_eq!(
                store.read(SESSION_SERVICE, DEFAULT_BACKEND_URL).unwrap().as_deref(),
                Some("session-fixture")
            );
            api.auth_http_mock.as_ref().unwrap().assert_finished();
            std::fs::remove_dir_all(dir).unwrap();
        });
    }

    #[test]
    fn missing_owner_key_is_an_error_not_a_login_screen() {
        run(async {
            let (api, dir) = local_api(Arc::new(MemoryStore::default()), None, vec![]);
            assert!(api.status_inner().await.is_err());
            api.auth_http_mock.as_ref().unwrap().assert_finished();
            std::fs::remove_dir_all(dir).unwrap();
        });
    }

    #[test]
    fn keychain_save_failures_revoke_new_session_or_gateway_device() {
        run(async {
            let store = Arc::new(MemoryStore::default());
            store.fail.store(true, Ordering::SeqCst);
            let api = test_api(
                store,
                vec![
                    ("POST", "/auth/login", None, 200, session_reply()),
                    (
                        "POST",
                        "/auth/logout",
                        Some("session-fixture"),
                        204,
                        json!(null),
                    ),
                ],
            );
            assert!(api
                .login_inner("fixture-user".into(), "password-fixture".into(), false)
                .await
                .is_err());
            api.auth_http_mock.as_ref().unwrap().assert_finished();

            let store = Arc::new(MemoryStore::default());
            store.fail_gateway_write.store(true, Ordering::SeqCst);
            let api = test_api(
                store.clone(),
                vec![
                    ("POST", "/auth/login", None, 200, session_reply()),
                    (
                        "POST",
                        "/devices/enrollments",
                        Some("session-fixture"),
                        201,
                        json!({"code":"TESTCODE"}),
                    ),
                    ("POST", "/devices/enroll", None, 200, enrollment_reply()),
                    (
                        "DELETE",
                        "/devices/0123456789abcdef",
                        Some("session-fixture"),
                        200,
                        json!({}),
                    ),
                ],
            );
            assert!(api
                .login_inner("fixture-user".into(), "password-fixture".into(), false)
                .await
                .is_err());
            assert!(store
                .read(GATEWAY_BACKEND_SERVICE, DEFAULT_BACKEND_URL)
                .unwrap()
                .is_none());
            api.auth_http_mock.as_ref().unwrap().assert_finished();
        });
    }
}
