use futures_util::{
    future::{select, Either},
    StreamExt,
};
use serde::{Deserialize, Serialize};
use serde_json::Value;
use std::{
    collections::{HashMap, VecDeque},
    future::Future,
    time::Duration,
};
use tauri::{ipc::Channel, State};
use tokio::sync::{oneshot, Mutex, OnceCell};

#[cfg(not(feature = "standalone"))]
pub(crate) const DEFAULT_BACKEND_URL: &str = "http://127.0.0.1:3100";
// The released app's own ports: 3100 and 8080 are often taken by something else,
// and whatever answers there would be given this app's tokens.
#[cfg(feature = "standalone")]
pub(crate) const DEFAULT_BACKEND_URL: &str = "http://127.0.0.1:47610";
#[cfg(feature = "standalone")]
pub(crate) const DEFAULT_GATEWAY_URL: &str = "http://127.0.0.1:47611";
/// Where a remote server's gateway lives (S1): behind the backend, reached
/// with the sign-in session. This Mac's own gateway is not used there.
pub(crate) const REMOTE_GATEWAY_PREFIX: &str = "/gateway";
#[cfg(not(feature = "standalone"))]
pub(crate) const DEFAULT_GATEWAY_URL: &str = "http://127.0.0.1:8080";
const DEFAULT_OLLAMA_URL: &str = "http://127.0.0.1:11434";
#[cfg(all(target_os = "macos", not(feature = "standalone")))]
const KEYCHAIN_SERVICE: &str = "local.amadeus.gateway";
const REQUEST_TIMEOUT: Duration = Duration::from_secs(15);
const ATTACHMENT_UPLOAD_TIMEOUT: Duration = Duration::from_secs(120);
const STREAM_CONNECT_TIMEOUT: Duration = Duration::from_secs(10);
const MAX_PENDING_CANCELS: usize = 64;

#[derive(Serialize)]
#[serde(tag = "kind", rename_all = "lowercase")]
pub(crate) enum StreamMessage {
    Headers { turn_id: Option<String> },
    Line { line: String },
    End,
}

#[derive(Default)]
struct StreamRegistry {
    active: HashMap<String, Option<oneshot::Sender<()>>>,
    pending_cancels: VecDeque<String>,
}

impl StreamRegistry {
    fn start(&mut self, id: String, cancel: oneshot::Sender<()>) -> Result<(), String> {
        if self.active.contains_key(&id) {
            return Err("Stream kimliği zaten kullanılıyor".into());
        }
        if let Some(index) = self
            .pending_cancels
            .iter()
            .position(|pending| pending == &id)
        {
            self.pending_cancels.remove(index);
            return Err("iptal edildi".into());
        }
        self.active.insert(id, Some(cancel));
        Ok(())
    }

    fn cancel(&mut self, id: &str) -> Option<oneshot::Sender<()>> {
        if let Some(cancel) = self.active.get_mut(id) {
            return cancel.take();
        }
        if !self.pending_cancels.iter().any(|pending| pending == id) {
            if self.pending_cancels.len() == MAX_PENDING_CANCELS {
                self.pending_cancels.pop_front();
            }
            self.pending_cancels.push_back(id.to_owned());
        }
        None
    }
}

#[derive(Clone, Copy, Deserialize)]
#[serde(rename_all = "lowercase")]
pub(crate) enum Service {
    Backend,
    Gateway,
}

#[derive(Clone, Copy, Deserialize)]
#[serde(rename_all = "lowercase")]
pub(crate) enum ProxyService {
    Backend,
    Gateway,
    Ollama,
}

impl ProxyService {
    fn name(self) -> &'static str {
        match self {
            Self::Backend => "backend",
            Self::Gateway => "gateway",
            Self::Ollama => "ollama",
        }
    }
}

#[derive(Serialize)]
pub(crate) struct ApiResponse {
    status: u16,
    body: String,
}

/// A request's destination (S3): the backend whose session it rides on, and
/// whether that is a saved server (its gateway is behind the backend) or this
/// Mac (its own gateway, with the local gateway token).
#[derive(Clone, Debug, PartialEq)]
pub(crate) struct Destination {
    pub(crate) backend: String,
    pub(crate) server: bool,
}

pub(crate) struct ApiState {
    // This Mac's backend: the default, or the one AMADEUS_BACKEND_URL names.
    // It never changes while the app runs. Servers are reached per request
    // through a target (S3), not by switching this.
    backend_url: std::sync::RwLock<String>,
    gateway_url: String,
    ollama_url: String,
    pub(crate) request_client: reqwest::Client,
    stream_client: reqwest::Client,
    gateway_token: OnceCell<Option<String>>,
    // The saved servers (connection_store), as last read or changed.
    servers: std::sync::RwLock<crate::connection_store::Store>,
    pub(crate) auth: crate::auth::AuthState,
    #[cfg(test)]
    pub(crate) auth_http_mock: Option<crate::auth::tests::MockAuthHttp>,
    requests: Mutex<StreamRegistry>,
    streams: Mutex<StreamRegistry>,
}

impl ApiState {
    #[cfg(test)]
    pub(crate) fn set_test_backend_url(&mut self, url: &str) { self.set_backend_url(url); }
    pub(crate) fn new() -> Result<Self, reqwest::Error> {
        Ok(Self {
            backend_url: std::sync::RwLock::new(
                std::env::var("AMADEUS_BACKEND_URL")
                    .unwrap_or_else(|_| DEFAULT_BACKEND_URL.into())
                    .trim_end_matches('/')
                    .to_owned(),
            ),
            servers: std::sync::RwLock::new(crate::connection::saved_servers()),
            gateway_url: std::env::var("AMADEUS_GATEWAY_URL")
                .unwrap_or_else(|_| DEFAULT_GATEWAY_URL.into()),
            ollama_url: std::env::var("AMADEUS_OLLAMA_URL")
                .unwrap_or_else(|_| DEFAULT_OLLAMA_URL.into()),
            request_client: reqwest::Client::builder()
                .timeout(REQUEST_TIMEOUT)
                .redirect(reqwest::redirect::Policy::none())
                .build()?,
            stream_client: reqwest::Client::builder()
                .connect_timeout(STREAM_CONNECT_TIMEOUT)
                .redirect(reqwest::redirect::Policy::none())
                .build()?,
            gateway_token: OnceCell::new(),
            auth: crate::auth::AuthState::default(),
            #[cfg(test)]
            auth_http_mock: None,
            requests: Mutex::new(StreamRegistry::default()),
            streams: Mutex::new(StreamRegistry::default()),
        })
    }

