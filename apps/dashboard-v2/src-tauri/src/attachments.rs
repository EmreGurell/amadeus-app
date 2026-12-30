use std::{
    ffi::OsStr,
    fs::{self, File, OpenOptions},
    io::Write,
    path::{Path, PathBuf},
    sync::Mutex,
    time::{Duration, SystemTime},
};

use serde::Serialize;
use tauri::{ipc::{InvokeBody, Request}, AppHandle, Manager, State};
use tauri_plugin_opener::OpenerExt;

#[cfg(unix)]
use std::os::unix::fs::{OpenOptionsExt, PermissionsExt};

use crate::api::{ApiState, AttachmentResponse, AttachmentUploadError};

const MAX_ATTACHMENT_BYTES: usize = 20 * 1024 * 1024;
const MAX_TEMP_ATTACHMENT_NAME_BYTES: usize = 128;
const OPEN_ATTACHMENT_DIRECTORY_NAME: &str = "attachments-open";
const OPEN_ATTACHMENT_RETENTION: Duration = Duration::from_secs(24 * 60 * 60);
const MAX_OPEN_ATTACHMENT_CACHE_BYTES: u64 = 100 * 1024 * 1024;
const ATTACHMENT_ID_BYTES: usize = 32;

// Cleanup and creation must be serialized so concurrent opens cannot leave duplicate copies.
static OPEN_ATTACHMENT_CACHE_LOCK: Mutex<()> = Mutex::new(());

#[derive(Serialize)]
pub(crate) struct AttachmentApiResponse {
    status: u16,
    body: String,
}

#[derive(Serialize)]
pub(crate) struct AttachmentOpenResult {
    status: u16,
    path: Option<String>,
    message: Option<String>,
}

#[tauri::command]
pub(crate) async fn attachment_upload(
    state: State<'_, ApiState>,
    request: Request<'_>,
) -> Result<AttachmentApiResponse, AttachmentUploadError> {
    let bytes = raw_body(&request).map_err(AttachmentUploadError::local)?;
    if bytes.len() > MAX_ATTACHMENT_BYTES {
        return Err(AttachmentUploadError::local("Dosya 20 MB sınırını aşıyor"));
    }
    let content_type = request_header(&request, "content-type").map_err(AttachmentUploadError::local)?;
    let content_disposition = request_header(&request, "content-disposition").map_err(AttachmentUploadError::local)?;
    let target = optional_header(&request, "x-amadeus-target").map_err(AttachmentUploadError::local)?;
    let response = state.attachment_upload_request(target, bytes, content_type, content_disposition).await?;
    if !(200..300).contains(&response.status) {
        return Err(AttachmentUploadError::http(response.status, format_gateway_error(response.status, &response.body)));
    }
    Ok(AttachmentApiResponse { status: response.status, body: String::from_utf8_lossy(&response.body).into_owned() })
}

#[tauri::command]
pub(crate) async fn attachment_delete(state: State<'_, ApiState>, id: String, target: Option<String>) -> Result<(), String> {
    if !valid_attachment_id(&id) { return Err("Geçersiz ek kimliği".into()); }
    let response = state.attachment_request(target.as_deref(), "DELETE", &format!("/v1/attachments/{id}"), None, None, None).await?;
    if (200..300).contains(&response.status) { return Ok(()); }
    Err(format_gateway_error(response.status, &response.body))
}

#[tauri::command]
pub(crate) async fn attachment_open(
    app: AppHandle, state: State<'_, ApiState>, id: String, name: String, target: Option<String>,
) -> Result<AttachmentOpenResult, String> {
    let response = fetch_attachment(&state, target.as_deref(), &id).await?;
    if response.status != 200 {
        return Ok(open_error(response));
    }
    if response.body.len() > MAX_ATTACHMENT_BYTES { return Err("İndirilen ek 20 MB sınırını aşıyor".into()); }
    let cache_directory = app.path().app_cache_dir()
        .map_err(|error| format!("Ek önbellek dizini bulunamadı: {error}"))?
        .join(OPEN_ATTACHMENT_DIRECTORY_NAME);
    let path = write_temporary_attachment(&cache_directory, &id, &name, &response.body)?;
    if let Err(error) = app.opener().open_path(path.to_string_lossy().into_owned(), None::<String>) {
        if let Err(cleanup_error) = remove_cache_file(&path) {
            return Err(format!("Ek açılamadı: {error}; geçici dosya silinemedi: {cleanup_error}"));
        }
        return Err(format!("Ek açılamadı: {error}"));
    }
    Ok(AttachmentOpenResult { status: 200, path: None, message: None })
}

