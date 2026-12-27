#[cfg(target_os = "macos")]
use objc2_app_kit::{NSAutoresizingMaskOptions, NSWindow};
#[cfg(target_os = "macos")]
use objc2_foundation::{NSPoint, NSRect, NSSize};
use serde::{Deserialize, Serialize};
use serde_json::Value;
use tauri::{AppHandle, Emitter, Manager, State, Webview, WebviewWindow, Window};
#[cfg(not(target_os = "macos"))]
use tauri::{LogicalPosition, LogicalSize};
use tauri_plugin_global_shortcut::{Code, GlobalShortcutExt, Modifiers, Shortcut};

const QUICK_CHAT_LABEL: &str = "quick-chat";
const QUICK_CHAT_WIDTH: f64 = 720.0;
const QUICK_CHAT_INITIAL_HEIGHT: f64 = 180.0;
const QUICK_CHAT_MIN_HEIGHT: f64 = 140.0;
const QUICK_CHAT_MAX_HEIGHT: f64 = 640.0;
const QUICK_CHAT_VERTICAL_PADDING: f64 = 12.0;
const SHORTCUT_ERROR: &str = "Kısayol başka bir uygulama tarafından kullanılıyor";

#[derive(Clone, Debug, Default, Deserialize, Serialize, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct QuickChatStatus {
    pub enabled: bool,
    pub registered: bool,
    pub error: Option<String>,
}

#[derive(Default)]
pub struct QuickChatState {
    status: std::sync::Mutex<QuickChatStatus>,
}

impl QuickChatState {
    fn read(&self) -> QuickChatStatus {
        self.status
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .clone()
    }

    fn write(&self, status: QuickChatStatus) -> QuickChatStatus {
        let mut current = self
            .status
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        *current = status.clone();
        status
    }
}

fn status_after_change(enabled: bool, registered_before: bool, succeeded: bool) -> QuickChatStatus {
    if succeeded {
        QuickChatStatus {
            enabled,
            registered: enabled,
            error: None,
        }
    } else if enabled {
        QuickChatStatus {
            enabled: true,
            registered: false,
            error: Some(SHORTCUT_ERROR.to_owned()),
        }
    } else {
        QuickChatStatus {
            enabled: false,
            registered: registered_before,
            error: Some("Kısayol devre dışı bırakılamadı".into()),
        }
    }
}

#[derive(Clone, Debug, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct QuickChatSubmission {
    pub text: String,
    pub target: Value,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub approval_mode: Option<String>,
    #[serde(default)]
    pub live_voice: bool,
}

fn shortcut() -> Shortcut {
    Shortcut::new(Some(Modifiers::ALT), Code::Space)
}