    /// This Mac's backend.
    pub(crate) fn backend_url(&self) -> String {
        self.backend_url.read().unwrap().clone()
    }

    #[cfg(test)]
    pub(crate) fn set_backend_url(&self, url: &str) {
        *self.backend_url.write().unwrap() = url.to_owned();
    }

    /// The auth lock: sign-in, sign-out and enrollment on this Mac's backend
    /// run one at a time, Keychain I/O included.
    pub(crate) async fn auth_lock(&self) -> Result<tokio::sync::MutexGuard<'_, ()>, String> {
        Ok(self.auth.operation.lock().await)
    }

    /// Where a request goes: this Mac (no target, or "local") or a saved
    /// server. A server that is not in the list is refused, so a page cannot
    /// aim a session token at an address of its own choosing.
    pub(crate) fn destination(&self, target: Option<&str>) -> Result<Destination, String> {
        match target {
            None | Some(crate::connection_store::LOCAL_ID) => {
                Ok(Destination { backend: self.backend_url(), server: false })
            }
            Some(id) => {
                let servers = self.servers.read().unwrap();
                let saved = servers.find(id).ok_or("Bu sunucu kayıtlı değil")?;
                Ok(Destination { backend: saved.url.clone(), server: true })
            }
        }
    }

    pub(crate) fn servers(&self) -> crate::connection_store::Store {
        self.servers.read().unwrap().clone()
    }

    pub(crate) fn set_servers(&self, store: crate::connection_store::Store) {
        *self.servers.write().unwrap() = store;
    }

    pub(crate) fn gateway_url(&self) -> &str {
        &self.gateway_url
    }

    /// Rust-owned, authenticated project list; IPC cannot supply its own allowlist.
    pub(crate) async fn terminal_project_paths(&self) -> Result<Vec<std::path::PathBuf>, String> {
        // The terminal is always on this Mac (S3), whatever chats are open.
        let local = self.destination(None)?;
        self.renew_if_expiring(ProxyService::Backend, &local).await;
        let request = self.request(ProxyService::Backend, &local, "GET", "/chat-projects", None, false).await?;
        let sent_token = sent_backend_token(ProxyService::Backend, &request);
        let mut response = request.timeout(Duration::from_secs(5)).send().await
            .map_err(|_| "Terminal proje listesi alınamadı")?;
        self.observe_response(ProxyService::Backend, &local, response.status().as_u16(), sent_token.as_deref()).await;
        if !response.status().is_success() { return Err("Terminal proje listesine erişilemedi".into()); }
        let mut body = Vec::new();
        while let Some(chunk) = response.chunk().await.map_err(|_| "Terminal proje listesi okunamadı")? {
            if body.len() + chunk.len() > 1024 * 1024 { return Err("Terminal proje listesi çok büyük".into()); }
            body.extend_from_slice(&chunk);
        }
        crate::terminal::project_paths(&body, crate::terminal::home_dir().as_deref())
    }

    pub(crate) async fn token(&self) -> Option<&str> {
        self.gateway_token
            .get_or_init(|| async {
                let token = std::env::var("AMADEUS_GATEWAY_TOKEN")
                    .ok()
                    .filter(|value| !value.is_empty());
                let token = match token {
                    Some(token) => Some(token),
                    None => self.auth.local_gateway_token().await,
                };
                if token.is_none() {
                    eprintln!("Amadeus gateway token bulunamadı; istek token olmadan gönderiliyor");
                }
                token
            })
            .await
            .as_deref()
    }

    async fn request(
        &self,
        service: ProxyService,
        dest: &Destination,
        method: &str,
        path: &str,
        body: Option<Value>,
        streaming: bool,
    ) -> Result<reqwest::RequestBuilder, String> {
        validate_path(path)?;
        if matches!(service, ProxyService::Backend) {
            validate_backend_proxy_path(path)?;
        }
        let method = parse_method(method)?;
        let backend = dest.backend.clone();
        // A saved server's chats run on its own gateway (S1), behind its
        // backend, under the same address and the same sign-in session. This
        // Mac's gateway serves only this Mac's chats.
        let remote_gateway = matches!(service, ProxyService::Gateway) && dest.server;
        let base = match service {
            ProxyService::Backend => backend.clone(),
            ProxyService::Gateway if remote_gateway => {
                format!("{}{REMOTE_GATEWAY_PREFIX}", backend.trim_end_matches('/'))
            }
            ProxyService::Gateway => self.gateway_url.clone(),
            ProxyService::Ollama => self.ollama_url.clone(),
        };
        if !crate::own_services::reachable(&base) {
            return Err(format!("{}'e ulaşılamadı: servis henüz hazır değil", service.name()));
        }
        let client = if streaming {
            &self.stream_client
        } else {
            &self.request_client
        };
        let mut request = client.request(method, format!("{}{path}", base.trim_end_matches('/')));
        match service {
            ProxyService::Gateway if !remote_gateway => {
                if let Some(token) = self.token().await { request = request.bearer_auth(token); }
            }
            ProxyService::Backend | ProxyService::Gateway => {
                // The token of the server this request goes to.
                // Never renews here: callers renew first (renew_if_expiring),
                // because this may be raced against a cancel signal.
                if let Some(token) = self.auth.token(&backend).await? {
                    request = request.bearer_auth(token);
                }
            }
            ProxyService::Ollama => {}
        }
        if let Some(body) = body {
            request = request.json(&body);
        }
        Ok(request)
    }

    /// Renews a session token that is about to run out. Callers run it before
    /// they race a request against a cancel signal, not inside the race: a
    /// refresh dropped after the server answered would lose the new pair and
    /// the next call would replay the old refresh token.
    async fn renew_if_expiring(&self, service: ProxyService, dest: &Destination) {
        // This Mac's own gateway does not ride on the session, so its calls
        // must not wait on the backend.
        let session_bound = match service {
            ProxyService::Backend => true,
            ProxyService::Gateway => dest.server,
            ProxyService::Ollama => false,
        };
        if session_bound {
            let _ = self.fresh_session_token(&dest.backend).await;
        }
    }

    /// Returns true when the 401 was only an expired session token that has
    /// been swapped: the rejected request is worth repeating once.
    async fn observe_response(&self, service: ProxyService, dest: &Destination, status: u16, sent_token: Option<&str>) -> bool {
        let backend = dest.backend.as_str();
        if matches!(service, ProxyService::Backend) && status == 401 {
            // A refresh token turns an expired session token into a new one;
            // only when that fails is the session over.
            // A failed refresh call (network, server error) is not proof the
            // session ended: leave it for the next request.
            match self.renew_session_at(backend, sent_token).await {
                Ok(false) => {}
                Ok(true) => {
                    // Repeat only when the cached token really changed.
                    return self.auth.token(backend).await.ok().flatten().as_deref() != sent_token;
                }
                Err(_) => return false,
            }
            // Only this Mac's own session ends the app's signed-in state; a
            // saved server's shows in that server's entry.
            if self.auth.unauthorized(backend, sent_token, !dest.server).await.is_err() {
                eprintln!("Süresi dolan backend oturumu Keychain'den silinemedi");
            }
        }
        false
    }

    pub(crate) async fn attachment_request(
        &self,
        target: Option<&str>,
        method: &str,
        path: &str,
        body: Option<&[u8]>,
        content_type: Option<&str>,
        filename: Option<&str>,
    ) -> Result<AttachmentResponse, String> {
        let dest = self.destination(target)?;
        self.renew_if_expiring(ProxyService::Gateway, &dest).await;
        let mut repeated = false;
        let response = loop {
            let mut request = self.request(ProxyService::Gateway, &dest, method, path, None, false).await?
                .timeout(ATTACHMENT_UPLOAD_TIMEOUT);
            if let Some(bytes) = body {
                request = request.body(bytes.to_vec());
            }
            if let Some(value) = content_type {
                let value = reqwest::header::HeaderValue::from_str(value)
                    .map_err(|error| format!("Dosya türü başlığı geçersiz: {error}"))?;
                request = request.header(reqwest::header::CONTENT_TYPE, value);
            }
            if let Some(value) = filename {
                let value = reqwest::header::HeaderValue::from_bytes(value.as_bytes())
                    .map_err(|error| format!("Dosya adı başlığı geçersiz: {error}"))?;
                request = request.header("X-Filename", value);
            }
            let sent_token = sent_backend_token(ProxyService::Gateway, &request);
            let response = request.send().await.map_err(|error| format!("Gateway'e ulaşılamadı: {error}"))?;
            if response.status().as_u16() == 401 && !repeated {
                let service = session_service(ProxyService::Gateway, &sent_token);
                if self.observe_response(service, &dest, 401, sent_token.as_deref()).await {
                    repeated = true;
                    continue;
                }
            }
            break response;
        };
        let status = response.status().as_u16();
        let content_type = response.headers().get(reqwest::header::CONTENT_TYPE)
            .and_then(|value| value.to_str().ok()).map(str::to_owned);
        let body = response.bytes().await.map_err(|error| format!("Ek yanıtı okunamadı: {error}"))?.to_vec();
        Ok(AttachmentResponse { status, content_type, body })
    }

    pub(crate) async fn attachment_upload_request(
        &self,
        target: Option<&str>,
        body: &[u8],
        content_type: &str,
        content_disposition: &str,
    ) -> Result<AttachmentResponse, AttachmentUploadError> {
        let dest = self.destination(target).map_err(AttachmentUploadError::local)?;
        self.renew_if_expiring(ProxyService::Gateway, &dest).await;
        let content_type = reqwest::header::HeaderValue::from_str(content_type)
            .map_err(|_| AttachmentUploadError::local("Dosya türü başlığı geçersiz"))?;
        let content_disposition = reqwest::header::HeaderValue::from_str(content_disposition)
            .map_err(|_| AttachmentUploadError::local("Dosya adı başlığı geçersiz"))?;
        let mut repeated = false;
        let response = loop {
            let request = self.request(ProxyService::Gateway, &dest, "POST", "/v1/attachments", None, false).await
                .map_err(AttachmentUploadError::local)?
                .timeout(ATTACHMENT_UPLOAD_TIMEOUT)
                .body(body.to_vec())
                .header(reqwest::header::CONTENT_TYPE, content_type.clone())
                .header(reqwest::header::CONTENT_DISPOSITION, content_disposition.clone());
            let sent_token = sent_backend_token(ProxyService::Gateway, &request);
            let response = request.send().await.map_err(AttachmentUploadError::from_request_error)?;
            if response.status().as_u16() == 401 && !repeated {
                let service = session_service(ProxyService::Gateway, &sent_token);
                if self.observe_response(service, &dest, 401, sent_token.as_deref()).await {
                    repeated = true;
                    continue;
                }
            }
            break response;
        };
        let status = response.status().as_u16();
        let content_type = response.headers().get(reqwest::header::CONTENT_TYPE)
            .and_then(|value| value.to_str().ok()).map(str::to_owned);
        let body = response.bytes().await
            .map_err(AttachmentUploadError::from_response_body_error)?.to_vec();
        Ok(AttachmentResponse { status, content_type, body })
    }
}