#[tauri::command]
pub(crate) async fn attachment_status(state: State<'_, ApiState>, id: String, target: Option<String>) -> Result<AttachmentOpenResult, String> {
    let response = check_attachment_status(&state, target.as_deref(), &id).await?;
    Ok(if response.status == 200 {
        AttachmentOpenResult { status: 200, path: None, message: None }
    } else { open_error(response) })
}

async fn check_attachment_status(state: &ApiState, target: Option<&str>, id: &str) -> Result<AttachmentResponse, String> {
    let (method, path) = attachment_status_request(id)?;
    state.attachment_request(target, &method, &path, None, None, None).await
}

fn attachment_status_request(id: &str) -> Result<(&'static str, String), String> {
    if !valid_attachment_id(id) { return Err("Geçersiz ek kimliği".into()); }
    Ok(("HEAD", format!("/v1/attachments/{id}")))
}

async fn fetch_attachment(state: &ApiState, target: Option<&str>, id: &str) -> Result<AttachmentResponse, String> {
    if !valid_attachment_id(id) { return Err("Geçersiz ek kimliği".into()); }
    state.attachment_request(target, "GET", &format!("/v1/attachments/{id}"), None, None, None).await
}

fn open_error(response: AttachmentResponse) -> AttachmentOpenResult {
    AttachmentOpenResult { status: response.status, path: None,
        message: Some(format_gateway_error(response.status, &response.body)) }
}

fn format_gateway_error(status: u16, body: &[u8]) -> String {
    let raw = String::from_utf8_lossy(body);
    let message = serde_json::from_str::<serde_json::Value>(&raw).ok()
        .and_then(|value| value.get("error").and_then(serde_json::Value::as_str).map(str::to_owned))
        .unwrap_or_else(|| raw.trim().to_owned());
    format!("HTTP {status}: {message}")
}

fn raw_body<'a>(request: &'a Request<'_>) -> Result<&'a [u8], String> {
    match request.body() {
        InvokeBody::Raw(bytes) => Ok(bytes.as_slice()),
        InvokeBody::Json(_) => Err("Yükleme isteği ham dosya baytı içermelidir".into()),
    }
}

/// A header that may be absent; present but not text is an error.
fn optional_header<'a>(request: &'a Request<'_>, name: &str) -> Result<Option<&'a str>, String> {
    let Some(value) = request.headers().get(name) else { return Ok(None) };
    let value = std::str::from_utf8(value.as_bytes()).map_err(|_| format!("{name} başlığı UTF-8 değil"))?;
    if !valid_target(value) { return Err(format!("{name} başlığı geçersiz")); }
    Ok(Some(value))
}

fn request_header<'a>(request: &'a Request<'_>, name: &str) -> Result<&'a str, String> {
    let value = request.headers().get(name).ok_or_else(|| format!("{name} başlığı eksik"))?;
    std::str::from_utf8(value.as_bytes()).map_err(|_| format!("{name} başlığı UTF-8 değil"))
}

