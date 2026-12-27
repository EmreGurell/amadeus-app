//! Keeps a page the model wrote (H7.3d) from the app's message channel and from WebRTC. See frame_guard.js.
use tauri::{plugin::TauriPlugin, Runtime};

// A plugin, as only its script reaches the frames of a window that tauri.conf.json makes. It has no commands.
pub fn init<R: Runtime>() -> TauriPlugin<R> {
    tauri::plugin::Builder::new("frame-guard")
        .js_init_script_on_all_frames(include_str!("frame_guard.js"))
        .build()
}
