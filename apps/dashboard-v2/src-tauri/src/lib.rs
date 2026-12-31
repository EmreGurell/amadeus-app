mod api;
mod attachments;
mod auth;
mod avatars;
mod browser;
#[cfg(feature = "browser-spike")]
mod browser_spike;
mod bundled;
mod chat_window_registry;
mod chat_window_seed;
mod chat_windows;
mod connection;
mod connection_sign_in;
mod connection_store;
mod desktop;
mod diagnostics;
#[cfg(any(windows, test))]
#[cfg_attr(not(windows), allow(dead_code))]
mod finish_update;
mod frame_guard;
mod google_auth;
mod keep_awake;
mod launch;
mod notifications;
mod own_services;
mod preview;
mod quick_chat;
mod relaunch;
mod scroll_bars;
mod services;
mod terminal;
mod updates;
mod voice;
mod whisper;

use tauri::Manager;

/// The app's configuration and pages; one place, because each use embeds them.
fn context() -> tauri::Context {
    tauri::generate_context!()
}

/// Windows 11 draws the window's soft background ("mica"); Windows 10 does not know it.
#[cfg(windows)]
fn has_mica() -> bool {
    #[repr(C)]
    struct Version {
        size: u32,
        major: u32,
        minor: u32,
        build: u32,
        platform: u32,
        service_pack: [u16; 128],
    }
    #[link(name = "ntdll")]
    extern "system" {
        fn RtlGetVersion(version: *mut Version) -> i32;
    }
    let mut version = Version {
        size: std::mem::size_of::<Version>() as u32,
        major: 0,
        minor: 0,
        build: 0,
        platform: 0,
        service_pack: [0; 128],
    };
    // SAFETY: it fills the struct it is given, whose size it is told.
    unsafe { RtlGetVersion(&mut version) == 0 && version.build >= 22000 }
}

/// Tauri puts the handle on the top edge of a window without a title bar only
/// when it is told again that the window can be resized (its `unstable` feature
/// makes every page a child of the window, which it leaves out at the start).
pub(crate) fn top_edge_resizes(window: &tauri::Window) {
    if cfg!(windows) {
        let _ = window.set_resizable(true);
    }
}