pub(crate) struct AttachmentResponse {
    pub(crate) status: u16,
    pub(crate) content_type: Option<String>,
    pub(crate) body: Vec<u8>,
}

#[derive(Clone, Copy, Serialize)]
#[serde(rename_all = "lowercase")]
pub(crate) enum AttachmentUploadErrorKind {
    Connect,
    Timeout,
    Http,
    Local,
}

#[derive(Serialize)]
pub(crate) struct AttachmentUploadError {
    kind: AttachmentUploadErrorKind,
    #[serde(skip_serializing_if = "Option::is_none")]
    status: Option<u16>,
    message: String,
}

impl AttachmentUploadError {
    pub(crate) fn local(message: impl Into<String>) -> Self {
        Self { kind: AttachmentUploadErrorKind::Local, status: None, message: message.into() }
    }

    pub(crate) fn http(status: u16, message: impl Into<String>) -> Self {
        Self { kind: AttachmentUploadErrorKind::Http, status: Some(status), message: message.into() }
    }

    fn from_request_error(error: reqwest::Error) -> Self {
        let kind = request_upload_error_kind(error.is_connect(), error.is_timeout());
        let message = match kind {
            AttachmentUploadErrorKind::Connect => "Gateway bağlantısı kurulamadı",
            AttachmentUploadErrorKind::Timeout | AttachmentUploadErrorKind::Http =>
                "Yükleme yarıda kesildi, yeniden ekle",
            AttachmentUploadErrorKind::Local => "Yükleme isteği geçersiz",
        };
        Self { kind, status: error.status().map(|status| status.as_u16()), message: message.into() }
    }

