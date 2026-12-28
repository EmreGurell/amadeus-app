//! Native idle-only chat window ownership, seed handshake and lifecycle.
//! Callers are bound to their injected Webview label and registry lease.
//! Credentials remain in the shared Rust ApiState and never enter a window seed.
use crate::{
    chat_window_registry::{Action, Registry, MAIN, TRANSFER_TIMEOUT_MS},
    chat_window_seed::Seed,
};
use serde_json::{json, Value};
use std::sync::Mutex;
use tauri::{AppHandle, Emitter, Manager, State, Webview};
#[derive(Default)]
pub struct ChatWindowsState {
    pub registry: Mutex<Registry>,
}
fn now() -> u64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .unwrap_or_default()
        .as_millis() as u64
}
fn reply(action: Action) -> Value {
    match action {
        Action::Focus(label) => json!({"kind":"focus","label":label}),
        Action::Queued => json!({"kind":"queued"}),
        Action::FreezeSnapshot { scope, epoch } => {
            json!({"kind":"freezeSnapshot","scopeKey":scope,"epoch":epoch})
        }
        Action::OpenChild { label } => json!({"kind":"openChild","label":label}),
        Action::Committed {
            source,
            child,
            scope,
            transfer_id,
            epoch,
        } => {
            json!({"kind":"committed","source":source,"child":child,"scopeKey":scope,"transferId":transfer_id,"epoch":epoch})
        }
        Action::RolledBack => json!({"kind":"rolledBack"}),
        Action::HideUntilIdle => json!({"kind":"hideUntilIdle"}),
        Action::CloseSnapshot { scope, epoch } => {
            json!({"kind":"closeSnapshot","scopeKey":scope,"epoch":epoch})
        }
        Action::ReturnedToMain { scope, epoch } => {
            json!({"kind":"returnedToMain","scopeKey":scope,"epoch":epoch})
        }
    }
}
fn failure(error: crate::chat_window_registry::Error) -> String {
    format!("Sohbet penceresi işlemi reddedildi: {error:?}")
}
fn trusted_navigation(url: &tauri::Url) -> bool {
    (url.scheme() == "tauri" && url.host_str() == Some("localhost"))
        || (url.scheme() == "http" || url.scheme() == "https")
            && url.host_str() == Some("tauri.localhost")
        || cfg!(debug_assertions)
            && url.scheme() == "http"
            && url.host_str() == Some("localhost")
            && url.port() == Some(1420)
        // Asked for every frame, not only the window's own document: the frames of a page the model shows (H7.3d-2).
        // Such a document is always its parent's, so there is nowhere to go with it.
        || url.as_str() == "about:srcdoc"
}
#[cfg(test)]
mod tests {
    use super::trusted_navigation;