#[cfg_attr(mobile, tauri::mobile_entry_point)]
pub fn run() -> Result<(), tauri::Error> {
    // Windows calls it USERPROFILE; everything here, and the programs started
    // from here, look for HOME. Nothing else is running yet.
    #[cfg(windows)]
    if std::env::var_os("HOME").is_none() {
        if let Some(home) = std::env::var_os("USERPROFILE") {
            std::env::set_var("HOME", home);
        }
    }
    #[cfg(windows)]
    if let Some(job) = finish_update::Job::from_args(std::env::args_os()) {
        return finish_update::run(job, context());
    }
    let mut context = context();
    #[cfg(windows)]
    if !has_mica() {
        // Nothing would be drawn behind the see-through window.
        for window in &mut context.config_mut().app.windows {
            window.transparent = false;
            window.window_effects = None;
            window.background_color = Some(tauri::window::Color(13, 13, 13, 255));
        }
    }
    #[cfg(windows)]
    for window in &mut context.config_mut().app.windows {
        // The page draws the three buttons in its own top row (window-controls.tsx).
        window.decorations = false;
    }
    // Opened by hand while an update is being put in place: the update opens it.
    #[cfg(windows)]
    if finish_update::is_running(&context.config().identifier) {
        return Ok(());
    }
    if updates::SUPPORTED {
        // The small window comes first (launch.rs).
        for window in &mut context.config_mut().app.windows {
            window.visible = false;
        }
    }
    let builder = tauri::Builder::default();
    // macOS brings the running copy forward by itself. On Windows a second copy
    // would end the services of the first. It has to be the first plugin.
    #[cfg(windows)]
    let builder = builder.plugin(tauri_plugin_single_instance::init(|app, _, _| {
        launch::bring_forward(app);
    }));
    #[cfg(all(feature = "browser-spike", debug_assertions))]
    let builder = browser_spike::with_probe_bootstrap(builder);
    let app = builder
        .register_asynchronous_uri_scheme_protocol(
            "amadeus-attachment",
            |context, request, responder| {
                // A navigation filter does not cover custom-protocol subresources.
                // Never let an untrusted child reach the authenticated attachment proxy.
                if context.webview_label().starts_with("browser-") {
                    responder.respond(
                        tauri::http::Response::builder()
                            .status(403)
                            .body(Vec::<u8>::new())
                            .unwrap(),
                    );
                    return;
                }
                let app = context.app_handle().clone();
                tauri::async_runtime::spawn(async move {
                    let response =
                        attachments::protocol_response(&app.state::<api::ApiState>(), request)
                            .await;
                    responder.respond(response);
                });
            },
        )
        .manage(keep_awake::KeepAwake::default())
        .manage(updates::Updates::default())
        .manage(launch::Launch::default())
        .manage(api::ApiState::new().expect("failed to initialize API proxy"))
        .manage(services::ServiceManager::default())
        .manage(voice::DictationState::default())
        .manage(voice::LiveVoiceState::default())
        .manage(voice::VoiceSpeechState::default())
        .manage(whisper::WhisperManager::default())
        .manage(quick_chat::QuickChatState::default())
        .manage(chat_windows::ChatWindowsState::default())
        .manage(terminal::TerminalManager::default())
        .manage(browser::BrowserState::default())
        .manage(google_auth::GoogleState::default())
        .manage(connection_sign_in::ConnectionSignIn::default())
        .on_menu_event(browser::menu_event)
        .plugin(frame_guard::init())
        .plugin(tauri_plugin_dialog::init())
        .plugin(tauri_plugin_opener::init())
        .plugin(tauri_plugin_updater::Builder::new().build())
        .plugin(
            tauri_plugin_global_shortcut::Builder::new()
                .with_handler(|app, shortcut, event| {
                    use tauri_plugin_global_shortcut::{Code, Modifiers, ShortcutState};
                    if event.state == ShortcutState::Pressed
                        && shortcut.matches(Modifiers::ALT, Code::Space)
                    {
                        quick_chat::schedule_toggle(app);
                    }
                })
                .build(),
        )
        .setup(|app| {
            let api = app.state::<api::ApiState>();
            api.auth.set_app(app.handle().clone());
            // The services always mean this Mac's backend: the gateway needs it
            // even while the app is signed in to a remote server (H2). Only an
            // explicit AMADEUS_BACKEND_URL replaces it, as before.
            let backend_url = std::env::var("AMADEUS_BACKEND_URL")
                .unwrap_or_else(|_| api::DEFAULT_BACKEND_URL.into());
            let gateway_url = api.gateway_url().to_owned();
            let services = app.state::<services::ServiceManager>().inner().clone();
            let app_handle = app.handle().clone();

            if let Err(error) = voice::cleanup_stale_recordings(&app_handle) {
                eprintln!("Eski dikte kayıtları başlangıçta temizlenemedi: {error}");
            }

            if let Some(main) = app.get_window("main") {
                top_edge_resizes(&main);
            }
            // Before the app has started: a click on an old notification can start it.
            notifications::begin(app.handle());
            launch::begin(app.handle());
            tauri::async_runtime::spawn(async move {
                app_handle.state::<launch::Launch>().services_may_start().await;
                services
                    .ensure_running(app_handle.clone(), backend_url, gateway_url)
                    .await;
                app_handle.state::<launch::Launch>().services_are_ready();
            });
            Ok(())
        })
        .invoke_handler(tauri::generate_handler![
            chat_windows::chat_window_register,
            chat_windows::chat_window_activity_begin,
            chat_windows::chat_window_activity_end,
            chat_windows::chat_window_request_detach,
            chat_windows::chat_window_prepare,
            chat_windows::chat_window_claim_seed,
            chat_windows::chat_window_ready,
            chat_windows::chat_window_rollback,
            chat_windows::chat_window_may_recover,
            chat_windows::chat_window_close_request,
            chat_windows::chat_window_close_commit,
            chat_windows::chat_window_claim_returned,
            chat_windows::chat_window_promote,
            chat_windows::chat_window_owner,
            chat_windows::chat_window_reset,
            chat_windows::chat_window_close_cancel,
            chat_windows::chat_window_ack_returned,
            chat_windows::chat_window_returned_scopes,
            // USER-ONLY v1: only main-window IPC can access PTYs. Never expose
            // these commands to the gateway, HTTP routes, agents, or MCP tools.
            terminal::terminal_open,
            terminal::terminal_write,
            terminal::terminal_resize,
            terminal::terminal_close,
            preview::preview_open,
            browser::preview_browser,
            #[cfg(feature = "browser-spike")]
            browser_spike::preview_browser_spike,
            auth::auth_status,
            auth::auth_setup,
            auth::auth_login,
            auth::auth_logout,
            auth::auth_provider_start,
            auth::auth_provider_poll,
            auth::auth_provider_setup,
            auth::auth_provider_cancel,
            auth::auth_account,
            auth::auth_provider_unlink,
            auth::auth_set_password,
            auth::auth_rename,
            google_auth::auth_google_status,
            google_auth::auth_sign_in_options,
            google_auth::auth_google_import_config,
            google_auth::auth_google_sign_in,
            connection_sign_in::connection_sign_in_listen,
            connection_sign_in::connection_sign_in_wait,
            connection_sign_in::connection_sign_in_cancel,
            google_auth::auth_google_setup,
            connection::server_list,
            connection::server_add,
            connection::server_sign_in,
            connection::server_sign_out,
            connection::server_rename,
            connection::server_remove,
            connection::server_set_default,
            connection::server_test,
            connection::connection_cancel,
            api::api_request,
            api::api_request_cancel,
            api::api_stream,
            api::api_stream_cancel,
            attachments::attachment_upload,
            attachments::attachment_delete,
            attachments::attachment_open,
            attachments::attachment_status,
            avatars::agent_avatar,
            avatars::avatar_storage_available,
            avatars::agent_avatar_save_definition,
            avatars::agent_avatar_save_image,
            avatars::agent_avatar_remove,
            avatars::avatar_library_list,
            avatars::avatar_library_save,
            avatars::avatar_library_remove,
            desktop::clipboard_write_text,
            notifications::notification_access,
            notifications::notification_settings_open,
            notifications::notification_take_chat,
            notifications::notify_subagent_approval,
            notifications::notify_agent_notice,
            desktop::set_subagent_approval_badge,
            desktop::desktop_home_dir,
            desktop::save_download,
            diagnostics::diagnostics_export,
            relaunch::relaunch_app,
            keep_awake::keep_awake_get,
            keep_awake::keep_awake_set,
            launch::launch_watch,
            launch::launch_skip,
            updates::update_status,
            updates::update_set_channel,
            updates::update_check,
            updates::update_install,
            voice::voice_dictate_start,
            voice::voice_dictate_stop,
            voice::voice_dictate_cancel,
            voice::voice_live_start,
            voice::voice_live_active,
            voice::voice_live_stop,
            voice::voice_live_speak,
            voice::voice_live_stop_speech,
            voice::voice_live_mute,
            voice::voice_dictation_supported,
            voice::voice_list_voices,
            voice::voice_speak,
            voice::voice_stop_speech,
            whisper::whisper_model_status,
            whisper::whisper_model_download,
            whisper::whisper_model_cancel,
            whisper::whisper_model_delete,
            whisper::voice_engine_get,
            whisper::voice_engine_set,
            quick_chat::quick_chat_status,
            quick_chat::quick_chat_set_enabled,
            quick_chat::quick_chat_hide,
            quick_chat::quick_chat_resize,
            quick_chat::quick_chat_submit
        ])
        .build(context)?;

    app.run(|app, event| match event {
        tauri::RunEvent::Exit => stop_everything(app),
        tauri::RunEvent::WindowEvent { label, event, .. } => {
            if let tauri::WindowEvent::CloseRequested { api, .. } = &event {
                if label == launch::LABEL {
                    // The app opens instead, unless it is already being replaced.
                    app.state::<launch::Launch>().skip();
                    api.prevent_close();
                    return;
                }
                if chat_windows::intercept_close(app, &label) {
                    api.prevent_close();
                    return;
                }
            }
            if matches!(
                &event,
                tauri::WindowEvent::CloseRequested { .. } | tauri::WindowEvent::Destroyed
            ) {
                app.state::<terminal::TerminalManager>()
                    .shutdown_for_window(&label);
                app.state::<voice::DictationState>()
                    .shutdown_for_window(&label);
                let model = app.state::<whisper::WhisperManager>();
                app.state::<voice::LiveVoiceState>()
                    .shutdown_for_window(&label, &model);
                app.state::<voice::VoiceSpeechState>()
                    .shutdown_for_window(&label);
            }
            if matches!(&event, tauri::WindowEvent::Destroyed) {
                quick_chat::handle_window_destroyed(
                    &label,
                    || {
                        if let Some(window) = app.get_webview_window("quick-chat") {
                            if let Err(error) = window.close() {
                                eprintln!("Quick Chat penceresi kapatılamadı: {error}");
                            }
                        }
                    },
                    || {
                        let status = quick_chat::set_enabled(
                            app,
                            &app.state::<quick_chat::QuickChatState>(),
                            false,
                        );
                        if let Some(error) = status.error {
                            eprintln!("Quick Chat kısayolu kaldırılamadı: {error}");
                        }
                    },
                );
            }
        }
        _ => {}
    });
    Ok(())
}

