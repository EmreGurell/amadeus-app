//! Opt-in dev probe; no product code imports this harness.
use crate::browser::{allowed_url, child, document_url};
use serde::Deserialize;
use serde_json::{json, Value};
use std::{io::Write, path::PathBuf};
use tauri::{AppHandle, LogicalSize, Manager, Url, Webview};
static PREVIEWS: std::sync::OnceLock<std::sync::Mutex<std::collections::HashSet<String>>> =
    std::sync::OnceLock::new();
#[derive(Deserialize)]
#[serde(tag = "action", rename_all = "camelCase")]
pub enum Request {
    Snapshot { tab: u32 },
    ProbeConfig,
    ProbeCheckpoint { name: String },
    ProbeWrite { results: Value },
    ProbeDownloads,
    ProbePreviewCleanup,
    ProbeWindowSize,
    ProbeResize { width: f64, height: f64 },
    ProbeFixture { tab: u32, step: String },
}

#[tauri::command]
pub async fn preview_browser_spike(
    app: AppHandle,
    webview: Webview,
    request: Request,
) -> Result<Value, String> {
    if webview.label() != "main" || webview.window().label() != "main" {
        return Err("Probe yalnız ana webview içindir.".into());
    }
    probe_config()?;
    match request {
        Request::Snapshot { tab } => {
            let view = child(&app, tab).ok();
            let (url, x, y, width, height, hidden) = if let Some(view) = view {
                let scale = webview
                    .window()
                    .scale_factor()
                    .map_err(|_| "Ölçek okunamadı.")?;
                let position = view
                    .position()
                    .map_err(|_| "Konum okunamadı.")?
                    .to_logical::<f64>(scale);
                let size = view
                    .size()
                    .map_err(|_| "Boyut okunamadı.")?
                    .to_logical::<f64>(scale);
                let url = document_url(&view).await?.to_string();
                #[cfg(target_os = "macos")]
                let hidden = {
                    let (tx, rx) = tokio::sync::oneshot::channel();
                    view.with_webview(move |native| {
                        let hidden: bool = unsafe {
                            objc2::msg_send![
                                native.inner() as *mut objc2::runtime::AnyObject,
                                isHidden
                            ]
                        };
                        let _ = tx.send(hidden);
                    })
                    .map_err(|_| "Görünürlük okunamadı.")?;
                    rx.await.map_err(|_| "Görünürlük okunamadı.")?
                };
                #[cfg(not(target_os = "macos"))]
                let hidden = false;
                (url, position.x, position.y, size.width, size.height, hidden)
            } else {
                (String::new(), 0.0, 0.0, 0.0, 0.0, true)
            };
            Ok(json!({
                "url": url, "host": Url::parse(&url).ok().and_then(|u| u.host_str().map(str::to_owned)),
                "count": app.webviews().keys().filter(|label| label.starts_with("browser-")).count(),
                "legacyMainAvailable": app.get_webview_window("main").is_some(),
                "hidden": hidden, "x": x, "y": y, "width": width, "height": height,
            }))
        }
        Request::ProbeConfig => {
            let (path, url) = probe_config()?;
            *PREVIEWS.get_or_init(Default::default).lock().unwrap() = app
                .webviews()
                .keys()
                .filter(|label| label.starts_with("preview-"))
                .cloned()
                .collect();
            // Exact suffix is <output>.checkpoints, regardless of the output extension.
            std::fs::write(checkpoint_path(&path), b"")
                .map_err(|_| "Probe checkpoint başlatılamadı.")?;
            Ok(json!({"url": url.as_str()}))
        }
        Request::ProbeCheckpoint { name } => {
            write_checkpoint(&name)?;
            Ok(json!(true))
        }
        Request::ProbeWrite { results } => {
            let (path, _) = probe_config()?;
            if !valid_results(&results) {
                return Err("Probe sonucu yalnız boolean/sayı olabilir.".into());
            }
            let bytes =
                serde_json::to_vec_pretty(&results).map_err(|_| "Probe sonucu kodlanamadı.")?;
            std::fs::write(path, bytes).map_err(|_| "Probe sonucu yazılamadı.")?;
            Ok(json!(true))
        }
        Request::ProbePreviewCleanup => {
            let before = PREVIEWS.get_or_init(Default::default).lock().unwrap();
            for (label, view) in app.webviews() {
                if label.starts_with("preview-") && !before.contains(&label) {
                    view.window()
                        .close()
                        .map_err(|_| "Probe pencere temizliği başarısız.")?;
                }
            }
            Ok(json!(true))
        }
        Request::ProbeDownloads => {
            probe_config()?;
            // Never serialize filenames. An unavailable listing is distinct from zero.
            let count = app
                .path()
                .download_dir()
                .ok()
                .and_then(|path| std::fs::read_dir(path).ok())
                .and_then(|entries| entries.collect::<Result<Vec<_>, _>>().ok())
                .map(|entries| entries.len() as i64)
                .unwrap_or(-1);
            Ok(json!(count))
        }
        Request::ProbeWindowSize => {
            probe_config()?;
            let window = webview.window();
            let scale = window.scale_factor().map_err(|_| "Ölçek okunamadı.")?;
            let size = window
                .inner_size()
                .map_err(|_| "Boyut okunamadı.")?
                .to_logical::<f64>(scale);
            Ok(json!({"width": size.width, "height": size.height}))
        }
        Request::ProbeResize { width, height } => {
            probe_config()?;
            if !width.is_finite()
                || !height.is_finite()
                || !(320.0..=10000.0).contains(&width)
                || !(240.0..=10000.0).contains(&height)
            {
                return Err("Probe pencere boyutu geçersiz.".into());
            }
            webview
                .window()
                .set_size(LogicalSize::new(width, height))
                .map_err(|_| "Probe pencere boyutu uygulanamadı.")?;
            Ok(json!(true))
        }
        Request::ProbeFixture { tab, step } => {
            let (_, fixture) = probe_config()?;
            let view = child(&app, tab)?;
            if document_url(&view).await?.origin() != fixture.origin() {
                return Err("Probe yalnız yerel fixture üzerinde çalışır.".into());
            }
            let script = fixture_script(&step).ok_or("Bilinmeyen fixture adımı.")?;
            view.eval(script).map_err(|_| "Fixture adımı çalışmadı.")?;
            Ok(json!(true))
        }
    }
}
#[cfg(debug_assertions)]
pub fn with_probe_bootstrap(builder: tauri::Builder<tauri::Wry>) -> tauri::Builder<tauri::Wry> {
    builder.on_page_load(|webview, payload| {
        if webview.label() == "main"
            && matches!(payload.event(), tauri::webview::PageLoadEvent::Finished)
            && probe_enabled()
        {
            // Dev source import is absent from the normal frontend bundle.
            let _ = webview.eval("import('/src/lib/browser-spike-probe-entry.ts').then(m => m.start()).catch(() => {})");
        }
    })
}