    // WebKit asks about every frame's navigations, also the app's own srcdoc frames (a page the model shows, H7.3d-2).
    #[test]
    fn lets_in_the_app_and_its_srcdoc_frames_only() {
        let trusted = |url: &str| trusted_navigation(&url.parse().unwrap());
        assert!(trusted("tauri://localhost/index.html"));
        assert!(trusted("about:srcdoc"));
        for url in [
            "about:blank",
            "about:srcdoc?x",
            "https://example.com/",
            "data:text/html,x",
            "amadeus-attachment://localhost/x",
            "file:///etc/hosts",
        ] {
            assert!(!trusted(url), "{url}");
        }
    }
}
fn focus(app: &AppHandle, label: &str) -> Result<(), String> {
    let window = match app.get_webview_window(label) {
        Some(window) => window,
        None if label == MAIN => {
            tauri::WebviewWindowBuilder::new(app, MAIN, tauri::WebviewUrl::App("index.html".into()))
                .title("Amadeus")
                .theme(Some(tauri::Theme::Dark))
                // The same on every window: WebView2 wants one value for all that share its data folder.
                .scroll_bar_style(crate::scroll_bars::style())
                .decorations(!cfg!(windows))
                .inner_size(1440.0, 980.0)
                .build()
                .inspect(|window| crate::top_edge_resizes(&window.as_ref().window()))
                .map_err(|_| "Ana pencere açılamadı")?
        }
        None => return Err("Sohbet penceresi bulunamadı".into()),
    };
    window.show().map_err(|_| "Pencere gösterilemedi")?;
    window
        .set_focus()
        .map_err(|_| "Pencere odaklanamadı".into())
}
#[tauri::command]
pub fn chat_window_register(
    app: AppHandle,
    window: Webview,
    state: State<'_, ChatWindowsState>,
    scope_key: String,
) -> Result<Value, String> {
    let mut r = state
        .registry
        .lock()
        .map_err(|_| "Pencere kilidi açılamadı")?;
    let action = r.register(window.label(), &scope_key).map_err(failure)?;
    let owner = r
        .owner(&scope_key)
        .map(|(label, epoch)| json!({"label":label,"epoch":epoch}));
    if let Action::Focus(label) = &action {
        if label != window.label() {
            focus(&app, label)?;
        }
    }
    Ok(json!({"action":reply(action),"owner":owner}))
}
#[tauri::command]
pub fn chat_window_activity_begin(
    window: Webview,
    state: State<'_, ChatWindowsState>,
    scope_key: String,
    epoch: u64,
    activity_id: String,
    continuation_of: Option<String>,
) -> Result<(), String> {
    let mut r = state
        .registry
        .lock()
        .map_err(|_| "Pencere kilidi açılamadı")?;
    match continuation_of {
        Some(parent) => {
            r.continue_activity(window.label(), &scope_key, epoch, &activity_id, &parent)
        }
        None => r.begin_activity(window.label(), &scope_key, epoch, &activity_id),
    }
    .map_err(failure)
}
#[tauri::command]
pub fn chat_window_activity_end(
    app: AppHandle,
    window: Webview,
    state: State<'_, ChatWindowsState>,
    scope_key: String,
    epoch: u64,
    activity_id: String,
) -> Result<Option<Value>, String> {
    let action = state
        .registry
        .lock()
        .map_err(|_| "Pencere kilidi açılamadı")?
        .end_activity(window.label(), &scope_key, epoch, &activity_id)
        .map_err(failure)?;
    let value = action.map(reply);
    if let Some(value) = &value {
        let _ = app.emit_to(window.label(), "chat-window-transition", value);
    }
    Ok(value)
}
#[tauri::command]
pub fn chat_window_request_detach(
    app: AppHandle,
    window: Webview,
    state: State<'_, ChatWindowsState>,
    scope_key: String,
) -> Result<Value, String> {
    let action = state
        .registry
        .lock()
        .map_err(|_| "Pencere kilidi açılamadı")?
        .request_detach(window.label(), &scope_key)
        .map_err(failure)?;
    if let Action::Focus(label) = &action {
        focus(&app, label)?;
    }
    Ok(reply(action))
}
#[tauri::command]
pub async fn chat_window_prepare(
    app: AppHandle,
    window: Webview,
    state: State<'_, ChatWindowsState>,
    scope_key: String,
    epoch: u64,
    transfer_id: String,
    seed: Seed,
) -> Result<Value, String> {
    if window.label() != MAIN {
        return Err("Taşıma yalnız ana pencereden başlatılabilir".into());
    }
    seed.validate(&scope_key)?;
    let bytes = crate::google_auth::random_bytes::<32>()?;
    let nonce = crate::google_auth::b64url_encode(&bytes);
    let label = format!(
        "chat-{}",
        crate::google_auth::b64url_encode(&crate::google_auth::random_bytes::<16>()?)
    );
    let serialized = serde_json::to_string(&seed).map_err(|_| "Taşıma verisi hazırlanamadı")?;
    let action = state
        .registry
        .lock()
        .map_err(|_| "Pencere kilidi açılamadı")?
        .prepare(
            MAIN,
            &scope_key,
            epoch,
            &transfer_id,
            &label,
            &nonce,
            serialized,
            now(),
        )
        .map_err(failure)?;
    // Label and random nonce ONLY. No chat text, IDs, file names, auth or server URL in navigation.
    let hash = format!("#chat-window?nonce={nonce}");
    let script = format!(
        "window.location.hash={};",
        serde_json::to_string(&hash).unwrap()
    );
    let create_app = app.clone();
    let create_label = label.clone();
    let (sender, receiver) = tokio::sync::oneshot::channel();
    let scheduled = app.run_on_main_thread(move || {
        let result = tauri::WebviewWindowBuilder::new(
            &create_app,
            &create_label,
            tauri::WebviewUrl::App("index.html".into()),
        )
        .title("Amadeus Chat")
        .theme(Some(tauri::Theme::Dark))
        .scroll_bar_style(crate::scroll_bars::style())
        .decorations(!cfg!(windows))
        .initialization_script(&script)
        .inner_size(900.0, 780.0)
        .min_inner_size(540.0, 480.0)
        .visible(false)
        .on_navigation(|url| trusted_navigation(url))
        .build()
        .map(|window| crate::top_edge_resizes(&window.as_ref().window()))
        .map_err(|_| "Sohbet penceresi oluşturulamadı".to_string());
        let _ = sender.send(result);
    });
    let created = if scheduled.is_err() {
        Err("Pencere görevi başlatılamadı".to_string())
    } else {
        receiver
            .await
            .unwrap_or_else(|_| Err("Pencere görevi tamamlanamadı".into()))
    };
    if created.is_err() {
        let _ = state
            .registry
            .lock()
            .map(|mut r| r.rollback(MAIN, &scope_key, epoch));
        return Err("Sohbet penceresi oluşturulamadı".into());
    }
    let timeout_app = app.clone();
    tauri::async_runtime::spawn(async move {
        tokio::time::sleep(std::time::Duration::from_millis(TRANSFER_TIMEOUT_MS)).await;
        let expired = timeout_app
            .state::<ChatWindowsState>()
            .registry
            .lock()
            .map(|mut r| r.expire(now()))
            .unwrap_or_default();
        for (scope, label) in expired {
            if let Some(child) = timeout_app.get_webview_window(&label) {
                let _ = child.destroy();
            }
            let _ = timeout_app.emit_to(
                MAIN,
                "chat-window-transition",
                json!({"kind":"rolledBack","scopeKey":scope}),
            );
        }
    });
    Ok(reply(action))
}
#[tauri::command]
pub fn chat_window_claim_seed(
    window: Webview,
    state: State<'_, ChatWindowsState>,
    nonce: String,
) -> Result<Seed, String> {
    let serialized = state
        .registry
        .lock()
        .map_err(|_| "Pencere kilidi açılamadı")?
        .claim_seed(window.label(), &nonce, now())
        .map_err(failure)?;
    serde_json::from_str(&serialized).map_err(|_| "Taşıma verisi okunamadı".into())
}
#[tauri::command]
pub fn chat_window_ready(
    app: AppHandle,
    window: Webview,
    state: State<'_, ChatWindowsState>,
    epoch: u64,
) -> Result<Value, String> {
    let action = state
        .registry
        .lock()
        .map_err(|_| "Pencere kilidi açılamadı")?
        .child_ready(window.label(), epoch, now())
        .map_err(failure)?;
    let value = reply(action);
    // Native registry is authoritative. Missed events never permit a stale-owner send.
    let _ = app.emit_to(MAIN, "chat-window-transition", &value);
    let _ = app.emit_to(window.label(), "chat-window-transition", &value);
    focus(&app, window.label())?;
    Ok(value)
}
#[tauri::command]
pub fn chat_window_rollback(
    app: AppHandle,
    window: Webview,
    state: State<'_, ChatWindowsState>,
    scope_key: String,
    epoch: u64,
) -> Result<Value, String> {
    let mut r = state
        .registry
        .lock()
        .map_err(|_| "Pencere kilidi açılamadı")?;
    let child = r.pending_child(&scope_key);
    let action = r
        .rollback(window.label(), &scope_key, epoch)
        .map_err(failure)?;
    drop(r);
    if let Some(label) = child {
        if let Some(child) = app.get_webview_window(&label) {
            let _ = child.destroy();
        }
    }
    Ok(reply(action))
}
#[tauri::command]
pub fn chat_window_may_recover(
    window: Webview,
    state: State<'_, ChatWindowsState>,
    scope_key: String,
) -> Result<bool, String> {
    Ok(state
        .registry
        .lock()
        .map_err(|_| "Pencere kilidi açılamadı")?
        .may_recover(window.label(), &scope_key))
}
#[tauri::command]
pub fn chat_window_close_request(
    app: AppHandle,
    window: Webview,
    state: State<'_, ChatWindowsState>,
    epoch: u64,
) -> Result<Value, String> {
    let action = state
        .registry
        .lock()
        .map_err(|_| "Pencere kilidi açılamadı")?
        .request_close(window.label(), epoch)
        .map_err(failure)?;
    if matches!(&action, Action::HideUntilIdle) {
        if let Some(child) = app.get_webview_window(window.label()) {
            let _ = child.hide();
        }
    }
    Ok(reply(action))
}
#[tauri::command]
pub async fn chat_window_close_commit(
    app: AppHandle,
    window: Webview,
    state: State<'_, ChatWindowsState>,
    epoch: u64,
    seed: Seed,
) -> Result<Value, String> {
    seed.validate(&seed.scope_key)?;
    // Ensure a surviving main window before the last child can be destroyed.
    if let Err(error) = ensure_main(&app).await {
        let _ = focus(&app, window.label());
        return Err(error);
    }
    let key = seed.scope_key.clone();
    // Cross-check seed scope against the caller-owned scope, not just internally consistent seed fields.
    let mut r = state
        .registry
        .lock()
        .map_err(|_| "Pencere kilidi açılamadı")?;
    if r.owner(&key) != Some((window.label(), epoch)) {
        return Err("Taşıma kapsamı bu pencereye ait değil".into());
    }
    let action = r
        .commit_close(
            window.label(),
            epoch,
            serde_json::to_string(&seed).map_err(|_| "Taşıma verisi hazırlanamadı")?,
        )
        .map_err(failure)?;
    drop(r);
    let value = reply(action);
    let _ = app.emit_to(MAIN, "chat-window-transition", &value);
    if let Some(child) = app.get_webview_window(window.label()) {
        let _ = child.destroy();
    }
    Ok(value)
}
#[tauri::command]
pub fn chat_window_claim_returned(
    window: Webview,
    state: State<'_, ChatWindowsState>,
    scope_key: String,
    epoch: u64,
) -> Result<Option<Seed>, String> {
    let seed = state
        .registry
        .lock()
        .map_err(|_| "Pencere kilidi açılamadı")?
        .claim_returned(window.label(), &scope_key, epoch)
        .map_err(failure)?;
    seed.map(|s| serde_json::from_str(&s).map_err(|_| "Taşıma verisi okunamadı".into()))
        .transpose()
}