    fn from_response_body_error(error: reqwest::Error) -> Self {
        let kind = if error.is_timeout() {
            AttachmentUploadErrorKind::Timeout
        } else {
            AttachmentUploadErrorKind::Http
        };
        Self { kind, status: error.status().map(|status| status.as_u16()),
            message: "Yükleme yarıda kesildi, yeniden ekle".into() }
    }
}

fn request_upload_error_kind(is_connect: bool, is_timeout: bool) -> AttachmentUploadErrorKind {
    if is_connect {
        AttachmentUploadErrorKind::Connect
    } else if is_timeout {
        AttachmentUploadErrorKind::Timeout
    } else {
        AttachmentUploadErrorKind::Http
    }
}

#[cfg(test)]
mod attachment_upload_error_tests {
    use super::{request_upload_error_kind, AttachmentUploadError, AttachmentUploadErrorKind};

    #[test]
    fn only_connection_errors_receive_the_connect_classification() {
        assert!(matches!(request_upload_error_kind(true, false), AttachmentUploadErrorKind::Connect));
        assert!(matches!(request_upload_error_kind(true, true), AttachmentUploadErrorKind::Connect));
        assert!(matches!(request_upload_error_kind(false, true), AttachmentUploadErrorKind::Timeout));
        assert!(matches!(request_upload_error_kind(false, false), AttachmentUploadErrorKind::Http));
    }

    #[test]
    fn attachment_upload_errors_serialize_kind_status_and_message() {
        let connect = serde_json::to_value(AttachmentUploadError::local("Geçersiz başlık")).unwrap();
        let http = serde_json::to_value(AttachmentUploadError::http(503, "Gateway hatası")).unwrap();

        assert_eq!(connect, serde_json::json!({ "kind": "local", "message": "Geçersiz başlık" }));
        assert_eq!(http, serde_json::json!({ "kind": "http", "status": 503, "message": "Gateway hatası" }));
    }
}

fn parse_method(method: &str) -> Result<reqwest::Method, String> {
    match method {
        "GET" => Ok(reqwest::Method::GET),
        "HEAD" => Ok(reqwest::Method::HEAD),
        "POST" => Ok(reqwest::Method::POST),
        "PUT" => Ok(reqwest::Method::PUT),
        "PATCH" => Ok(reqwest::Method::PATCH),
        "DELETE" => Ok(reqwest::Method::DELETE),
        _ => Err("Geçersiz HTTP yöntemi".into()),
    }
}

fn validate_path(path: &str) -> Result<(), String> {
    let invalid = !path.starts_with('/')
        || path.starts_with("//")
        || path.contains("://")
        || path.contains('\\')
        || path.chars().any(char::is_control)
        || path.split(['/', '?', '#']).any(|segment| segment == "..");
    if invalid {
        Err("Geçersiz API yolu".into())
    } else {
        Ok(())
    }
}

// Auth responses and device enrollment contain secrets. These endpoints are
// available only through Rust-owned auth commands, including URL aliases.
fn validate_backend_proxy_path(path: &str) -> Result<(), String> {
    let url = reqwest::Url::parse(&format!("http://localhost{path}"))
        .map_err(|_| "Geçersiz API yolu".to_owned())?;
    let raw = url.path().as_bytes();
    let mut decoded = Vec::new();
    let mut index = 0;
    while index < raw.len() {
        if raw[index] == b'%' {
            let hex = raw.get(index + 1..index + 3).ok_or("Geçersiz API yolu")?;
            let hex = std::str::from_utf8(hex).map_err(|_| "Geçersiz API yolu")?;
            decoded.push(u8::from_str_radix(hex, 16).map_err(|_| "Geçersiz API yolu")?);
            index += 3;
        } else { decoded.push(raw[index]); index += 1; }
    }
    let decoded = String::from_utf8(decoded).map_err(|_| "Geçersiz API yolu")?.to_ascii_lowercase();
    let segments: Vec<_> = decoded.split('/').filter(|s| !s.is_empty()).collect();
    if segments.iter().any(|s| *s == "." || *s == "..")
        || matches!(segments.as_slice(), ["auth", endpoint, ..] if !["status", "me"].contains(endpoint))
        || matches!(segments.as_slice(), ["devices", "enroll", ..]) {
        return Err("Bu uç için güvenli auth komutunu kullanın".into());
    }
    Ok(())
}

/// A remote server's gateway answers for the same session as its backend (S1),
/// so its 401 is a backend 401; this Mac's own gateway never is (it sent no
/// session token).
fn session_service(service: ProxyService, sent_token: &Option<String>) -> ProxyService {
    match service {
        ProxyService::Gateway if sent_token.is_some() => ProxyService::Backend,
        other => other,
    }
}

fn sent_backend_token(service: ProxyService, request: &reqwest::RequestBuilder) -> Option<String> {
    let built = request.try_clone()?.build().ok()?;
    let session_bound = match service {
        ProxyService::Backend => true,
        // Decided from the request itself, not from the current connection,
        // which may have switched since it was built.
        ProxyService::Gateway => built.url().path().starts_with(&format!("{REMOTE_GATEWAY_PREFIX}/")),
        ProxyService::Ollama => false,
    };
    if !session_bound { return None; }
    built.headers().get(reqwest::header::AUTHORIZATION)?.to_str().ok()?
        .strip_prefix("Bearer ").map(str::to_owned)
}