fn defer_toggle_action(
    schedule: impl FnOnce(Box<dyn FnOnce() + Send + 'static>),
    action: impl FnOnce() + Send + 'static,
) {
    schedule(Box::new(action));
}

pub fn schedule_toggle(app: &AppHandle) {
    let app = app.clone();
    defer_toggle_action(
        |action| {
            tauri::async_runtime::spawn(async move { action() });
        },
        move || {
            #[cfg(target_os = "macos")]
            {
                let main_app = app.clone();
                if let Err(error) = app.run_on_main_thread(move || {
                    if let Err(error) = toggle(&main_app) {
                        eprintln!("Quick Chat penceresi açılamadı: {error}");
                    }
                }) {
                    eprintln!("Quick Chat ana iş parçacığına aktarılamadı: {error}");
                }
            }
            #[cfg(not(target_os = "macos"))]
            if let Err(error) = toggle(&app) {
                eprintln!("Quick Chat penceresi açılamadı: {error}");
            }
        },
    );
}

pub(super) fn handle_window_destroyed(
    label: &str,
    close_quick_chat: impl FnOnce(),
    unregister_shortcut: impl FnOnce(),
) {
    if label != "main" {
        return;
    }
    unregister_shortcut();
    close_quick_chat();
}

pub fn set_enabled(app: &AppHandle, state: &QuickChatState, enabled: bool) -> QuickChatStatus {
    let current = state.read();
    if enabled && current.enabled && current.registered {
        return current;
    }
    if enabled && current.registered {
        return state.write(QuickChatStatus {
            enabled: true,
            registered: true,
            error: None,
        });
    }
    if !enabled && !current.registered {
        return state.write(QuickChatStatus::default());
    }

    let result = if enabled {
        app.global_shortcut().register(shortcut())
    } else {
        app.global_shortcut().unregister(shortcut())
    };
    state.write(status_after_change(
        enabled,
        current.registered,
        result.is_ok(),
    ))
}

#[tauri::command]
pub fn quick_chat_status(state: State<'_, QuickChatState>) -> QuickChatStatus {
    state.read()
}

#[tauri::command]
pub fn quick_chat_set_enabled(
    app: AppHandle,
    state: State<'_, QuickChatState>,
    enabled: bool,
) -> QuickChatStatus {
    set_enabled(&app, &state, enabled)
}

pub fn toggle(app: &AppHandle) -> Result<(), String> {
    if !app.state::<QuickChatState>().read().enabled {
        return Ok(());
    }
    let window = match app.get_webview_window(QUICK_CHAT_LABEL) {
        Some(window) => window,
        None => create_window(app)?,
    };
    if window.is_visible().map_err(|error| error.to_string())? {
        hide_window(app, &window.as_ref().window())
    } else {
        window.show().map_err(|error| error.to_string())?;
        window
            .emit("quick-chat-shown", ())
            .map_err(|error| error.to_string())?;
        window.set_focus().map_err(|error| error.to_string())
    }
}

fn show_main_window(app: &AppHandle) -> Result<Window, String> {
    let main = app
        .get_window("main")
        .ok_or("Ana pencere bulunamadı")?;
    main.unminimize().map_err(|error| error.to_string())?;
    main.show().map_err(|error| error.to_string())?;
    Ok(main)
}

fn create_window(app: &AppHandle) -> Result<WebviewWindow, String> {
    let mut builder = tauri::WebviewWindowBuilder::new(
        app,
        QUICK_CHAT_LABEL,
        tauri::WebviewUrl::App("index.html".into()),
    )
    .title("Amadeus Hızlı Sohbet")
    .scroll_bar_style(crate::scroll_bars::style())
    .initialization_script(
        "if (window.location.hash !== '#quick-chat') window.location.hash = '#quick-chat';",
    )
    .inner_size(QUICK_CHAT_WIDTH, QUICK_CHAT_INITIAL_HEIGHT)
    .decorations(false)
    .transparent(true)
    .always_on_top(true)
    .skip_taskbar(true)
    .resizable(false)
    .visible(false);

    if let Some((x, y)) = window_position(app, QUICK_CHAT_INITIAL_HEIGHT) {
        builder = builder.position(x, y);
    } else {
        builder = builder.center();
    }

    #[cfg(target_os = "macos")]
    {
        builder = builder.visible_on_all_workspaces(true);
    }

    let window = builder.build().map_err(|error| error.to_string())?;
    #[cfg(target_os = "macos")]
    configure_quick_chat_webview(&window.as_ref().window())?;

    let event_app = app.clone();
    window.on_window_event(move |event| {
        if matches!(event, tauri::WindowEvent::Focused(false)) {
            if let Some(window) = event_app.get_webview_window(QUICK_CHAT_LABEL) {
                if let Err(error) = hide_window(&event_app, &window.as_ref().window()) {
                    eprintln!("Quick Chat penceresi gizlenemedi: {error}");
                }
            }
        }
    });
    Ok(window)
}

async fn create_window_for_command(app: &AppHandle) -> Result<WebviewWindow, String> {
    #[cfg(target_os = "macos")]
    {
        let app = app.clone();
        let (sender, receiver) = tokio::sync::oneshot::channel();
        let main_app = app.clone();
        app.run_on_main_thread(move || {
            let _ = sender.send(create_window(&main_app));
        })
        .map_err(|error| error.to_string())?;
        receiver.await.map_err(|error| {
            format!("Hızlı sohbet penceresi oluşturma görevi tamamlanamadı: {error}")
        })?
    }
    #[cfg(not(target_os = "macos"))]
    {
        create_window(app)
    }
}

fn window_position(app: &AppHandle, height: f64) -> Option<(f64, f64)> {
    let monitor = app
        .get_window("main")
        .and_then(|window| window.current_monitor().ok().flatten())
        .or_else(|| app.primary_monitor().ok().flatten())?;
    let scale = monitor.scale_factor();
    let origin = monitor.position();
    let size = monitor.size();
    let width = size.width as f64 / scale;
    let screen_height = size.height as f64 / scale;
    let x = origin.x as f64 / scale + (width - QUICK_CHAT_WIDTH) / 2.0;
    let bottom = (screen_height * 0.78 + QUICK_CHAT_INITIAL_HEIGHT / 2.0)
        .min(screen_height - QUICK_CHAT_VERTICAL_PADDING);
    let y = origin.y as f64 / scale + bottom - height;
    Some((x, y))
}

#[cfg(any(not(target_os = "macos"), test))]
fn resized_window_y(current_y: f64, current_height: f64, next_height: f64) -> f64 {
    current_y + current_height - next_height
}

#[cfg(any(target_os = "macos", test))]
#[derive(Clone, Copy, Debug, PartialEq)]
struct AppKitWindowFrame {
    x: f64,
    y: f64,
    width: f64,
    height: f64,
}

#[cfg(any(target_os = "macos", test))]
fn resized_appkit_frame(current: AppKitWindowFrame, next_height: f64) -> AppKitWindowFrame {
    // AppKit's frame origin is its lower-left corner, so keeping y fixed anchors the panel's bottom.
    AppKitWindowFrame {
        height: next_height,
        ..current
    }
}

#[cfg(any(target_os = "macos", test))]
#[derive(Clone, Copy, Debug, PartialEq)]
struct QuickChatWebviewFrame {
    x: f64,
    y: f64,
    width: f64,
    height: f64,
}

#[cfg(any(target_os = "macos", test))]
fn quick_chat_webview_frame(window: AppKitWindowFrame) -> QuickChatWebviewFrame {
    QuickChatWebviewFrame {
        x: 0.0,
        y: 0.0,
        width: window.width,
        height: QUICK_CHAT_MAX_HEIGHT,
    }
}

#[cfg(target_os = "macos")]
fn configure_quick_chat_webview(window: &Window) -> Result<(), String> {
    let native_window = window.ns_window().map_err(|error| error.to_string())?;
    if native_window.is_null() {
        return Err("Hızlı sohbet yerel penceresi bulunamadı".into());
    }
    let native_window: &NSWindow = unsafe { &*native_window.cast() };
    let content_view = native_window
        .contentView()
        .ok_or("Hızlı sohbet içerik görünümü bulunamadı")?;
    let webview = content_view
        .subviews()
        .firstObject()
        .ok_or("Hızlı sohbet webview görünümü bulunamadı")?;
    let content_frame = content_view.frame();
    let frame = quick_chat_webview_frame(AppKitWindowFrame {
        x: 0.0,
        y: 0.0,
        width: content_frame.size.width,
        height: content_frame.size.height,
    });

    // The unflipped content view keeps y=0 at the panel's bottom; only its top margin flexes.
    webview.setFrame(NSRect::new(
        NSPoint::new(frame.x, frame.y),
        NSSize::new(frame.width, frame.height),
    ));
    webview.setAutoresizingMask(
        NSAutoresizingMaskOptions::ViewWidthSizable | NSAutoresizingMaskOptions::ViewMaxYMargin,
    );
    Ok(())
}

fn hide_window(app: &AppHandle, window: &Window) -> Result<(), String> {
    app.state::<crate::voice::DictationState>()
        .shutdown_for_window(QUICK_CHAT_LABEL);
    let was_visible = window.is_visible().unwrap_or(true);
    window.hide().map_err(|error| error.to_string())?;
    if !was_visible {
        return Ok(());
    }
    window
        .emit("quick-chat-hidden", ())
        .map_err(|error| error.to_string())
}

fn is_valid_target(target: &Value) -> bool {
    match target.get("kind").and_then(Value::as_str) {
        Some("agent") => target
            .get("agent")
            .and_then(|agent| agent.get("id"))
            .and_then(Value::as_str)
            .is_some_and(|id| !id.trim().is_empty()),
        Some("brand") => target
            .get("brand")
            .and_then(Value::as_str)
            .is_some_and(|brand| !brand.trim().is_empty()),
        _ => false,
    }
}

fn is_valid_submission(submission: &QuickChatSubmission) -> bool {
    if submission.approval_mode.as_deref().is_some_and(|mode| !matches!(mode, "ask" | "auto_risky" | "full_auto")) {
        return false;
    }
    (!submission.text.trim().is_empty() || submission.live_voice)
        && is_valid_target(&submission.target)
}

#[tauri::command]
pub async fn quick_chat_hide(
    app: AppHandle,
    window: Webview,
    restore: Option<QuickChatSubmission>,
) -> Result<(), String> {
    if window.label() == "main" {
        let main = show_main_window(&app)?;
        if let Some(submission) = restore {
            if !is_valid_submission(&submission) {
                return Err("Hızlı sohbet taslağı geçersiz".into());
            }
            let quick_chat = match app.get_webview_window(QUICK_CHAT_LABEL) {
                Some(window) => window,
                None => create_window_for_command(&app).await?,
            };
            quick_chat.show().map_err(|error| error.to_string())?;
            quick_chat
                .emit("quick-chat-shown", ())
                .map_err(|error| error.to_string())?;
            quick_chat
                .emit("quick-chat-restore", submission)
                .map_err(|error| error.to_string())?;
            return quick_chat.set_focus().map_err(|error| error.to_string());
        }
        if let Some(quick_chat) = app.get_webview_window(QUICK_CHAT_LABEL) {
            hide_window(&app, &quick_chat.as_ref().window())?;
        }
        return main.set_focus().map_err(|error| error.to_string());
    }
    if window.label() != QUICK_CHAT_LABEL || restore.is_some() {
        return Err("Hızlı sohbet yalnız kendi penceresini gizleyebilir".into());
    }
    hide_window(&app, &window.window())
}

fn resize_geometry(window: &Window, height: f64) -> Result<(f64, f64, f64, f64), String> {
    let position = window.outer_position().map_err(|error| error.to_string())?;
    let size = window.inner_size().map_err(|error| error.to_string())?;
    let monitor = window
        .current_monitor()
        .map_err(|error| error.to_string())?;
    let scale = match monitor.as_ref() {
        Some(monitor) => monitor.scale_factor(),
        None => window.scale_factor().map_err(|error| error.to_string())?,
    };
    let current_x = position.x as f64 / scale;
    let current_y = position.y as f64 / scale;
    let current_height = size.height as f64 / scale;
    let bottom_y = current_y + current_height;
    let max_height = monitor.as_ref().map_or(QUICK_CHAT_MAX_HEIGHT, |monitor| {
        let monitor_top = monitor.position().y as f64 / scale;
        (bottom_y - monitor_top - QUICK_CHAT_VERTICAL_PADDING)
            .max(QUICK_CHAT_MIN_HEIGHT)
            .min(QUICK_CHAT_MAX_HEIGHT)
    });
    let height = height.clamp(QUICK_CHAT_MIN_HEIGHT, max_height);
    Ok((current_x, current_y, current_height, height))
}

#[cfg(target_os = "macos")]
fn resize_macos_frame(window: &Window, height: f64) -> Result<(), String> {
    let (_, _, _, height) = resize_geometry(window, height)?;
    let native_window = window.ns_window().map_err(|error| error.to_string())?;
    if native_window.is_null() {
        return Err("Hızlı sohbet yerel penceresi bulunamadı".into());
    }
    let native_window: &NSWindow = unsafe { &*native_window.cast() };
    let frame = native_window.frame();
    let next = resized_appkit_frame(
        AppKitWindowFrame {
            x: frame.origin.x,
            y: frame.origin.y,
            width: frame.size.width,
            height: frame.size.height,
        },
        height,
    );
    native_window.setFrame_display(
        NSRect::new(
            NSPoint::new(next.x, next.y),
            NSSize::new(next.width, next.height),
        ),
        true,
    );
    configure_quick_chat_webview(window)?;
    Ok(())
}

#[tauri::command]
pub async fn quick_chat_resize(
    app: AppHandle,
    height: f64,
    window: Webview,
) -> Result<(), String> {
    if window.label() != QUICK_CHAT_LABEL {
        return Err("Hızlı sohbet yalnız kendi penceresini boyutlandırabilir".into());
    }
    #[cfg(target_os = "macos")]
    {
        let (sender, receiver) = tokio::sync::oneshot::channel();
        app.run_on_main_thread(move || {
            let _ = sender.send(resize_macos_frame(&window.window(), height));
        })
        .map_err(|error| error.to_string())?;
        receiver
            .await
            .map_err(|error| format!("Hızlı sohbet boyutlandırma görevi tamamlanamadı: {error}"))?
    }
    #[cfg(not(target_os = "macos"))]
    {
        let (current_x, current_y, current_height, height) = resize_geometry(&window.window(), height)?;
        window.window()
            .set_size(LogicalSize::new(QUICK_CHAT_WIDTH, height))
            .map_err(|error| error.to_string())?;
        window.window()
            .set_position(LogicalPosition::new(
                current_x,
                resized_window_y(current_y, current_height, height),
            ))
            .map_err(|error| error.to_string())?;
        let _ = app;
        Ok(())
    }
}

#[tauri::command]
pub fn quick_chat_submit(
    app: AppHandle,
    window: Webview,
    submission: QuickChatSubmission,
) -> Result<(), String> {
    if window.label() != QUICK_CHAT_LABEL {
        return Err("Hızlı sohbet gönderimi yalnız kendi penceresinden yapılabilir".into());
    }
    if !submission.live_voice && submission.text.trim().is_empty() {
        return Err("Gönderilecek mesaj boş".into());
    }
    if !is_valid_target(&submission.target) {
        return Err("Gönderim hedefi geçersiz".into());
    }
    if !is_valid_submission(&submission) {
        return Err("Geçersiz onay modu".into());
    }
    show_main_window(&app)?;
    // The frontend hides the panel after it accepts the submission; a blur hide would clear it too early.
    app.emit_to(tauri::EventTarget::webview("main"), "quick-chat-submit", submission)
        .map_err(|error| error.to_string())
}

#[cfg(test)]
mod tests {
    use super::{
        defer_toggle_action, handle_window_destroyed, is_valid_submission,
        quick_chat_webview_frame, resized_appkit_frame, resized_window_y, status_after_change,
        AppKitWindowFrame, QuickChatState, QuickChatStatus, QuickChatSubmission,
        QuickChatWebviewFrame, SHORTCUT_ERROR,
    };
    use serde_json::json;
    use std::cell::{Cell, RefCell};

    #[test]
    fn destroying_the_main_window_closes_quick_chat_and_unregisters_its_shortcut() {
        let actions = RefCell::new(Vec::new());

        handle_window_destroyed(
            "main",
            || actions.borrow_mut().push("close"),
            || actions.borrow_mut().push("unregister"),
        );

        assert_eq!(*actions.borrow(), ["unregister", "close"]);
    }

    #[test]
    fn destroying_another_window_does_not_close_quick_chat() {
        let quick_chat_closed = Cell::new(false);
        let shortcut_unregistered = Cell::new(false);

        handle_window_destroyed(
            "quick-chat",
            || quick_chat_closed.set(true),
            || shortcut_unregistered.set(true),
        );

        assert!(!quick_chat_closed.get());
        assert!(!shortcut_unregistered.get());
    }

    #[test]
    fn toggle_action_is_scheduled_after_the_shortcut_handler_returns() {
        use std::sync::{
            atomic::{AtomicBool, Ordering},
            Arc,
        };

        let invoked = Arc::new(AtomicBool::new(false));
        let action_invoked = Arc::clone(&invoked);
        let mut scheduled: Option<Box<dyn FnOnce() + Send>> = None;

        defer_toggle_action(
            |action| scheduled = Some(action),
            move || action_invoked.store(true, Ordering::SeqCst),
        );

        assert!(!invoked.load(Ordering::SeqCst));
        scheduled.expect("toggle action should be scheduled")();
        assert!(invoked.load(Ordering::SeqCst));
    }

    fn submission(text: &str, live_voice: bool) -> QuickChatSubmission {
        QuickChatSubmission {
            text: text.to_owned(),
            target: json!({ "kind": "brand", "brand": "codex" }),
            live_voice,
            approval_mode: None,
        }
    }

    #[test]
    fn status_starts_disabled_until_startup_registers_the_shortcut() {
        assert_eq!(QuickChatState::default().read(), QuickChatStatus::default());
    }

    #[test]
    fn failed_shortcut_registration_keeps_the_preference_enabled_and_reports_a_short_error() {
        let status = status_after_change(true, false, false);
        assert!(status.enabled);
        assert!(!status.registered);
        assert_eq!(status.error.as_deref(), Some(SHORTCUT_ERROR));
    }

    #[test]
    fn status_can_be_disabled_without_a_registration_error() {
        let status = status_after_change(false, true, true);
        assert!(!status.enabled);
        assert!(!status.registered);
        assert_eq!(status.error, None);
    }

    #[test]
    fn a_failed_unregister_stays_disabled_and_reports_the_unregister_failure() {
        let status = status_after_change(false, true, false);
        assert!(!status.enabled);
        assert!(status.registered);
        assert_eq!(
            status.error.as_deref(),
            Some("Kısayol devre dışı bırakılamadı")
        );
    }

    #[test]
    fn voice_only_submissions_can_be_restored_after_leave_is_rejected() {
        assert!(is_valid_submission(&submission("", true)));
    }

    #[test]
    fn empty_message_without_live_voice_is_not_a_valid_submission() {
        assert!(!is_valid_submission(&submission("", false)));
    }

    #[test]
    fn older_submission_payloads_default_live_voice_to_false() {
        let parsed: QuickChatSubmission = serde_json::from_value(json!({
            "text": "Draft",
            "target": { "kind": "brand", "brand": "codex" }
        }))
        .expect("legacy Quick Chat payload should deserialize");

        assert!(!parsed.live_voice);
    }

    #[test]
    fn resizing_preserves_the_window_bottom_edge() {
        let current_y = 280.0;
        let current_height = 180.0;
        let next_height = 520.0;
        let next_y = resized_window_y(current_y, current_height, next_height);

        assert_eq!(current_y + current_height, next_y + next_height);
        assert_eq!(next_y, -60.0);
    }

    #[test]
    fn resizing_an_appkit_frame_keeps_its_bottom_edge_in_top_left_screen_coordinates() {
        let screen_top = 900.0;
        let current = AppKitWindowFrame {
            x: 120.0,
            y: 200.0,
            width: 720.0,
            height: 180.0,
        };
        let current_top_left_y = screen_top - (current.y + current.height);
        let next = resized_appkit_frame(current, 520.0);
        let next_top_left_y = screen_top - (next.y + next.height);

        assert_eq!(next.y, current.y);
        assert_eq!(
            next_top_left_y,
            resized_window_y(current_top_left_y, current.height, next.height)
        );
        assert_eq!(
            next_top_left_y + next.height,
            current_top_left_y + current.height
        );
    }

    #[test]
    fn webview_frame_stays_expanded_for_a_compact_window() {
        let frame = quick_chat_webview_frame(AppKitWindowFrame {
            x: 120.0,
            y: 200.0,
            width: 720.0,
            height: 180.0,
        });

        assert_eq!(
            frame,
            QuickChatWebviewFrame {
                x: 0.0,
                y: 0.0,
                width: 720.0,
                height: 640.0,
            }
        );
    }
}

#[cfg(test)]
mod approval_mode_tests {
    use super::{is_valid_submission, QuickChatSubmission};
    use serde_json::json;

    #[test]
    fn handoff_preserves_and_validates_approval_mode() {
        for mode in ["ask", "auto_risky", "full_auto", "invalid"] {
            let payload = json!({"text":"hello","target":{"kind":"brand","brand":"codex"},"approvalMode":mode});
            let submission: QuickChatSubmission = serde_json::from_value(payload).unwrap();
            assert_eq!(is_valid_submission(&submission), mode != "invalid");
            assert_eq!(serde_json::to_value(submission).unwrap()["approvalMode"], mode);
        }
    }
}