fn safe_attachment_name(name: &str) -> String {
    let base = name.rsplit(['/', '\\']).next().unwrap_or_default();
    let safe: String = base.chars().filter(|character| !character.is_control()).collect();
    if safe.is_empty() || safe == "." || safe == ".." { return "attachment".into(); }
    if safe.len() <= MAX_TEMP_ATTACHMENT_NAME_BYTES { return safe; }
    let extension_start = safe.rfind('.').filter(|index| *index > 0);
    let extension = extension_start.map(|index| &safe[index..]).unwrap_or_default();
    if extension.len() >= MAX_TEMP_ATTACHMENT_NAME_BYTES { return truncate_utf8(&safe, MAX_TEMP_ATTACHMENT_NAME_BYTES).to_owned(); }
    let stem = extension_start.map(|index| &safe[..index]).unwrap_or(&safe);
    format!("{}{}", truncate_utf8(stem, MAX_TEMP_ATTACHMENT_NAME_BYTES - extension.len()), extension)
}

fn truncate_utf8(value: &str, max_bytes: usize) -> &str {
    let mut end = 0;
    for (index, character) in value.char_indices() {
        let next = index + character.len_utf8();
        if next > max_bytes { break; }
        end = next;
    }
    &value[..end]
}

fn write_temporary_attachment(
    directory: &Path,
    id: &str,
    name: &str,
    bytes: &[u8],
) -> Result<PathBuf, String> {
    if !valid_attachment_id(id) { return Err("Geçersiz ek kimliği".into()); }
    let _guard = OPEN_ATTACHMENT_CACHE_LOCK.lock()
        .map_err(|_| "Ek önbellek kilidi kullanılamıyor".to_owned())?;
    ensure_private_attachment_directory(directory)?;
    let now = SystemTime::now();
    cleanup_attachment_cache_at(directory, now, 0)?;
    if let Some(path) = find_cached_attachment(directory, id)? {
        return Ok(path);
    }

    cleanup_attachment_cache_at(directory, now, bytes.len() as u64)?;
    let path = directory.join(format!("{id}-{}", safe_attachment_name(name)));
    let mut options = OpenOptions::new();
    options.write(true).create_new(true);
    #[cfg(unix)]
    options.mode(0o600);
    let mut file = options.open(&path)
        .map_err(|error| format!("Geçici ek dosyası oluşturulamadı: {error}"))?;
    let write_result = file.write_all(bytes).and_then(|()| set_private_attachment_file_permissions(&file));
    if let Err(error) = write_result {
        drop(file);
        if let Err(cleanup_error) = remove_cache_file(&path) {
            return Err(format!("Geçici ek dosyası yazılamadı: {error}; kısmi dosya silinemedi: {cleanup_error}"));
        }
        return Err(format!("Geçici ek dosyası yazılamadı: {error}"));
    }
    Ok(path)
}

fn ensure_private_attachment_directory(directory: &Path) -> Result<(), String> {
    let parent = directory.parent().ok_or_else(|| "Ek önbellek dizininin üst yolu yok".to_owned())?;
    fs::create_dir_all(parent).map_err(|error| format!("Ek önbellek dizini oluşturulamadı: {error}"))?;
    match fs::create_dir(directory) {
        Ok(()) => {}
        Err(error) if error.kind() == std::io::ErrorKind::AlreadyExists => {}
        Err(error) => return Err(format!("Ek önbellek dizini oluşturulamadı: {error}")),
    }
    let metadata = fs::symlink_metadata(directory)
        .map_err(|error| format!("Ek önbellek dizini okunamadı: {error}"))?;
    if !metadata.file_type().is_dir() {
        return Err("Ek önbellek yolu bir dizin değil".into());
    }
    #[cfg(unix)]
    {
        let mut permissions = metadata.permissions();
        permissions.set_mode(0o700);
        fs::set_permissions(directory, permissions)
            .map_err(|error| format!("Ek önbellek dizini özel yapılamadı: {error}"))?;
    }
    Ok(())
}

