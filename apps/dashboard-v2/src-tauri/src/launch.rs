//! The small window at the start of a released app: it looks for a newer
//! version, installs it by itself and then opens the app. The main window loads
//! out of sight in the meantime, so a start without an update takes no longer.
//!
//! Only a build that can update itself has it; from the source checkout the
//! main window opens at once.
use crate::updates::{self, Busy, Updates};
use serde::Serialize;
use std::path::Path;
use std::sync::Mutex;
use std::time::{Duration, Instant};
use tauri::ipc::Channel as IpcChannel;
use tauri::{AppHandle, Manager, State, WebviewUrl, WebviewWindowBuilder, Window, Wry};
use tauri_plugin_updater::Update;
use tokio::sync::Notify;
use tokio::time::{sleep, timeout};

pub(crate) const LABEL: &str = "splash";
const SIZE: (f64, f64) = (300.0, 340.0);
/// Without an answer by then the app opens; the sidebar's button looks again.
const CHECK_LIMIT: Duration = Duration::from_secs(5);
/// The services wait this long for the answer: an update would stop them again.
const SERVICES_WAIT: Duration = Duration::from_millis(700);
/// The app opens when it can be used; after this it says itself what is wrong.
const READY_LIMIT: Duration = Duration::from_secs(15);
/// For the hidden page to draw what the services answered.
const PAINT_WAIT: Duration = Duration::from_millis(250);
/// A download that brings nothing for this long is given up.
const STALL_LIMIT: Duration = Duration::from_secs(20);
/// Once seen, the window stays long enough not to look like a flash.
const SHOWN_AT_LEAST: Duration = Duration::from_millis(800);

#[derive(Clone, Debug, PartialEq, Serialize)]
#[serde(tag = "kind", rename_all = "lowercase")]
pub(crate) enum Step {
    Checking,
    Downloading {
        version: String,
        percent: Option<u8>,
    },
    Installing,
    Starting,
}

pub(crate) struct Launch {
    view: Mutex<View>,
    skip: Notify,
    services: Notify,
    ready: Notify,
}

struct View {
    step: Step,
    skipped: bool,
    page: Option<IpcChannel<Step>>,
    shown: Option<Instant>,
    language: Option<String>,
}

impl View {
    fn show(&mut self, step: Step) {
        if self.step == step {
            return;
        }
        if let Some(page) = &self.page {
            let _ = page.send(step.clone());
        }
        self.step = step;
    }
}

impl Default for Launch {
    fn default() -> Self {
        Self {
            view: Mutex::new(View {
                step: Step::Checking,
                skipped: false,
                page: None,
                shown: None,
                language: None,
            }),
            skip: Notify::new(),
            services: Notify::new(),
            ready: Notify::new(),
        }
    }
}

impl Launch {
    fn show(&self, step: Step) {
        updates::lock(&self.view).show(step);
    }

    /// Closing the window or "not now". Too late once it is being installed.
    pub(crate) fn skip(&self) {
        let mut view = updates::lock(&self.view);
        if view.step != Step::Installing {
            view.skipped = true;
            self.skip.notify_one();
        }
    }

    /// Whichever came first holds: a "not now" just before this, or this.
    fn may_install(&self) -> bool {
        let mut view = updates::lock(&self.view);
        if !view.skipped {
            view.show(Step::Installing);
        }
        !view.skipped
    }

    pub(crate) async fn services_may_start(&self) {
        if updates::SUPPORTED {
            self.services.notified().await;
        }
    }

    /// They answer, or will not.
    pub(crate) fn services_are_ready(&self) {
        self.ready.notify_one();
    }
}

/// The page is there: it gets the current step and every later one.
#[tauri::command]
pub(crate) fn launch_watch(
    window: Window,
    launch: State<'_, Launch>,
    language: String,
    on_step: IpcChannel<Step>,
) {
    {
        let mut view = updates::lock(&launch.view);
        let _ = on_step.send(view.step.clone());
        view.page = Some(on_step);
        view.language = Some(language);
        view.shown.get_or_insert_with(Instant::now);
    }
    let _ = window.show();
    let _ = window.set_focus();
}