/// The gateway token of a copy that runs from the source: put into the Keychain
/// by hand, read by the launcher scripts too.
#[cfg(all(target_os = "macos", not(feature = "standalone")))]
pub(crate) async fn keychain_token() -> Option<String> {
    tokio::task::spawn_blocking(|| {
        let service = std::env::var("AMADEUS_GATEWAY_TOKEN_KEYCHAIN_SERVICE")
            .unwrap_or_else(|_| KEYCHAIN_SERVICE.into());
        let output = std::process::Command::new("/usr/bin/security")
            .args(["find-generic-password", "-w", "-s", &service])
            .output()
            .ok()?;
        if !output.status.success() {
            return None;
        }
        String::from_utf8(output.stdout)
            .ok()
            .map(|value| value.trim().to_owned())
            .filter(|value| !value.is_empty())
    })
    .await
    .ok()
    .flatten()
}

#[tauri::command]
pub(crate) async fn api_request(
    state: State<'_, ApiState>,
    service: ProxyService,
    method: String,
    path: String,
    body: Option<Value>,
    timeout_ms: Option<u64>,
    idempotency_key: Option<String>,
    request_id: Option<String>,
    target: Option<String>,
) -> Result<ApiResponse, String> {
    let dest = state.destination(target.as_deref())?;
    if idempotency_key.as_ref().is_some_and(|key| key.len() > 200) {
        return Err("Idempotency-Key en fazla 200 karakter olabilir".into());
    }
    let registry_id = match request_id {
        Some(id) if id.len() > 128 => return Err("API istek kimliği çok uzun".into()),
        Some(id) => Some(format!("api:{id}")),
        None => None,
    };
    let mut cancellation = None;
    if let Some(id) = &registry_id {
        let (cancel_tx, cancel_rx) = oneshot::channel();
        state.requests.lock().await.start(id.clone(), cancel_tx)?;
        cancellation = Some(cancel_rx);
    }
    let result = api_request_inner(
        &state,
        &dest,
        service,
        &method,
        &path,
        body,
        timeout_ms,
        idempotency_key,
        &mut cancellation,
    )
    .await;
    if let Some(id) = registry_id {
        state.requests.lock().await.active.remove(&id);
    }
    result
}

#[tauri::command]
pub(crate) async fn api_request_cancel(
    state: State<'_, ApiState>,
    request_id: String,
) -> Result<(), String> {
    let id = format!("api:{request_id}");
    if let Some(cancel) = state.requests.lock().await.cancel(&id) {
        let _ = cancel.send(());
    }
    Ok(())
}

async fn api_request_inner(
    state: &ApiState,
    dest: &Destination,
    service: ProxyService,
    method: &str,
    path: &str,
    body: Option<Value>,
    timeout_ms: Option<u64>,
    idempotency_key: Option<String>,
    cancellation: &mut Option<oneshot::Receiver<()>>,
) -> Result<ApiResponse, String> {
    state.renew_if_expiring(service, dest).await;
    // A 401 that only meant "session token expired" is repeated once with the
    // renewed one (S2).
    let mut repeated = false;
    loop {
        let mut request = if let Some(cancel_rx) = cancellation.as_mut() {
            let building = Box::pin(state.request(service, dest, method, path, body.clone(), false));
            let cancel = Box::pin(cancel_rx);
            match select(building, cancel).await {
                Either::Left((request, _)) => request?,
                Either::Right(_) => return Err("İstek iptal edildi".into()),
            }
        } else {
            state.request(service, dest, method, path, body.clone(), false).await?
        };
        if let Some(key) = &idempotency_key {
            request = request.header("Idempotency-Key", key);
        }
        if let Some(timeout_ms) = timeout_ms {
            request = request.timeout(Duration::from_millis(timeout_ms.max(1)));
        }
        let sent_token = sent_backend_token(service, &request);
        let response = send_api_request(request, service, cancellation).await?;
        let status = response.status().as_u16();
        let renewed = state
            .observe_response(session_service(service, &sent_token), dest, status, sent_token.as_deref())
            .await;
        if renewed && !repeated {
            repeated = true;
            continue;
        }
        let body = read_api_response(response, cancellation).await?;
        return Ok(ApiResponse { status, body });
    }
}

async fn send_api_request(
    request: reqwest::RequestBuilder,
    service: ProxyService,
    cancellation: &mut Option<oneshot::Receiver<()>>,
) -> Result<reqwest::Response, String> {
    let result = if let Some(cancel_rx) = cancellation.as_mut() {
        let send = Box::pin(request.send());
        let cancel = Box::pin(cancel_rx);
        match select(send, cancel).await {
            Either::Left((result, _)) => result,
            Either::Right(_) => return Err("İstek iptal edildi".into()),
        }
    } else {
        request.send().await
    };
    result.map_err(|error| {
        api_request_error_message(error, &format!("{}'e ulaşılamadı", service.name()))
    })
}

fn api_request_error_message(error: reqwest::Error, context: &str) -> String {
    if error.is_timeout() {
        "İstek zaman aşımına uğradı".into()
    } else {
        format!("{context}: {error}")
    }
}

async fn read_api_response(
    response: reqwest::Response,
    cancellation: &mut Option<oneshot::Receiver<()>>,
) -> Result<String, String> {
    if let Some(cancel_rx) = cancellation.as_mut() {
        let body = Box::pin(response.text());
        let cancel = Box::pin(cancel_rx);
        match select(body, cancel).await {
            Either::Left((body, _)) => {
                body.map_err(|error| api_request_error_message(error, "Yanıt okunamadı"))
            }
            Either::Right(_) => Err("İstek iptal edildi".into()),
        }
    } else {
        response
            .text()
            .await
            .map_err(|error| api_request_error_message(error, "Yanıt okunamadı"))
    }
}