#[tauri::command]
pub fn chat_window_promote(
    app: AppHandle,
    window: Webview,
    state: State<'_, ChatWindowsState>,
    from: String,
    to: String,
    epoch: u64,
) -> Result<(), String> {
    state
        .registry
        .lock()
        .map_err(|_| "Pencere kilidi açılamadı")?
        .promote(window.label(), &from, &to, epoch)
        .map_err(failure)?;
    let _ = app.emit_to(
        MAIN,
        "chat-window-transition",
        json!({"kind":"promoted","from":from,"to":to,"child":window.label(),"epoch":epoch}),
    );
    Ok(())
}
#[tauri::command]
pub fn chat_window_owner(
    window: Webview,
    state: State<'_, ChatWindowsState>,
    scope_key: String,
) -> Result<Value, String> {
    let r = state
        .registry
        .lock()
        .map_err(|_| "Pencere kilidi açılamadı")?;
    if window.label() != MAIN && r.child_scope(window.label()).is_none() {
        return Err("Geçersiz sohbet penceresi".into());
    }
    Ok(r.owner(&scope_key)
        .map(|(label, epoch)| json!({"label":label,"epoch":epoch}))
        .unwrap_or(json!({"label":MAIN,"epoch":0})))
}
#[tauri::command]
pub fn chat_window_returned_scopes(
    window: Webview,
    state: State<'_, ChatWindowsState>,
) -> Result<Value, String> {
    if window.label() != MAIN {
        return Err("İşlem yalnız ana pencere içindir".into());
    }
    Ok(json!(state
        .registry
        .lock()
        .map_err(|_| "Pencere kilidi açılamadı")?
        .returned_scopes()
        .into_iter()
        .map(|(scope, epoch)| json!({"scopeKey":scope,"epoch":epoch}))
        .collect::<Vec<_>>()))
}
async fn ensure_main(app: &AppHandle) -> Result<(), String> {
    if app.get_webview_window(MAIN).is_some() {
        return focus(app, MAIN);
    }
    let main_app = app.clone();
    let (sender, receiver) = tokio::sync::oneshot::channel();
    app.run_on_main_thread(move || {
        let _ = sender.send(focus(&main_app, MAIN));
    })
    .map_err(|_| "Ana pencere görevi başlatılamadı")?;
    receiver
        .await
        .map_err(|_| "Ana pencere görevi tamamlanamadı")?
}
pub fn intercept_close(app: &AppHandle, label: &str) -> bool {
    let state = app.state::<ChatWindowsState>();
    let mut r = match state.registry.lock() {
        Ok(r) => r,
        Err(_) => return label.starts_with("chat-"),
    };
    if label == MAIN && r.has_children() {
        drop(r);
        if let Some(window) = app.get_webview_window(MAIN) {
            let _ = window.hide();
        }
        return true;
    }
    let Some((scope, epoch)) = r.child_scope(label).map(|(s, e)| (s.to_owned(), e)) else {
        return false;
    };
    let action = match r.request_close(label, epoch) {
        Ok(action) => action,
        Err(_) => {
            let _ = r.rollback(MAIN, &scope, epoch);
            drop(r);
            let _ = app.emit_to(
                MAIN,
                "chat-window-transition",
                json!({"kind":"rolledBack","scopeKey":scope}),
            );
            return false;
        }
    };
    drop(r);
    if let Some(window) = app.get_webview_window(label) {
        let _ = window.hide();
    }
    let _ = app.emit_to(label, "chat-window-transition", reply(action));
    true
}