#[tauri::command]
pub(crate) fn launch_skip(launch: State<'_, Launch>) {
    launch.skip();
}

/// The frameless window, still hidden: it is shown when its page is there.
pub(crate) fn window<'a>(
    app: &'a AppHandle,
    page: &str,
) -> WebviewWindowBuilder<'a, Wry, AppHandle> {
    WebviewWindowBuilder::new(app, LABEL, WebviewUrl::App(page.into()))
        .title("Amadeus")
        .scroll_bar_style(crate::scroll_bars::style())
        .inner_size(SIZE.0, SIZE.1)
        .decorations(false)
        .transparent(true)
        // The page draws the rounded card; Windows would frame the square around it.
        .shadow(cfg!(target_os = "macos"))
        .resizable(false)
        .maximizable(false)
        .center()
        .visible(false)
}

/// From `setup`. The main window was made hidden (lib.rs) if an update may come first.
pub(crate) fn begin(app: &AppHandle) {
    if !updates::SUPPORTED {
        return;
    }
    if let Err(error) = window(app, "splash.html").build() {
        eprintln!("Açılış penceresi açılamadı: {error}");
        // Nobody could see or put off what would happen now.
        app.state::<Launch>().services.notify_one();
        show_main(app);
        return;
    }
    let app = app.clone();
    tauri::async_runtime::spawn(async move {
        let launch = app.state::<Launch>();
        if update_first(&app, &launch).await {
            // This copy is closing; the new one opens.
            return;
        }
        launch.services.notify_one();
        launch.show(Step::Starting);
        tokio::select! {
            () = async {
                if timeout(READY_LIMIT, launch.ready.notified()).await.is_ok() {
                    sleep(PAINT_WAIT).await;
                }
                let shown = updates::lock(&launch.view).shown;
                if let Some(rest) = shown.and_then(|at| SHOWN_AT_LEAST.checked_sub(at.elapsed())) {
                    sleep(rest).await;
                }
            } => {}
            // Closing the window opens the app at once.
            () = launch.skip.notified() => {}
        }
        open_main(&app);
        updates::clean_up(&app).await;
    });
}

/// Whether a newer version was installed and is about to open.
async fn update_first(app: &AppHandle, launch: &Launch) -> bool {
    let state = app.state::<Updates>();
    let Ok(_busy) = Busy::take(&state.installing) else {
        return false;
    };
    let offered = Mutex::new(None);
    let ready = tokio::select! {
        ready = get(app, launch, &offered) => ready,
        () = launch.skip.notified() => None,
    };
    let install = ready.is_some() && launch.may_install();
    if !install && updates::lock(&launch.view).skipped {
        // "Not now" holds for this version; the sidebar's button keeps offering it.
        if let Some(version) = updates::lock(&offered).take() {
            updates::remember_attempt(app, &version);
        }
        return false;
    }
    let Some((update, bytes)) = ready else {
        return false;
    };
    let language = updates::lock(&launch.view).language.clone();
    match updates::put_in_place(app, update, bytes, language).await {
        Ok(()) => true,
        Err(error) => {
            eprintln!("Açılışta güncelleme: {error}");
            false
        }
    }
}