fn find_cached_attachment(directory: &Path, id: &str) -> Result<Option<PathBuf>, String> {
    let prefix = format!("{id}-");
    let mut matches = cached_attachment_entries(directory)?
        .into_iter()
        .filter(|entry| entry.path.file_name().and_then(OsStr::to_str)
            .is_some_and(|name| name.starts_with(&prefix)))
        .collect::<Vec<_>>();
    matches.sort_by(|left, right| right.modified.cmp(&left.modified));
    let Some(newest) = matches.first() else { return Ok(None); };
    let path = newest.path.clone();
    for duplicate in matches.iter().skip(1) {
        remove_cache_file(&duplicate.path)
            .map_err(|error| format!("Yinelenen ek kopyası silinemedi: {error}"))?;
    }
    if newest.size > MAX_ATTACHMENT_BYTES as u64 {
        remove_cache_file(&path).map_err(|error| format!("Geçersiz ek kopyası silinemedi: {error}"))?;
        return Ok(None);
    }
    if let Err(error) = set_cached_attachment_permissions(&path) {
        if let Err(cleanup_error) = remove_cache_file(&path) {
            return Err(format!("Ek dosyasının izinleri korunamadı: {error}; dosya silinemedi: {cleanup_error}"));
        }
        return Err(format!("Ek dosyasının izinleri korunamadı: {error}"));
    }
    Ok(Some(path))
}

#[derive(Clone)]
struct CachedAttachmentEntry {
    path: PathBuf,
    modified: SystemTime,
    size: u64,
}

fn cached_attachment_entries(directory: &Path) -> Result<Vec<CachedAttachmentEntry>, String> {
    let entries = fs::read_dir(directory).map_err(|error| format!("Ek önbelleği okunamadı: {error}"))?;
    let mut cached = Vec::new();
    for entry in entries {
        let entry = entry.map_err(|error| format!("Ek önbellek girdisi okunamadı: {error}"))?;
        if !is_cached_attachment_name(&entry.file_name()) { continue; }
        let file_type = entry.file_type().map_err(|error| format!("Ek dosyası türü okunamadı: {error}"))?;
        if !file_type.is_file() { continue; }
        let metadata = entry.metadata().map_err(|error| format!("Ek dosyası bilgisi okunamadı: {error}"))?;
        cached.push(CachedAttachmentEntry {
            path: entry.path(),
            modified: metadata.modified().map_err(|error| format!("Ek dosyası zamanı okunamadı: {error}"))?,
            size: metadata.len(),
        });
    }
    Ok(cached)
}

fn is_cached_attachment_name(name: &OsStr) -> bool {
    let Some(name) = name.to_str() else { return false; };
    let Some(id) = name.get(..ATTACHMENT_ID_BYTES) else { return false; };
    name.as_bytes().get(ATTACHMENT_ID_BYTES) == Some(&b'-')
        && name.len() > ATTACHMENT_ID_BYTES + 1
        && valid_attachment_id(id)
}

fn cleanup_attachment_cache_at(
    directory: &Path,
    now: SystemTime,
    reserved_bytes: u64,
) -> Result<usize, String> {
    cleanup_attachment_cache_with_limits(
        directory,
        now,
        OPEN_ATTACHMENT_RETENTION,
        MAX_OPEN_ATTACHMENT_CACHE_BYTES,
        reserved_bytes,
    )
}

fn cleanup_attachment_cache_with_limits(
    directory: &Path,
    now: SystemTime,
    retention: Duration,
    max_bytes: u64,
    reserved_bytes: u64,
) -> Result<usize, String> {
    let entries = cached_attachment_entries(directory)?;
    let mut retained = Vec::with_capacity(entries.len());
    let mut removed = 0;
    for entry in entries {
        let stale = now.duration_since(entry.modified).is_ok_and(|age| age > retention);
        if stale {
            remove_cache_file(&entry.path)
                .map_err(|error| format!("Eski ek kopyası silinemedi: {error}"))?;
            removed += 1;
        } else {
            retained.push(entry);
        }
    }
    let mut total_bytes = retained.iter().map(|entry| entry.size).sum::<u64>();
    let allowed_bytes = max_bytes.saturating_sub(reserved_bytes);
    retained.sort_by_key(|entry| entry.modified);
    for entry in retained {
        if total_bytes <= allowed_bytes { break; }
        remove_cache_file(&entry.path)
            .map_err(|error| format!("Ek önbelleği boyut sınırına indirilemedi: {error}"))?;
        total_bytes = total_bytes.saturating_sub(entry.size);
        removed += 1;
    }
    Ok(removed)
}

