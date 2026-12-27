use tauri::webview::ScrollBarStyle;

/// Bars that show over the content while it scrolls, as macOS draws them on its own. WebView2 wants the same value on
/// every webview that shares a data folder, so each window and browser tab asks here; `tauri.conf.json` says the same
/// for the main window.
pub fn style() -> ScrollBarStyle {
    #[cfg(windows)]
    {
        ScrollBarStyle::FluentOverlay
    }
    #[cfg(not(windows))]
    {
        ScrollBarStyle::Default
    }
}