#[tauri::command]
pub(crate) async fn api_stream(
    state: State<'_, ApiState>,
    service: ProxyService,
    method: String,
    path: String,
    body: Option<Value>,
    stream_id: String,
    on_line: Channel<StreamMessage>,
    target: Option<String>,
) -> Result<(), String> {
    let dest = state.destination(target.as_deref())?;
    let (cancel_tx, mut cancel_rx) = oneshot::channel();
    state
        .streams
        .lock()
        .await
        .start(stream_id.clone(), cancel_tx)?;
    let result = stream_inner(
        &state,
        &dest,
        service,
        &method,
        &path,
        body,
        &on_line,
        &mut cancel_rx,
    )
    .await;
    let result = result.and_then(|_| {
        on_line
            .send(StreamMessage::End)
            .map_err(|error| error.to_string())
    });
    state.streams.lock().await.active.remove(&stream_id);
    result
}

async fn stream_inner(
    state: &ApiState,
    dest: &Destination,
    service: ProxyService,
    method: &str,
    path: &str,
    body: Option<Value>,
    on_line: &Channel<StreamMessage>,
    cancel: &mut oneshot::Receiver<()>,
) -> Result<(), String> {
    state.renew_if_expiring(service, dest).await;
    let mut repeated = false;
    let response = loop {
        let request =
            unless_cancelled(cancel, state.request(service, dest, method, path, body.clone(), true)).await??;
        let sent_token = sent_backend_token(service, &request);
        let response = unless_cancelled(cancel, request.send())
            .await?
            .map_err(|error| format!("{}'e ulaşılamadı: {error}", service.name()))?;
        let renewed = state
            .observe_response(session_service(service, &sent_token), dest, response.status().as_u16(), sent_token.as_deref())
            .await;
        // A start the server refused ran nothing, so repeating it is safe.
        if renewed && !repeated {
            repeated = true;
            continue;
        }
        break response;
    };
    if !response.status().is_success() {
        let status = response.status().as_u16();
        let body = unless_cancelled(cancel, response.text())
            .await?
            .map_err(|error| api_request_error_message(error, "Yanıt okunamadı"))?;
        return Err(format!("HTTP {status}: {body}"));
    }
    // Only expose the durable turn id, never authentication or other headers.
    on_line.send(stream_headers(response.headers()))
        .map_err(|error| error.to_string())?;
    read_lines(response, on_line, cancel).await
}

fn stream_headers(headers: &reqwest::header::HeaderMap) -> StreamMessage {
    StreamMessage::Headers {
        turn_id: headers.get("X-Amadeus-Turn-Id")
            .and_then(|value| value.to_str().ok()).map(str::to_owned),
    }
}

async fn unless_cancelled<F: Future>(
    cancel: &mut oneshot::Receiver<()>,
    operation: F,
) -> Result<F::Output, String> {
    let operation = std::pin::pin!(operation);
    match select(cancel, operation).await {
        Either::Left(_) => Err("iptal edildi".into()),
        Either::Right((result, _)) => Ok(result),
    }
}

async fn read_lines(
    response: reqwest::Response,
    on_line: &Channel<StreamMessage>,
    cancel: &mut oneshot::Receiver<()>,
) -> Result<(), String> {
    let mut stream = response.bytes_stream();
    let mut buffer = Vec::new();
    loop {
        let chunk = unless_cancelled(cancel, stream.next()).await?;
        match chunk {
            Some(Ok(chunk)) => send_lines(on_line, split_lines(&mut buffer, &chunk, false)?)?,
            Some(Err(error)) => return Err(format!("Akış okunamadı: {error}")),
            None => break,
        }
    }
    send_lines(on_line, split_lines(&mut buffer, &[], true)?)
}

fn split_lines(buffer: &mut Vec<u8>, chunk: &[u8], finish: bool) -> Result<Vec<String>, String> {
    buffer.extend_from_slice(chunk);
    let mut lines = Vec::new();
    while let Some(end) = buffer.iter().position(|byte| *byte == b'\n') {
        let bytes: Vec<u8> = buffer.drain(..=end).collect();
        if let Some(line) = decode_line(&bytes)? {
            lines.push(line);
        }
    }
    if finish && !buffer.is_empty() {
        if let Some(line) = decode_line(buffer)? {
            lines.push(line);
        }
        buffer.clear();
    }
    Ok(lines)
}

fn decode_line(bytes: &[u8]) -> Result<Option<String>, String> {
    let line = std::str::from_utf8(bytes)
        .map_err(|_| "Akış geçerli UTF-8 içermiyor".to_owned())?
        .trim();
    Ok((!line.is_empty()).then(|| line.to_owned()))
}

fn send_lines(on_line: &Channel<StreamMessage>, lines: Vec<String>) -> Result<(), String> {
    for line in lines {
        on_line
            .send(StreamMessage::Line { line })
            .map_err(|error| error.to_string())?;
    }
    Ok(())
}