fn remove_cache_file(path: &Path) -> std::io::Result<()> {
    match fs::remove_file(path) {
        Ok(()) => Ok(()),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(()),
        Err(error) => Err(error),
    }
}

fn set_cached_attachment_permissions(path: &Path) -> std::io::Result<()> {
    #[cfg(unix)]
    {
        let mut permissions = fs::metadata(path)?.permissions();
        permissions.set_mode(0o600);
        fs::set_permissions(path, permissions)?;
    }
    #[cfg(not(unix))]
    let _ = path;
    Ok(())
}

fn set_private_attachment_file_permissions(file: &File) -> std::io::Result<()> {
    #[cfg(unix)]
    {
        let mut permissions = file.metadata()?.permissions();
        permissions.set_mode(0o600);
        file.set_permissions(permissions)?;
    }
    #[cfg(not(unix))]
    let _ = file;
    Ok(())
}

pub(crate) fn valid_attachment_id(id: &str) -> bool {
    id.len() == 32 && id.bytes().all(|byte| byte.is_ascii_alphanumeric() || byte == b'-' || byte == b'_')
}

fn attachment_id_in_path(uri: &tauri::http::Uri) -> Option<&str> {
    let authority = uri.authority()?.as_str();
    if authority != "localhost" && authority != "amadeus-attachment.localhost" { return None; }
    let id = uri.path().strip_prefix('/')?;
    if id.contains('/') || !valid_attachment_id(id) { return None; }
    Some(id)
}

/// The attachment id and, if the page named one, the server whose gateway
/// holds it (`?target=<server id>`). Any other query is refused.
fn attachment_from_uri(uri: &tauri::http::Uri) -> Option<(&str, Option<&str>)> {
    let id = attachment_id_in_path(uri)?;
    match uri.query() {
        None => Some((id, None)),
        Some(query) => query.strip_prefix("target=").filter(|target| valid_target(target)).map(|target| (id, Some(target))),
    }
}

// A server id, or "local" (both short lowercase letters and digits).
fn valid_target(target: &str) -> bool {
    crate::connection_store::valid_server_id(target)
}

// Where the app's own pages come from. WebView2 has no schemes of an app's own, so Tauri serves them as a website there.
const TAURI_PACKAGE_ORIGIN: &str = if cfg!(windows) { "http://tauri.localhost" } else { "tauri://localhost" };

fn dev_server_origin() -> Option<String> {
    let config = serde_json::from_str::<serde_json::Value>(include_str!("../tauri.conf.json")).ok()?;
    let dev_url = config.get("build")?.get("devUrl")?.as_str()?;
    let uri = dev_url.parse::<tauri::http::Uri>().ok()?;
    Some(format!("{}://{}", uri.scheme_str()?, uri.authority()?.as_str()))
}

fn allowed_app_origin(origin: Option<&tauri::http::HeaderValue>) -> Option<String> {
    let origin = origin?.to_str().ok()?;
    if origin == TAURI_PACKAGE_ORIGIN || dev_server_origin().as_deref() == Some(origin) {
        Some(origin.to_owned())
    } else {
        None
    }
}

fn add_cors_headers(
    builder: tauri::http::response::Builder,
    origin: Option<&str>,
) -> tauri::http::response::Builder {
    let Some(origin) = origin else { return builder; };
    builder.header("Access-Control-Allow-Origin", origin).header("Vary", "Origin")
}

pub(crate) async fn protocol_response(
    state: &ApiState,
    request: tauri::http::Request<Vec<u8>>,
) -> tauri::http::Response<Vec<u8>> {
    let allowed_origin = allowed_app_origin(request.headers().get("Origin"));
    let Some((id, target)) = attachment_from_uri(request.uri()) else {
        return protocol_error(400, allowed_origin.as_deref());
    };
    if request.method() != tauri::http::Method::GET {
        return protocol_error(405, allowed_origin.as_deref());
    }
    let Ok(response) = fetch_attachment(state, target, id).await else {
        return protocol_error(502, allowed_origin.as_deref());
    };
    let mut builder = tauri::http::Response::builder().status(response.status)
        .header("Cache-Control", "no-store").header("X-Content-Type-Options", "nosniff");
    if let Some(content_type) = response.content_type { builder = builder.header("Content-Type", content_type); }
    add_cors_headers(builder, allowed_origin.as_deref()).body(response.body)
        .unwrap_or_else(|_| protocol_error(502, allowed_origin.as_deref()))
}