/// Everything this app started ends with it.
fn stop_everything(app: &tauri::AppHandle) {
    notifications::end(app);
    app.state::<terminal::TerminalManager>().shutdown();
    app.state::<services::ServiceManager>().shutdown();
    app.state::<voice::DictationState>().shutdown();
    let model = app.state::<whisper::WhisperManager>();
    app.state::<voice::LiveVoiceState>().shutdown(&model);
    app.state::<voice::VoiceSpeechState>().shutdown();
}

#[cfg(test)]
mod command_registration_tests {
    // A command in `generate_handler!` that is missing from build.rs
    // `COMMANDS` or from every capability file is refused by Tauri at
    // runtime ("not allowed"), and nothing at compile time says so.
    const LIB: &str = include_str!("lib.rs");
    const BUILD: &str = include_str!("../build.rs");
    const CAPABILITIES: [&str; 5] = [
        include_str!("../capabilities/default.json"),
        include_str!("../capabilities/quick-chat.json"),
        include_str!("../capabilities/preview.json"),
        include_str!("../capabilities/splash.json"),
        include_str!("../capabilities/chat-windows.json"),
    ];

    fn handler_commands() -> Vec<String> {
        let start =
            LIB.find("generate_handler![").expect("generate_handler") + "generate_handler![".len();
        let body = &LIB[start..];
        let body = &body[..body.find("])").expect("end of generate_handler")];
        body.lines()
            .map(str::trim)
            .filter(|line| !line.starts_with('#') && !line.starts_with("//") && !line.is_empty())
            .map(|line| {
                let path = line.trim_end_matches(',');
                path.rsplit("::").next().unwrap().to_string()
            })
            .collect()
    }

