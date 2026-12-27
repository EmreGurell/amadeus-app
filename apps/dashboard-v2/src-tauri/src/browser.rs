//! Native, unprivileged browser children hosted by the main window.
use crate::preview::is_preview_navigation;
use serde::Deserialize;
use serde_json::{json, Value};
use tauri::{
    AppHandle, Emitter, EventTarget, LogicalPosition, LogicalSize, Manager, Rect, Url, Webview,
};
#[derive(Default)]
pub struct BrowserState(
    pub std::sync::Mutex<std::collections::HashMap<u32, u64>>,
    pub std::sync::Mutex<std::collections::HashSet<u32>>,
);
#[derive(Clone, Copy, Deserialize)]
pub struct Bounds {
    x: f64,
    y: f64,
    width: f64,
    height: f64,
}

impl Bounds {
    fn clamped(self, width: f64, height: f64) -> Result<Rect, String> {
        if ![self.x, self.y, self.width, self.height, width, height]
            .iter()
            .all(|value| value.is_finite())
            || self.width <= 0.0
            || self.height <= 0.0
        {
            return Err("Geçersiz tarayıcı geometrisi.".into());
        }
        let left = self.x.max(0.0);
        let top = self.y.max(0.0);
        let right = (self.x + self.width).min(width);
        let bottom = (self.y + self.height).min(height);
        if right <= left || bottom <= top {
            return Err("Tarayıcı alanı pencere dışında.".into());
        }
        Ok(Rect {
            position: LogicalPosition::new(left, top).into(),
            size: LogicalSize::new(right - left, bottom - top).into(),
        })
    }
}

#[derive(Deserialize)]
#[serde(tag = "action", rename_all = "camelCase")]
pub enum Request {
    Create {
        tab: u32,
        generation: u64,
        url: String,
        rect: Bounds,
    },
    Layout {
        tab: u32,
        rect: Bounds,
        visible: bool,
    },
    Navigate {
        tab: u32,
        url: String,
    },
    Back {
        tab: u32,
    },
    Forward {
        tab: u32,
    },
    Reload {
        tab: u32,
    },
    Focus {
        tab: u32,
    },
    Close {
        tab: u32,
    },
    Menu {
        tab: u32,
        anchor: Bounds,
        // The three items in the app's language; Turkish without them.
        labels: Option<[String; 3]>,
    },

    Reset,
}
pub(crate) fn allowed_url(input: &str) -> Result<Url, String> {
    Url::parse(input)
        .ok()
        .filter(is_preview_navigation)
        .ok_or_else(|| {
            "Yalnız kullanıcı bilgisi içermeyen http/https adresleri kullanılabilir.".into()
        })
}

pub(crate) fn child(app: &AppHandle, tab: u32) -> Result<Webview, String> {
    app.get_webview(&format!("browser-{tab}"))
        .filter(|view| view.window().label() == "main")
        .ok_or_else(|| "Tarayıcı sekmesi bulunamadı.".into())
}

// Read the current main-frame document, including pushState/replaceState/hash
// updates. A platform URL getter can still describe the previous/provisional
// navigation; it must not be the source of truth for the address bar.
pub(crate) async fn document_url(view: &Webview) -> Result<Url, String> {
    let (tx, rx) = tokio::sync::oneshot::channel();
    let tx = std::sync::Mutex::new(Some(tx));
    view.eval_with_callback("window.location.href", move |value| {
        if let Some(tx) = tx.lock().unwrap().take() {
            let _ = tx.send(value);
        }
    })
    .map_err(|_| "Sayfa adresi okunamadı.")?;
    let value = tokio::time::timeout(std::time::Duration::from_secs(2), rx)
        .await
        .map_err(|_| "Sayfa adresi okunamadı.")?
        .map_err(|_| "Sayfa adresi okunamadı.")?;
    document_url_result(&value)
}