fn protocol_error(status: u16, origin: Option<&str>) -> tauri::http::Response<Vec<u8>> {
    add_cors_headers(tauri::http::Response::builder().status(status).header("Cache-Control", "no-store"), origin)
        .body(Vec::new()).unwrap_or_else(|_| tauri::http::Response::new(Vec::new()))
}

#[cfg(test)]
mod tests {
    use super::{
        attachment_from_uri, attachment_status_request, cleanup_attachment_cache_with_limits,
        allowed_app_origin, is_cached_attachment_name, protocol_error,
        safe_attachment_name, valid_attachment_id,
        write_temporary_attachment, ATTACHMENT_ID_BYTES, OPEN_ATTACHMENT_RETENTION,
    };
    use std::{
        ffi::OsStr,
        fs,
        path::{Path, PathBuf},
        sync::atomic::{AtomicU64, Ordering},
        time::{Duration, SystemTime},
    };

    struct TestCacheDirectory(PathBuf);

    impl TestCacheDirectory {
        fn new() -> Self {
            static NEXT_ID: AtomicU64 = AtomicU64::new(0);
            let path = std::env::temp_dir().join(format!(
                "amadeus-attachment-test-{}-{}",
                std::process::id(),
                NEXT_ID.fetch_add(1, Ordering::Relaxed),
            ));
            let _ = fs::remove_dir_all(&path);
            Self(path)
        }

        fn path(&self) -> &Path {
            &self.0
        }
    }

    impl Drop for TestCacheDirectory {
        fn drop(&mut self) {
            let _ = fs::remove_dir_all(&self.0);
        }
    }

    #[test]
    fn attachment_uri_accepts_only_one_opaque_id_segment() {
        let valid = "0123456789abcdefghijklmnopqrstuv";
        assert!(valid_attachment_id(valid));
        for uri in [format!("amadeus-attachment://localhost/{valid}"),
            format!("amadeus-attachment://localhost/{valid}/extra"),
            format!("amadeus-attachment://localhost/{valid}?path=/tmp"),
            format!("amadeus-attachment://evil/{valid}")] {
            let parsed: tauri::http::Uri = uri.parse().unwrap();
            assert_eq!(attachment_from_uri(&parsed).map(|(id, _)| id), if uri.ends_with(valid) && uri.contains("//localhost/") { Some(valid) } else { None });
        }
        // As the page on Windows writes it.
        let windows: tauri::http::Uri = format!("http://amadeus-attachment.localhost/{valid}?target=srv1").parse().unwrap();
        assert_eq!(attachment_from_uri(&windows), Some((valid, Some("srv1"))));
        assert!(!valid_attachment_id("../../etc/passwd"));
    }

    #[test]
    fn attachment_protocol_reflects_only_known_app_origins() {
        let package = if cfg!(windows) { "http://tauri.localhost" } else { "tauri://localhost" };
        for origin in [package, "http://localhost:1420"] {
            let request = tauri::http::Request::builder()
                .header("Origin", origin)
                .body(Vec::<u8>::new())
                .unwrap();
            let allowed_origin = allowed_app_origin(request.headers().get("Origin"));
            let response = protocol_error(400, allowed_origin.as_deref());

            assert_eq!(response.headers().get("Access-Control-Allow-Origin").unwrap(), origin);
            assert_eq!(response.headers().get("Vary").unwrap(), "Origin");
        }

        let request = tauri::http::Request::builder()
            .header("Origin", "https://foreign.example")
            .body(Vec::<u8>::new())
            .unwrap();
        let allowed_origin = allowed_app_origin(request.headers().get("Origin"));
        let response = protocol_error(400, allowed_origin.as_deref());

        assert!(response.headers().get("Access-Control-Allow-Origin").is_none());
        assert!(response.headers().get("Vary").is_none());
    }