#[tauri::command]
pub(crate) async fn api_stream_cancel(
    state: State<'_, ApiState>,
    stream_id: String,
) -> Result<(), String> {
    if let Some(cancel) = state.streams.lock().await.cancel(&stream_id) {
        let _ = cancel.send(());
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::{parse_method, split_lines, validate_path, StreamRegistry, MAX_PENDING_CANCELS};
    use tokio::sync::oneshot;

    #[test]
    fn backend_requests_streams_and_source_uploads_use_session_bearer() {
        tokio::runtime::Builder::new_current_thread().enable_all().build().unwrap().block_on(async {
            let mut state = super::ApiState::new().unwrap();
            state.set_backend_url(super::DEFAULT_BACKEND_URL);
            state.auth = crate::auth::tests::memory_auth(Some("session-fixture"));
            let local = state.destination(None).unwrap();
            for (method, path, body, streaming) in [
                ("GET", "/accounts", None, false),
                ("GET", "/events", None, true),
                ("POST", "/chat-projects/1/sources/file", Some(serde_json::json!({"content_base64":"Zml4dHVyZQ=="})), false),
            ] {
                let request = state.request(super::ProxyService::Backend, &local, method, path, body, streaming).await.unwrap();
                assert!(super::sent_backend_token(super::ProxyService::Backend, &request).is_some());
                let request = request.build().unwrap();
                assert_eq!(request.headers()[reqwest::header::AUTHORIZATION], "Bearer session-fixture");
            }
            let request = state.request(super::ProxyService::Ollama, &local, "GET", "/api/tags", None, false).await.unwrap().build().unwrap();
            assert!(!request.headers().contains_key(reqwest::header::AUTHORIZATION));
            state.gateway_token.set(Some("gateway-fixture".into())).unwrap();
            let request = state.request(super::ProxyService::Gateway, &local, "POST", "/v1/attachments", None, false).await.unwrap().build().unwrap();
            assert_eq!(request.headers()[reqwest::header::AUTHORIZATION], "Bearer gateway-fixture");
        });
    }

    #[test]
    fn only_backend_401_invalidates_the_session() {
        tokio::runtime::Builder::new_current_thread().enable_all().build().unwrap().block_on(async {
            let mut state = super::ApiState::new().unwrap();
            state.set_backend_url(super::DEFAULT_BACKEND_URL);
            state.auth = crate::auth::tests::memory_auth(Some("session-fixture"));
            state.auth.token(&state.backend_url()).await.unwrap();
            let local = state.destination(None).unwrap();
            state.observe_response(super::ProxyService::Gateway, &local, 401, Some("session-fixture")).await;
            state.observe_response(super::ProxyService::Backend, &local, 403, Some("session-fixture")).await;
            assert!(state.auth.token(&state.backend_url()).await.unwrap().is_some());
            state.observe_response(super::ProxyService::Backend, &local, 401, Some("session-fixture")).await;
            assert!(state.auth.token(&state.backend_url()).await.unwrap().is_none());
        });
    }

    #[test]
    fn generic_backend_proxy_cannot_expose_tokens_even_through_url_aliases() {
        for path in ["/auth/login", "/auth/setup/", "/AUTH/LOGIN?x=1", "/%61uth/login",
            "/devices/enroll", "/devices/%65nroll/", "/a/%2e%2e/auth/login", "/auth/logout"] {
            assert!(super::validate_backend_proxy_path(path).is_err(), "{path}");
        }
        for path in ["/auth/status", "/auth/me", "/devices", "/devices/enrollments", "/accounts"] {
            assert!(super::validate_backend_proxy_path(path).is_ok(), "{path}");
        }
    }

    #[test]
    fn cancel_before_start_is_consumed_without_registering() {
        let mut registry = StreamRegistry::default();
        registry.cancel("early");
        let (cancel, _) = oneshot::channel();
        assert_eq!(
            registry.start("early".into(), cancel),
            Err("iptal edildi".into())
        );
        assert!(registry.active.is_empty());
        assert!(registry.pending_cancels.is_empty());
    }

    #[test]
    fn pending_cancels_are_bounded_and_deduplicated() {
        let mut registry = StreamRegistry::default();
        registry.cancel("0");
        registry.cancel("0");
        for id in 1..=MAX_PENDING_CANCELS {
            registry.cancel(&id.to_string());
        }
        assert_eq!(registry.pending_cancels.len(), MAX_PENDING_CANCELS);
        assert!(!registry.pending_cancels.iter().any(|id| id == "0"));
    }

    #[test]
    fn durable_stream_headers_expose_only_turn_id() {
        let mut headers = reqwest::header::HeaderMap::new();
        headers.insert("X-Amadeus-Turn-Id", "turn-fixture".parse().unwrap());
        headers.insert("Authorization", "Bearer private-fixture".parse().unwrap());
        assert_eq!(serde_json::to_value(super::stream_headers(&headers)).unwrap(),
            serde_json::json!({ "kind": "headers", "turn_id": "turn-fixture" }));
        headers.clear();
        assert_eq!(serde_json::to_value(super::stream_headers(&headers)).unwrap(),
            serde_json::json!({ "kind": "headers", "turn_id": null }));
    }

    fn with_servers(state: &super::ApiState) {
        let mut store = crate::connection_store::Store::default();
        store.add("s1".into(), "Atölye", "http://localhost:3200").unwrap();
        store.add("s2".into(), "Ev", "http://127.0.0.1:3300").unwrap();
        state.set_servers(store);
    }

    #[test]
    fn a_request_goes_where_its_target_says_with_that_places_credentials() {
        tokio::runtime::Builder::new_current_thread().enable_all().build().unwrap().block_on(async {
            let mut state = super::ApiState::new().unwrap();
            state.set_backend_url(super::DEFAULT_BACKEND_URL);
            state.gateway_token.set(Some("gateway-fixture".into())).unwrap();
            state.auth = crate::auth::tests::memory_auth_for("http://localhost:3200", Some("session-one"));
            state.auth.save("http://127.0.0.1:3300", "session-two".into()).await.unwrap();
            state.auth.save(super::DEFAULT_BACKEND_URL, "session-home".into()).await.unwrap();
            with_servers(&state);

            // No target (and "local"): this Mac's gateway and its gateway token.
            for target in [None, Some("local")] {
                let dest = state.destination(target).unwrap();
                let home = state.request(super::ProxyService::Gateway, &dest, "GET", "/v1/rooms?x=1", None, false).await.unwrap();
                assert!(super::sent_backend_token(super::ProxyService::Gateway, &home).is_none());
                let home = home.build().unwrap();
                assert_eq!(home.url().as_str(), format!("{}/v1/rooms?x=1", super::DEFAULT_GATEWAY_URL));
                assert_eq!(home.headers()[reqwest::header::AUTHORIZATION], "Bearer gateway-fixture");
            }
            // A server: its gateway behind its backend, with its own session.
            for (id, base, token) in [("s1", "http://localhost:3200", "session-one"), ("s2", "http://127.0.0.1:3300", "session-two")] {
                let dest = state.destination(Some(id)).unwrap();
                for streaming in [false, true] {
                    let request = state.request(super::ProxyService::Gateway, &dest, "POST", "/v1/chat/stream?x=1", None, streaming).await.unwrap();
                    assert_eq!(super::sent_backend_token(super::ProxyService::Gateway, &request).as_deref(), Some(token));
                    let request = request.build().unwrap();
                    assert_eq!(request.url().as_str(), format!("{base}/gateway/v1/chat/stream?x=1"));
                    // The server's session, never this Mac's gateway token or another server's.
                    assert_eq!(request.headers()[reqwest::header::AUTHORIZATION], format!("Bearer {token}"));
                }
            }
            // Its backend calls ride on the same session; this Mac's backend keeps its own.
            let dest = state.destination(Some("s1")).unwrap();
            let backend = state.request(super::ProxyService::Backend, &dest, "GET", "/chat/sessions", None, false).await.unwrap().build().unwrap();
            assert_eq!(backend.url().as_str(), "http://localhost:3200/chat/sessions");
            assert_eq!(backend.headers()[reqwest::header::AUTHORIZATION], "Bearer session-one");
            let local = state.destination(None).unwrap();
            let backend = state.request(super::ProxyService::Backend, &local, "GET", "/chat/sessions", None, false).await.unwrap().build().unwrap();
            assert_eq!(backend.headers()[reqwest::header::AUTHORIZATION], "Bearer session-home");
            // Without a session the call goes out bare and the server says 401.
            state.auth.forget_session("http://localhost:3200").await.unwrap();
            let bare = state.request(super::ProxyService::Gateway, &dest, "GET", "/v1/rooms", None, false).await.unwrap().build().unwrap();
            assert!(!bare.headers().contains_key(reqwest::header::AUTHORIZATION));
        });
    }

    #[test]
    fn a_target_that_is_not_a_saved_server_is_refused() {
        let state = super::ApiState::new().unwrap();
        with_servers(&state);
        for target in ["s3", "http://evil.example.test", "", "LOCAL", "../s1"] {
            assert_eq!(state.destination(Some(target)).err().as_deref(), Some("Bu sunucu kayıtlı değil"), "{target:?}");
        }
        // A server removed from the list is refused at once.
        state.set_servers(crate::connection_store::Store::default());
        assert!(state.destination(Some("s1")).is_err());
        assert!(state.destination(None).is_ok());
    }

    #[test]
    fn a_servers_401_ends_only_that_servers_session() {
        tokio::runtime::Builder::new_current_thread().enable_all().build().unwrap().block_on(async {
            let mut state = super::ApiState::new().unwrap();
            state.set_backend_url(super::DEFAULT_BACKEND_URL);
            state.gateway_token.set(None).unwrap();
            state.auth = crate::auth::tests::memory_auth_for("http://localhost:3200", Some("session-one"));
            state.auth.save("http://127.0.0.1:3300", "session-two".into()).await.unwrap();
            state.auth.save(super::DEFAULT_BACKEND_URL, "session-home".into()).await.unwrap();
            with_servers(&state);
            let s1 = state.destination(Some("s1")).unwrap();
            // The session cache holds all three at once.
            for backend in ["http://localhost:3200", "http://127.0.0.1:3300", super::DEFAULT_BACKEND_URL] {
                assert!(state.auth.token(backend).await.unwrap().is_some());
            }
            // This Mac's gateway sent no session token: nothing to expire.
            assert!(matches!(super::session_service(super::ProxyService::Gateway, &None), super::ProxyService::Gateway));
            let local = state.destination(None).unwrap();
            state.observe_response(super::session_service(super::ProxyService::Gateway, &None), &local, 401, None).await;
            assert!(state.auth.token(super::DEFAULT_BACKEND_URL).await.unwrap().is_some());
            // A server's gateway rode on its session: its 401 is that session's expiry.
            let sent = Some("session-one".to_owned());
            assert!(matches!(super::session_service(super::ProxyService::Gateway, &sent), super::ProxyService::Backend));
            state.observe_response(super::session_service(super::ProxyService::Gateway, &sent), &s1, 401, sent.as_deref()).await;
            assert!(state.auth.token("http://localhost:3200").await.unwrap().is_none());
            assert_eq!(state.auth.token("http://127.0.0.1:3300").await.unwrap().as_deref(), Some("session-two"));
            assert_eq!(state.auth.token(super::DEFAULT_BACKEND_URL).await.unwrap().as_deref(), Some("session-home"));
        });
    }

    #[test]
    fn durable_reattach_uses_streaming_get_without_request_timeout() {
        tokio::runtime::Builder::new_current_thread().enable_all().build().unwrap().block_on(async {
            let state = super::ApiState::new().unwrap();
            state.gateway_token.set(None).unwrap();
            let local = state.destination(None).unwrap();
            let request = state.request(super::ProxyService::Gateway, &local, "GET",
                "/v1/chat/turns/turn-fixture/events?after=42", None, true)
                .await.unwrap().build().unwrap();
            assert_eq!(request.method(), reqwest::Method::GET);
            assert_eq!(request.url().path(), "/v1/chat/turns/turn-fixture/events");
            assert_eq!(request.url().query(), Some("after=42"));
            assert!(request.timeout().is_none());
            assert!(request.body().is_none());
        });
    }

    #[test]
    fn accepts_local_paths() {
        for path in ["/", "/projects", "/v1/chat?after=42", "/a/.../b", "/a?x=.."] {
            assert!(validate_path(path).is_ok(), "{path}");
        }
    }

    #[test]
    fn accepts_head_requests_for_attachment_status_checks() {
        assert_eq!(parse_method("HEAD").unwrap(), reqwest::Method::HEAD);
    }

    #[test]
    fn rejects_unsafe_paths() {
        for path in [
            "",
            "projects",
            "//evil.test/x",
            "/http://evil",
            "/a\\b",
            "/a/../b",
            "/a/..#fragment",
            "/a\n",
        ] {
            assert!(validate_path(path).is_err(), "{path}");
        }
    }

    #[test]
    fn joins_multibyte_chunks_and_flushes_last_line() {
        let mut buffer = Vec::new();
        assert!(split_lines(&mut buffer, &[b' ', 0xc3], false)
            .unwrap()
            .is_empty());
        assert_eq!(
            split_lines(&mut buffer, &[0xa7, b'\n', 0xf0, 0x9f], false).unwrap(),
            ["ç"]
        );
        assert!(split_lines(&mut buffer, &[0x98, 0x80], false)
            .unwrap()
            .is_empty());
        assert_eq!(split_lines(&mut buffer, &[], true).unwrap(), ["😀"]);
        assert!(buffer.is_empty());
    }
}