    fn manifest_commands() -> Vec<String> {
        let start = BUILD.find("COMMANDS: &[&str] = &[").expect("COMMANDS")
            + "COMMANDS: &[&str] = &[".len();
        let body = &BUILD[start..];
        let body = &body[..body.find("];").expect("end of COMMANDS")];
        body.split('"')
            .skip(1)
            .step_by(2)
            .map(str::to_string)
            .collect()
    }

    #[test]
    fn every_handler_command_is_in_the_manifest_and_a_capability() {
        let manifest = manifest_commands();
        let handlers = handler_commands();
        assert!(
            handlers.len() > 50,
            "parsed too few handlers: {}",
            handlers.len()
        );
        let mut missing = Vec::new();
        for command in &handlers {
            if !manifest.contains(command) {
                missing.push(format!("{command}: not in build.rs COMMANDS"));
            }
            let permission = format!("\"allow-{}\"", command.replace('_', "-"));
            if !CAPABILITIES.iter().any(|file| file.contains(&permission)) {
                missing.push(format!("{command}: no capability grants {permission}"));
            }
        }
        assert!(missing.is_empty(), "{}", missing.join("\n"));
    }

    #[test]
    fn the_manifest_lists_no_command_the_app_does_not_register() {
        let handlers = handler_commands();
        let stale: Vec<_> = manifest_commands()
            .into_iter()
            .filter(|c| !handlers.contains(c))
            .collect();
        assert!(
            stale.is_empty(),
            "in COMMANDS but not in generate_handler: {stale:?}"
        );
    }
}