    #[test]
    fn temporary_attachment_names_keep_unicode_and_drop_path_components() {
        assert_eq!(safe_attachment_name("../../çekim.png"), "çekim.png");
        assert_eq!(safe_attachment_name("résumé.png"), "résumé.png");
    }

    #[test]
    fn attachment_status_builds_a_head_request_without_a_body() {
        const ID: &str = "0123456789abcdefghijklmnopqrstuv";
        let (method, path) = attachment_status_request(ID).unwrap();

        assert_eq!(method, "HEAD");
        assert_eq!(path, format!("/v1/attachments/{ID}"));
    }

    #[test]
    fn repeated_open_for_same_id_reuses_one_copy() {
        let directory = TestCacheDirectory::new();
        let id = "0123456789abcdefghijklmnopqrstuv";
        let first = write_temporary_attachment(directory.path(), id, "report.pdf", b"content").unwrap();
        let second = write_temporary_attachment(directory.path(), id, "report.pdf", b"new content").unwrap();
        let cached_files = fs::read_dir(directory.path()).unwrap().count();

        assert_eq!(first, second);
        assert_eq!(cached_files, 1);
        assert_eq!(fs::read(first).unwrap(), b"content");
    }

    #[cfg(unix)]
    #[test]
    fn attachment_cache_directory_and_file_are_private() {
        use std::os::unix::fs::PermissionsExt;

        let directory = TestCacheDirectory::new();
        let file = write_temporary_attachment(
            directory.path(),
            "0123456789abcdefghijklmnopqrstuv",
            "report.pdf",
            b"content",
        ).unwrap();

        assert_eq!(fs::metadata(directory.path()).unwrap().permissions().mode() & 0o777, 0o700);
        assert_eq!(fs::metadata(file).unwrap().permissions().mode() & 0o777, 0o600);
    }

    #[test]
    fn cleanup_removes_files_older_than_retention() {
        let directory = TestCacheDirectory::new();
        let file = write_temporary_attachment(
            directory.path(),
            "0123456789abcdefghijklmnopqrstuv",
            "old.txt",
            b"old",
        ).unwrap();
        let now = SystemTime::now() + OPEN_ATTACHMENT_RETENTION + Duration::from_secs(1);
        let removed = cleanup_attachment_cache_with_limits(
            directory.path(), now, OPEN_ATTACHMENT_RETENTION, 1024, 0,
        ).unwrap();

        assert_eq!(removed, 1);
        assert!(!file.exists());
    }

    #[test]
    fn cleanup_keeps_total_cache_size_within_limit() {
        let directory = TestCacheDirectory::new();
        for (id, name) in [
            ("0123456789abcdefghijklmnopqrstuv", "one.txt"),
            ("1123456789abcdefghijklmnopqrstuv", "two.txt"),
            ("2123456789abcdefghijklmnopqrstuv", "three.txt"),
        ] {
            write_temporary_attachment(directory.path(), id, name, b"four").unwrap();
        }
        let removed = cleanup_attachment_cache_with_limits(
            directory.path(), SystemTime::now(), Duration::from_secs(60), 8, 0,
        ).unwrap();
        let remaining_bytes = fs::read_dir(directory.path()).unwrap()
            .filter_map(Result::ok)
            .filter(|entry| is_cached_attachment_name(&entry.file_name()))
            .map(|entry| entry.metadata().unwrap().len())
            .sum::<u64>();

        assert!(removed >= 1);
        assert!(remaining_bytes <= 8);
    }

    #[test]
    fn cache_cleanup_only_matches_generated_attachment_names() {
        assert!(is_cached_attachment_name(OsStr::new(&format!(
            "{}-file.pdf", "a".repeat(ATTACHMENT_ID_BYTES),
        ))));
        assert!(!is_cached_attachment_name(OsStr::new("not-an-attachment.txt")));
    }
}