// All probe I/O is feature-local and disabled in release, even with the env set.
pub fn probe_enabled() -> bool {
    probe_config().is_ok()
}
fn probe_config() -> Result<(PathBuf, Url), String> {
    if !cfg!(debug_assertions) {
        return Err("Probe yalnız dev build içindir.".into());
    }
    let path = std::env::var_os("AMADEUS_BROWSER_SPIKE_PROBE")
        .map(PathBuf::from)
        .filter(|p| p.is_absolute())
        .ok_or("Probe etkin değil.")?;
    let url = std::env::var("AMADEUS_BROWSER_SPIKE_URL")
        .unwrap_or_else(|_| "http://localhost:8765/page".into());
    let url = allowed_url(&url)?;
    if !matches!(url.host_str(), Some("localhost" | "127.0.0.1" | "[::1]")) {
        return Err("Probe yalnız loopback fixture kabul eder.".into());
    }
    Ok((path, url))
}
fn checkpoint_path(path: &std::path::Path) -> PathBuf {
    let mut name = path.as_os_str().to_os_string();
    name.push(".checkpoints");
    PathBuf::from(name)
}
fn valid_results(value: &Value) -> bool {
    value
        .as_object()
        .map(|map| {
            !map.is_empty()
                && map
                    .values()
                    .all(|v| v.is_boolean() || v.as_f64().is_some_and(f64::is_finite))
        })
        .unwrap_or(false)
}
fn write_checkpoint(name: &str) -> Result<(), String> {
    if !matches!(
        name,
        "child-visible"
            | "overlay-on"
            | "overlay-on-child-shown"
            | "native-menu-open"
            | "two-tabs"
            | "after-resize"
            | "disposed"
    ) {
        return Err("Bilinmeyen checkpoint.".into());
    }
    let (path, _) = probe_config()?;
    let at = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map_err(|_| "Saat okunamadı.")?
        .as_millis() as u64;
    let line = serde_json::to_string(&json!({"checkpoint": name, "at": at}))
        .map_err(|_| "Checkpoint kodlanamadı.")?;
    let mut file = std::fs::OpenOptions::new()
        .create(true)
        .append(true)
        .open(checkpoint_path(&path))
        .map_err(|_| "Checkpoint açılamadı.")?;
    writeln!(file, "{line}").map_err(|_| "Checkpoint yazılamadı.".into())
}
fn fixture_script(step: &str) -> Option<&'static str> {
    Some(match step {
        "link" => "window.spikeFixture.step('link')",
        "redirect" => "window.spikeFixture.step('redirect')",
        "spa" => "window.spikeFixture.step('spa')",
        "popup" => "window.spikeFixture.step('popup')",
        "download" => "window.spikeFixture.step('download')",
        "file" => "window.spikeFixture.step('file')",
        "tauri" => "window.spikeFixture.step('tauri')",
        "custom" => "window.spikeFixture.step('custom')",
        "storage-set" => "window.spikeFixture.step('storage-set')",
        _ => return None,
    })
}
pub fn prepare_probe_menu(
    app: &AppHandle,
    menu: &tauri::menu::Menu<tauri::Wry>,
) -> Result<(), String> {
    write_checkpoint("native-menu-open")?;
    #[cfg(target_os = "macos")]
    {
        let menu = menu.clone();
        let (tx, rx) = std::sync::mpsc::channel();
        app.run_on_main_thread(move || {
            use objc2::{msg_send, runtime::AnyObject, sel};
            use objc2_foundation::{NSArray, NSRunLoopCommonModes, NSDefaultRunLoopMode};
            use objc2_app_kit::NSEventTrackingRunLoopMode;
            // Resolve the popup directly. Installing and then reading the app
            // menu introduces an asynchronous replacement race.
            fn native_menu(menu: &impl tauri::menu::ContextMenu) -> *mut AnyObject {
                menu.inner_context().ns_menu().cast()
            }
            let native = native_menu(&menu);
            let valid = if native.is_null() { false } else {
                let count: isize = unsafe { msg_send![native, numberOfItems] };
                count == 3
            };
            if valid {
                unsafe {
                    let modes = NSArray::from_slice(&[
                        NSRunLoopCommonModes, NSEventTrackingRunLoopMode, NSDefaultRunLoopMode,
                    ]);
                    let _: () = msg_send![native, performSelector: sel!(cancelTrackingWithoutAnimation),
                        withObject: std::ptr::null::<AnyObject>(), afterDelay: 4.2f64, inModes: &*modes];
                }
            }
            let _ = tx.send(valid);
        }).map_err(|_| "Probe menü zamanlayıcısı kurulamadı.")?;
        if !rx
            .recv_timeout(std::time::Duration::from_secs(2))
            .map_err(|_| "Probe menü zamanlayıcısı kurulamadı.")?
        {
            return Err("Probe menü öğeleri doğrulanamadı.".into());
        }
    }
    #[cfg(not(target_os = "macos"))]
    let _ = (app, menu);
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn probe_report_never_accepts_remote_strings_or_nested_payloads() {
        assert!(valid_results(&json!({"ok": true, "count": 2, "p95": 2.5})));
        for invalid in [
            json!({"value": "private"}),
            json!({"value": null}),
            json!({"value": {"ok": true}}),
            json!({"value": [1]}),
            json!({}),
        ] {
            assert!(!valid_results(&invalid));
        }
        assert!(fixture_script("link").is_some());
        assert!(fixture_script("arbitrary-script").is_none());
        assert_eq!(
            checkpoint_path(std::path::Path::new("/tmp/report.data")),
            PathBuf::from("/tmp/report.data.checkpoints")
        );
    }
}