/// The newer version, downloaded and its signature checked.
async fn get(
    app: &AppHandle,
    launch: &Launch,
    offered: &Mutex<Option<String>>,
) -> Option<(Update, Vec<u8>)> {
    let look = async { timeout(CHECK_LIMIT, updates::look(app)).await.ok()?.ok()? };
    tokio::pin!(look);
    let update = tokio::select! {
        update = &mut look => update,
        () = sleep(SERVICES_WAIT) => {
            launch.services.notify_one();
            look.await
        }
    }?;
    let version = update.version.clone();
    let exe = std::env::current_exe().ok()?;
    if !can_replace(&exe) || updates::last_attempt(app).as_deref() == Some(version.as_str()) {
        return None;
    }
    *updates::lock(offered) = Some(version.clone());
    let downloading = |percent| Step::Downloading {
        version: version.clone(),
        percent,
    };
    launch.show(downloading(None));

    let last = Mutex::new(Instant::now());
    let bytes = tokio::select! {
        bytes = updates::fetch(update.clone(), |received, total| {
            *updates::lock(&last) = Instant::now();
            launch.show(downloading(percent(received, total)));
        }) => match bytes {
            Ok(bytes) => bytes,
            Err(_) => {
                // All of it came and was refused: the same again at every start helps nobody.
                if updates::lock(&launch.view).step == downloading(Some(100)) {
                    updates::remember_attempt(app, &version);
                }
                return None;
            }
        },
        () = async {
            while updates::lock(&last).elapsed() < STALL_LIMIT {
                sleep(Duration::from_secs(1)).await;
            }
        } => {
            eprintln!("Açılışta güncelleme: indirme durdu");
            return None;
        }
    };
    Some((update, bytes))
}

fn percent(received: u64, total: Option<u64>) -> Option<u8> {
    let total = total.filter(|total| *total > 0)?;
    Some((received.saturating_mul(100) / total).min(100) as u8)
}

/// macOS runs an app opened straight from its download out of a read-only copy;
/// replacing that, or a disk image, would only ask for a password and fail.
fn can_replace(exe: &Path) -> bool {
    !exe.starts_with("/Volumes")
        && !exe
            .components()
            .any(|part| part.as_os_str() == "AppTranslocation")
}

/// What a second start of the app, or a click on a notification, brings forward.
pub(crate) fn bring_forward(app: &AppHandle) {
    if let Some(splash) = app.get_window(LABEL) {
        let _ = splash.set_focus();
    } else {
        show_main(app);
    }
}

fn show_main(app: &AppHandle) {
    if let Some(main) = app.get_window("main") {
        let _ = main.unminimize();
        let _ = main.show();
        let _ = main.set_focus();
    }
}

fn open_main(app: &AppHandle) {
    // The main window first: without a window on screen the app would lose the focus.
    show_main(app);
    if let Some(splash) = app.get_window(LABEL) {
        let _ = splash.destroy();
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_share_is_known_only_with_a_size() {
        assert_eq!(percent(5, None), None);
        assert_eq!(percent(5, Some(0)), None);
        assert_eq!(percent(42, Some(100)), Some(42));
        assert_eq!(percent(120, Some(100)), Some(100));
    }

    #[test]
    fn a_copy_on_a_disk_image_is_left_alone() {
        for (exe, expected) in [
            ("/Applications/Amadeus.app/Contents/MacOS/dashboard-v2", true),
            ("/Volumes/Amadeus/Amadeus.app/Contents/MacOS/dashboard-v2", false),
            ("/private/var/folders/x/AppTranslocation/1/d/Amadeus.app/Contents/MacOS/dashboard-v2", false),
        ] {
            assert_eq!(can_replace(Path::new(exe)), expected, "{exe}");
        }
    }

    #[test]
    fn the_page_reads_these_names() {
        let json = |step| serde_json::to_string(&step).unwrap();
        assert_eq!(json(Step::Checking), r#"{"kind":"checking"}"#);
        assert_eq!(
            json(Step::Downloading {
                version: "1.2.3".into(),
                percent: None
            }),
            r#"{"kind":"downloading","version":"1.2.3","percent":null}"#
        );
    }

    #[test]
    fn either_the_skip_or_the_installation_holds() {
        let launch = Launch::default();
        assert!(launch.may_install());
        launch.skip();
        assert!(launch.may_install(), "too late to skip");

        let launch = Launch::default();
        launch.skip();
        assert!(!launch.may_install());
        assert_eq!(updates::lock(&launch.view).step, Step::Checking);
        tauri::async_runtime::block_on(async {
            timeout(Duration::from_secs(1), launch.skip.notified())
                .await
                .unwrap();
        });
    }
}