fn document_url_result(value: &str) -> Result<Url, String> {
    let value: String = serde_json::from_str(value).map_err(|_| "Sayfa adresi okunamadı.")?;
    allowed_url(&value)
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct DocumentState {
    url: String,
    ready_state: String,
}
impl DocumentState {
    fn parse(value: &str) -> Result<Self, String> {
        let state: Self = serde_json::from_str(value).map_err(|_| "Sayfa durumu okunamadı.")?;
        allowed_url(&state.url)?;
        Ok(state)
    }
}
// Native Started/Finished are the only source of document loading. Polling
// completes ready URL changes (hash/SPA/BFCache) without inventing a load start.
#[derive(Default)]
struct ObservedDocument(Option<String>);
impl ObservedDocument {
    fn observe(&mut self, state: &DocumentState) -> bool {
        if state.ready_state != "complete" || self.0.as_deref() == Some(&state.url) {
            return false;
        }
        self.0 = Some(state.url.clone());
        true
    }
}
fn page_load_event(
    tab: u32,
    generation: u64,
    event: tauri::webview::PageLoadEvent,
    url: &Url,
) -> Value {
    let loading = matches!(event, tauri::webview::PageLoadEvent::Started);
    let mut payload =
        json!({"tab": tab, "generation": generation, "kind": "load", "loading": loading});
    // Started can refer to a provisional address; only publish committed URLs.
    if !loading && is_preview_navigation(url) {
        payload["url"] = json!(url.as_str());
    }
    payload
}
async fn document_state(view: &Webview) -> Result<DocumentState, String> {
    let (tx, rx) = tokio::sync::oneshot::channel();
    let tx = std::sync::Mutex::new(Some(tx));
    view.eval_with_callback(
        "({url: window.location.href, readyState: document.readyState})",
        move |value| {
            if let Some(tx) = tx.lock().unwrap().take() {
                let _ = tx.send(value);
            }
        },
    )
    .map_err(|_| "Sayfa durumu okunamadı.")?;
    let value = tokio::time::timeout(std::time::Duration::from_secs(2), rx)
        .await
        .map_err(|_| "Sayfa durumu okunamadı.")?
        .map_err(|_| "Sayfa durumu okunamadı.")?;
    DocumentState::parse(&value)
}

fn emit(app: &AppHandle, payload: Value) {
    // Never broadcast remote URLs/titles to other webviews, and never log them.
    let _ = app.emit_to(EventTarget::webview("main"), "native-browser", payload);
}

fn current_rect(main: &Webview, rect: Bounds) -> Result<Rect, String> {
    let window = main.window();
    let scale = window.scale_factor().map_err(|_| "Ölçek okunamadı.")?;
    let size = window
        .inner_size()
        .map_err(|_| "Boyut okunamadı.")?
        .to_logical::<f64>(scale);
    rect.clamped(size.width, size.height)
}

// Async commands run off the UI thread: add_child synchronously waits for the
// main-thread builder. WebviewWindow cannot be injected once a child exists.
#[tauri::command]
pub async fn preview_browser(
    app: AppHandle,
    webview: Webview,
    request: Request,
) -> Result<Value, String> {
    if webview.label() != "main" || webview.window().label() != "main" {
        return Err("Tarayıcı yalnız ana uygulama webview'inden çağrılabilir.".into());
    }
    let operation = || -> tauri::Result<Value> { Ok(json!({ "ok": true })) };
    match request {
        Request::Create {
            tab,
            generation,
            url,
            rect,
        } => {
            let url = allowed_url(&url)?;
            let rect = current_rect(&webview, rect)?;
            if child(&app, tab).is_ok() {
                if app.state::<BrowserState>().0.lock().unwrap().get(&tab) == Some(&generation) {
                    return Ok(json!({"existing": true}));
                }
                return Err("Sekme nesli uyuşmuyor.".into());
            }
            if app
                .webviews()
                .keys()
                .filter(|label| label.starts_with("browser-"))
                .count()
                >= 8
            {
                return Err("Tarayıcı en fazla sekiz sekme açar.".into());
            }
            app.state::<BrowserState>()
                .0
                .lock()
                .unwrap()
                .insert(tab, generation);
            let nav_app = app.clone();
            let load_app = app.clone();
            let title_app = app.clone();
            let builder = tauri::webview::WebviewBuilder::new(
                format!("browser-{tab}"),
                tauri::WebviewUrl::External(url),
            )
            .incognito(true)
            .scroll_bar_style(crate::scroll_bars::style())
            .focused(false)
            .on_navigation(move |url| {
                let allowed = is_preview_navigation(url);
                // Wry also calls this policy for subframes and same-document
                // links. It cannot establish that the main document is loading.
                if !allowed {
                    emit(
                        &nav_app,
                        json!({"tab": tab, "generation": generation, "kind": "navigation-denied"}),
                    );
                }
                allowed
            })
            .on_new_window(|_, _| tauri::webview::NewWindowResponse::Deny)
            .on_download(|_, _| false)
            .on_page_load(move |_, payload| {
                // These callbacks describe main-frame document transitions,
                // unlike on_navigation's frame-agnostic policy notifications.
                emit(
                    &load_app,
                    page_load_event(tab, generation, payload.event(), payload.url()),
                );
            })
            .on_document_title_changed(move |_, title| {
                emit(
                    &title_app,
                    json!({"tab": tab, "generation": generation, "kind": "title", "title": title}),
                );
            });
            // WebviewBuilder has no visible(false). Create outside the clipped
            // content area, then hide before applying the real bounds.
            let view = webview
                .window()
                .add_child(builder, LogicalPosition::new(-10000.0, -10000.0), rect.size)
                .map_err(|_| "Child webview oluşturulamadı.")?;
            if view.hide().and_then(|_| view.set_bounds(rect)).is_err() {
                let _ = view.close();
                return Err("Child webview başlangıç geometrisi uygulanamadı.".into());
            }
            let poll_app = app.clone();
            tauri::async_runtime::spawn(async move {
                let mut observed = ObservedDocument::default();
                loop {
                    tokio::time::sleep(std::time::Duration::from_millis(750)).await;
                    if poll_app.state::<BrowserState>().0.lock().unwrap().get(&tab)
                        != Some(&generation)
                    {
                        break;
                    }
                    if !poll_app
                        .state::<BrowserState>()
                        .1
                        .lock()
                        .unwrap()
                        .contains(&tab)
                    {
                        continue;
                    }
                    let Ok(view) = child(&poll_app, tab) else {
                        break;
                    };
                    // Query the engine, including SPA/hash changes; no page IPC bridge.
                    if let Ok(state) = document_state(&view).await {
                        if poll_app.state::<BrowserState>().0.lock().unwrap().get(&tab)
                            != Some(&generation)
                        {
                            break;
                        }
                        if observed.observe(&state) {
                            emit(
                                &poll_app,
                                json!({"tab": tab, "generation": generation,
                                "kind": "url", "url": state.url, "loading": false}),
                            );
                        }
                    }
                }
            });
            Ok(json!({"created": true}))
        }
        Request::Layout { tab, rect, visible } => {
            let view = child(&app, tab)?;
            let start = std::time::Instant::now();
            if visible {
                view.set_bounds(current_rect(&webview, rect)?)
                    .map_err(|_| "Geometri uygulanamadı.")?;
                view.show().map_err(|_| "Tarayıcı gösterilemedi.")?;
                app.state::<BrowserState>().1.lock().unwrap().insert(tab);
            } else {
                view.hide().map_err(|_| "Tarayıcı gizlenemedi.")?;
                app.state::<BrowserState>().1.lock().unwrap().remove(&tab);
            }
            // This measures dispatch only, NOT compositor/paint latency.
            Ok(json!({"dispatchMicros": start.elapsed().as_micros() as u64}))
        }
        Request::Navigate { tab, url } => {
            child(&app, tab)?
                .navigate(allowed_url(&url)?)
                .map_err(|_| "Gezinme başlatılamadı.")?;
            operation().map_err(|_| "Tarayıcı işlemi başarısız.".into())
        }
        Request::Back { tab } => history(&child(&app, tab)?, false).map(|_| json!({"ok": true})),
        Request::Forward { tab } => history(&child(&app, tab)?, true).map(|_| json!({"ok": true})),
        Request::Reload { tab } => child(&app, tab)?
            .reload()
            .and_then(|_| operation())
            .map_err(|_| "Yenileme başarısız.".into()),
        Request::Focus { tab } => child(&app, tab)?
            .set_focus()
            .and_then(|_| operation())
            .map_err(|_| "Odaklama başarısız.".into()),
        Request::Close { tab } => {
            app.state::<BrowserState>().0.lock().unwrap().remove(&tab);
            app.state::<BrowserState>().1.lock().unwrap().remove(&tab);
            if let Ok(view) = child(&app, tab) {
                view.close().map_err(|_| "Kapatma başarısız.")?;
            }
            Ok(json!({"ok": true}))
        }
        Request::Menu {
            tab,
            anchor,
            labels,
        } => {
            child(&app, tab)?;
            let position = menu_position(current_rect(&webview, anchor)?);
            popup_menu(&app, &webview, tab, position, labels)?;
            Ok(json!({"ok": true}))
        }
        Request::Reset => {
            app.state::<BrowserState>().0.lock().unwrap().clear();
            app.state::<BrowserState>().1.lock().unwrap().clear();
            for (label, view) in app.webviews() {
                if label.starts_with("browser-") && view.window().label() == "main" {
                    view.close().map_err(|_| "Browser temizlenemedi.")?;
                }
            }
            Ok(json!({"ok": true}))
        }
    }
}

fn history(view: &Webview, forward: bool) -> Result<(), String> {
    #[cfg(target_os = "macos")]
    {
        // Drive WKWebView's real navigation history instead of page-world JS.
        view.with_webview(move |native| unsafe {
            let view = native.inner() as *mut objc2::runtime::AnyObject;
            let _: *mut objc2::runtime::AnyObject = if forward {
                objc2::msg_send![view, goForward]
            } else {
                objc2::msg_send![view, goBack]
            };
        })
        .map_err(|_| "Geçmiş işlemi başlatılamadı.".to_string())
    }
    #[cfg(not(target_os = "macos"))]
    view.eval(if forward {
        "history.forward()"
    } else {
        "history.back()"
    })
    .map_err(|_| "Geçmiş işlemi başlatılamadı.".to_string())
}

fn menu_position(rect: Rect) -> LogicalPosition<f64> {
    let p = rect.position.to_logical::<f64>(1.0);
    let size = rect.size.to_logical::<f64>(1.0);
    LogicalPosition::new(p.x, p.y + size.height)
}

fn popup_menu(
    app: &AppHandle,
    main: &Webview,
    tab: u32,
    position: LogicalPosition<f64>,
    labels: Option<[String; 3]>,
) -> Result<(), String> {
    let generation = *app
        .state::<BrowserState>()
        .0
        .lock()
        .unwrap()
        .get(&tab)
        .ok_or("Sekme bulunamadı.")?;
    let [separate, external, reload] = labels
        .filter(|all| {
            all.iter()
                .all(|text| !text.is_empty() && text.chars().count() <= 60)
        })
        .unwrap_or_else(|| {
            ["Ayrı pencerede aç", "Tarayıcıda aç", "Yeniden yükle"].map(String::from)
        });
    let items = [
        ("separate", separate),
        ("external", external),
        ("reload", reload),
    ]
    .into_iter()
    .map(|(action, title)| {
        tauri::menu::MenuItem::with_id(
            app,
            format!("browser:{tab}:{generation}:{action}"),
            title,
            true,
            None::<&str>,
        )
    })
    .collect::<tauri::Result<Vec<_>>>()
    .map_err(|_| "Menü oluşturulamadı.")?;
    let refs: Vec<&dyn tauri::menu::IsMenuItem<tauri::Wry>> = items
        .iter()
        .map(|item| item as &dyn tauri::menu::IsMenuItem<tauri::Wry>)
        .collect();
    let menu = tauri::menu::Menu::with_items(app, &refs).map_err(|_| "Menü oluşturulamadı.")?;
    let window = main.window();
    let handle = app.clone();
    // Tauri's popup method already marshals to the UI thread and waits for
    // tracking to end. Keep that wait on a blocking worker, outside our IPC
    // queue and outside a nested run_on_main_thread task.
    tauri::async_runtime::spawn_blocking(move || {
        std::thread::sleep(std::time::Duration::from_millis(100));
        if handle.state::<BrowserState>().0.lock().unwrap().get(&tab) != Some(&generation) {
            return;
        }
        #[cfg(feature = "browser-spike")]
        if crate::browser_spike::probe_enabled()
            && crate::browser_spike::prepare_probe_menu(&handle, &menu).is_err()
        {
            emit(
                &handle,
                json!({"tab": tab, "generation": generation, "kind": "error"}),
            );
            return;
        }
        let result = window.popup_menu_at(&menu, position);
        // A closed/replaced tab must not receive a delayed completion.
        if handle.state::<BrowserState>().0.lock().unwrap().get(&tab) == Some(&generation) {
            emit(
                &handle,
                json!({"tab": tab, "generation": generation, "kind": if result.is_ok() { "menu-closed" } else { "error" }}),
            );
        }
    });
    Ok(())
}

pub fn menu_event(app: &AppHandle, event: tauri::menu::MenuEvent) {
    let parts: Vec<_> = event.id().as_ref().split(':').collect();
    if let ["browser", tab, generation, action @ ("separate" | "external" | "reload")] =
        parts.as_slice()
    {
        if let (Ok(tab), Ok(generation)) = (tab.parse::<u32>(), generation.parse::<u64>()) {
            if app.state::<BrowserState>().0.lock().unwrap().get(&tab) == Some(&generation) {
                emit(
                    app,
                    json!({"tab": tab, "generation": generation, "kind": "menu", "action": action}),
                );
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn main_frame_started_and_finished_do_not_depend_on_document_time_origin() {
        use tauri::webview::PageLoadEvent::{Finished, Started};
        let url = Url::parse(&format!("https:{}example.test/next", "//")).unwrap();
        let start = page_load_event(1, 2, Started, &url);
        assert_eq!(start["loading"], true);
        assert!(start.get("url").is_none());
        let finish = page_load_event(1, 2, Finished, &url);
        assert_eq!(finish["kind"], "load");
        assert_eq!(finish["loading"], false);
        assert_eq!(finish["url"], url.as_str());
    }

    #[test]
    fn subframe_activity_does_not_change_main_document_and_hash_is_url_only() {
        let mut observed = ObservedDocument::default();
        let base = Url::parse(&format!("https:{}example.test", "//")).unwrap();
        let state = |path: &str, ready: &str| DocumentState {
            url: base.join(path).unwrap().into(),
            ready_state: ready.into(),
        };
        assert!(observed.observe(&state("/page", "complete")));
        // Iframe navigations cannot change window.location of the main frame.
        assert!(!observed.observe(&state("/page", "complete")));
        assert!(!observed.observe(&state("/page", "complete")));
        // A hash update publishes a ready URL, with no load-start event.
        assert!(observed.observe(&state("/page#section", "complete")));
        assert!(!observed.observe(&state("/page#section", "complete")));
        assert!(!observed.observe(&state("/next", "loading")));
        assert!(observed.observe(&state("/next", "complete")));
        // BFCache may omit Finished: the changed, ready URL completes history.
        assert!(observed.observe(&state("/page#section", "complete")));
        assert!(observed.observe(&state("/next", "complete")));
    }

    #[test]
    fn document_state_keeps_the_navigation_boundary_without_time_origin() {
        let url = format!("https:{}example.test/page", "//");
        let value = |url: &str| {
            serde_json::to_string(&json!({"url": url, "readyState": "complete"})).unwrap()
        };
        assert!(DocumentState::parse(&value(&url)).is_ok());
        assert!(DocumentState::parse(&value("javascript:void(0)")).is_err());
        assert!(DocumentState::parse("null").is_err());
    }

    #[test]
    fn menu_anchors_at_the_button_bottom_left_in_logical_pixels() {
        let button = Bounds {
            x: 920.0,
            y: 70.0,
            width: 28.0,
            height: 28.0,
        };
        let position = menu_position(button.clamped(1000.0, 800.0).unwrap());
        assert_eq!(position, LogicalPosition::new(920.0, 98.0));
        // DPR is applied by Tauri, never multiplied into DOM coordinates.
        let request = json!({"action": "menu", "tab": 1, "anchor": {
            "x": 920.0, "y": 70.0, "width": 28.0, "height": 28.0,
        }});
        assert!(serde_json::from_value::<Request>(request).is_ok());
        assert!(serde_json::from_value::<Request>(json!({"action": "menu", "tab": 1})).is_err());
    }

    #[test]
    fn document_address_tracks_navigation_history_reload_and_spa_without_a_cached_url() {
        let base = Url::parse("http://localhost:8765/page").unwrap();
        for path in ["/next", "/page", "/next", "/next", "/spa", "/spa#section"] {
            let current = base.join(path).unwrap();
            let callback = serde_json::to_string(current.as_str()).unwrap();
            assert_eq!(document_url_result(&callback).unwrap(), current);
        }
    }

    #[test]
    fn document_address_requires_a_string_and_keeps_the_strict_scheme_boundary() {
        for value in [
            "null",
            "{}",
            "true",
            "\"file:///tmp/test\"",
            "\"tauri://localhost\"",
            "\"amadeus-attachment://test\"",
            "\"javascript:void(0)\"",
        ] {
            assert!(document_url_result(value).is_err());
        }
    }

    #[test]
    fn rect_intersects_window_in_logical_units() {
        let rect = Bounds {
            x: -10.0,
            y: 30.0,
            width: 100.0,
            height: 200.0,
        }
        .clamped(80.0, 150.0)
        .unwrap();
        assert_eq!(rect.position, LogicalPosition::new(0.0, 30.0).into());
        assert_eq!(rect.size, LogicalSize::new(80.0, 120.0).into());
    }

    #[test]
    fn invalid_or_invisible_rects_are_rejected() {
        for rect in [
            Bounds {
                x: f64::NAN,
                y: 0.0,
                width: 1.0,
                height: 1.0,
            },
            Bounds {
                x: 0.0,
                y: 0.0,
                width: 0.0,
                height: 1.0,
            },
            Bounds {
                x: 100.0,
                y: 0.0,
                width: 20.0,
                height: 1.0,
            },
            Bounds {
                x: -100.0,
                y: 0.0,
                width: 20.0,
                height: 1.0,
            },
        ] {
            assert!(rect.clamped(100.0, 100.0).is_err());
        }
    }

    #[test]
    fn navigation_and_command_share_the_same_url_boundary() {
        for url in [
            "file:///tmp/test",
            "tauri://localhost/",
            "amadeus-attachment://test",
            "about:blank",
            "data:text/html,test",
            "javascript:void(0)",
            "https://user@example.com/",
        ] {
            assert!(allowed_url(url).is_err());
        }
        assert!(allowed_url("https://example.com/").is_ok());
        assert!(allowed_url("http://localhost:1420/").is_ok());
    }
}