#[tauri::command]
pub fn chat_window_reset(
    app: AppHandle,
    window: Webview,
    state: State<'_, ChatWindowsState>,
) -> Result<(), String> {
    if window.label() != MAIN {
        return Err("Pencere sıfırlama yalnız ana pencere içindir".into());
    }
    let labels = state
        .registry
        .lock()
        .map_err(|_| "Pencere kilidi açılamadı")?
        .reset();
    for label in labels {
        if let Some(window) = app.get_webview_window(&label) {
            let _ = window.destroy();
        }
    }
    Ok(())
}

#[tauri::command]
pub fn chat_window_close_cancel(
    app: AppHandle,
    window: Webview,
    state: State<'_, ChatWindowsState>,
    epoch: u64,
) -> Result<(), String> {
    state
        .registry
        .lock()
        .map_err(|_| "Pencere kilidi açılamadı")?
        .cancel_close(window.label(), epoch)
        .map_err(failure)?;
    focus(&app, window.label())
}

#[tauri::command]
pub fn chat_window_ack_returned(
    window: Webview,
    state: State<'_, ChatWindowsState>,
    scope_key: String,
    epoch: u64,
) -> Result<(), String> {
    state
        .registry
        .lock()
        .map_err(|_| "Pencere kilidi açılamadı")?
        .acknowledge_returned(window.label(), &scope_key, epoch)
        .map_err(failure)
}
