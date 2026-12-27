use std::sync::atomic::{AtomicU64, Ordering};
use tauri::{AppHandle, Url, Webview};

static NEXT_WINDOW: AtomicU64 = AtomicU64::new(1);

pub(crate) fn is_preview_navigation(url: &Url) -> bool {
    matches!(url.scheme(), "http" | "https")
        && url.host_str().is_some()
        && url.username().is_empty()
        && url.password().is_none()
}

fn preview_url(caller: &str, input: &str) -> Result<Url, String> {
    if caller != "main" {
        return Err("Önizleme yalnız ana pencereden açılabilir.".into());
    }
    let url = Url::parse(input).map_err(|_| "Geçersiz önizleme adresi.".to_string())?;
    if !is_preview_navigation(&url) {
        return Err("Yalnız http ve https adresleri kullanılabilir.".into());
    }
    Ok(url)
}

#[tauri::command]
pub async fn preview_open(
    app: AppHandle,
    window: Webview,
    url: String,
    title: Option<String>,
) -> Result<(), String> {
    let url = preview_url(window.label(), &url)?;
    let label = format!("preview-{}", NEXT_WINDOW.fetch_add(1, Ordering::Relaxed));
    // No general-purpose window-creation permission is granted to the frontend.
    // preview-* matches only capabilities/preview.json (zero permissions), even
    // after redirects. A private store also isolates pages on the app's dev origin.
    tauri::WebviewWindowBuilder::new(&app, label, tauri::WebviewUrl::External(url))
        .title(
            title
                .filter(|text| text.chars().count() <= 60)
                .unwrap_or_else(|| "Önizleme".into()),
        )
        .scroll_bar_style(crate::scroll_bars::style())
        .inner_size(1080.0, 760.0)
        .incognito(true)
        .disable_drag_drop_handler()
        .on_navigation(is_preview_navigation)
        .on_new_window(|_, _| tauri::webview::NewWindowResponse::Deny)
        .on_download(|_, _| false)
        .build()
        .map(|_| ())
        .map_err(|_| "Ayrı pencere açılamadı.".to_string())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn only_main_can_open_an_absolute_http_preview() {
        for url in [
            "http://localhost:5173/",
            "http://127.0.0.1:3000/",
            "https://example.com/path",
        ] {
            assert!(preview_url("main", url).is_ok());
            assert!(preview_url("preview-1", url).is_err());
            assert!(preview_url("quick-chat", url).is_err());
        }
        for url in [
            "localhost:5173",
            "file:///tmp/page",
            "javascript:alert(1)",
            "data:text/html,test",
            "tauri://localhost",
            "https://user:pass@example.com/",
            "https://",
        ] {
            assert!(preview_url("main", url).is_err());
        }
    }

    #[test]
    fn redirects_cannot_enter_local_protocols_or_credentials() {
        for url in ["https://example.com", "http://localhost:5173"] {
            assert!(is_preview_navigation(&url.parse().unwrap()));
        }
        for url in [
            "tauri://localhost",
            "amadeus-attachment://localhost/test",
            "file:///tmp/page",
            "data:text/html,test",
            "https://user:pass@example.com",
        ] {
            assert!(!is_preview_navigation(&url.parse().unwrap()));
        }
    }
}
