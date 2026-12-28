//! "Sürüm ve güncellemeler": the released app looks for a newer version on the
//! chosen channel, and installs it at its next start (launch.rs) or when the
//! person says so.
//!
//! Each channel is one address on the project's GitHub releases. What is
//! downloaded is installed only if it carries the signature that belongs to the
//! public key in tauri.conf.json. A build that runs from the source checkout
//! shows its version and nothing else: replacing it would lose local work.
use serde::{Deserialize, Serialize};
use std::fs;
use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::time::Duration;
use tauri::ipc::Channel as IpcChannel;
use tauri::{AppHandle, Manager, State};
use tauri_plugin_updater::{Update, UpdaterExt};

/// "owner/name" of the GitHub project whose release workflow built this package.
/// A package built elsewhere has nowhere to look.
const REPOSITORY: Option<&str> = option_env!("AMADEUS_RELEASE_REPO");
const CHECK_TIMEOUT: Duration = Duration::from_secs(20);
pub(crate) const SUPPORTED: bool = cfg!(feature = "standalone") && REPOSITORY.is_some();

const CHECK_FAILED: &str = "Güncelleme bilgisi alınamadı; internet bağlantını kontrol et";
const INSTALL_FAILED: &str = "Güncelleme kurulamadı; kurulu sürüm yerinde duruyor";
const BUSY: &str = "Güncelleme zaten kuruluyor";

#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "lowercase")]
pub(crate) enum ReleaseChannel {
    Stable,
    Beta,
}

impl ReleaseChannel {
    fn url(self, repository: &str) -> String {
        let release = match self {
            Self::Stable => "latest/download",
            // A release that is moved along: always the newest of beta and stable.
            Self::Beta => "download/beta",
        };
        format!("https://github.com/{repository}/releases/{release}/latest.json")
    }

    /// Somebody who installed a beta stays on beta until they choose otherwise.
    fn default_for(version: &str) -> Self {
        // Build metadata ("+…") may hold a "-" of its own.
        let version = version.split('+').next().unwrap_or(version);
        if version.contains('-') {
            Self::Beta
        } else {
            Self::Stable
        }
    }
}

#[derive(Deserialize, Serialize)]
struct Saved {
    channel: ReleaseChannel,
}

#[derive(Default)]
pub(crate) struct Updates {
    found: Mutex<Option<Update>>,
    pub(crate) installing: Mutex<bool>,
}

#[derive(Serialize)]
pub(crate) struct UpdateStatus {
    version: String,
    supported: bool,
    channel: ReleaseChannel,
}

#[derive(Serialize)]
pub(crate) struct UpdateInfo {
    version: String,
    notes: Option<String>,
}

#[derive(Clone, Serialize)]
pub(crate) struct UpdateProgress {
    received: u64,
    total: Option<u64>,
}

fn channel_file(app: &AppHandle) -> Result<PathBuf, String> {
    app.path()
        .app_config_dir()
        .map(|dir| dir.join("update-channel.json"))
        .map_err(|_| "Ayar klasörü bulunamadı".into())
}

fn read_channel(file: &Path, version: &str) -> ReleaseChannel {
    fs::read(file)
        .ok()
        .and_then(|bytes| serde_json::from_slice::<Saved>(&bytes).ok())
        .map_or_else(|| ReleaseChannel::default_for(version), |saved| saved.channel)
}

fn write_channel(file: &Path, channel: ReleaseChannel) -> std::io::Result<()> {
    if let Some(dir) = file.parent() {
        fs::create_dir_all(dir)?;
    }
    let part = file.with_extension("part");
    fs::write(&part, serde_json::to_vec(&Saved { channel })?)?;
    fs::rename(part, file)
}

#[derive(Deserialize, Serialize)]
struct Attempt {
    version: String,
}

fn attempt_file(app: &AppHandle) -> Option<PathBuf> {
    let dir = app.path().app_config_dir().ok()?;
    Some(dir.join("update-attempt.json"))
}

/// The version a start must not install by itself (again): if installing it had
/// worked, it would be this one, and it would no longer be offered.
pub(crate) fn last_attempt(app: &AppHandle) -> Option<String> {
    let bytes = fs::read(attempt_file(app)?).ok()?;
    let attempt: Attempt = serde_json::from_slice(&bytes).ok()?;
    Some(attempt.version)
}

/// False if it could not be written down.
pub(crate) fn remember_attempt(app: &AppHandle, version: &str) -> bool {
    let write = || -> Option<()> {
        let file = attempt_file(app)?;
        fs::create_dir_all(file.parent()?).ok()?;
        let version = version.to_owned();
        fs::write(file, serde_json::to_vec(&Attempt { version }).ok()?).ok()
    };
    write().is_some()
}

fn status(app: &AppHandle) -> Result<UpdateStatus, String> {
    let version = app.package_info().version.to_string();
    Ok(UpdateStatus {
        channel: read_channel(&channel_file(app)?, &version),
        supported: SUPPORTED,
        version,
    })
}

#[tauri::command]
pub(crate) fn update_status(app: AppHandle) -> Result<UpdateStatus, String> {
    status(&app)
}

#[tauri::command]
pub(crate) fn update_set_channel(
    app: AppHandle,
    state: State<'_, Updates>,
    channel: ReleaseChannel,
) -> Result<UpdateStatus, String> {
    write_channel(&channel_file(&app)?, channel)
        .map_err(|_| "Kanal seçimi kaydedilemedi".to_owned())?;
    // What the other channel offered is no longer on offer.
    *lock(&state.found) = None;
    status(&app)
}

#[tauri::command]
pub(crate) async fn update_check(app: AppHandle) -> Result<Option<UpdateInfo>, String> {
    Ok(look(&app).await?.map(|update| UpdateInfo {
        version: update.version,
        notes: update.body.filter(|notes| !notes.trim().is_empty()),
    }))
}

/// The newer version on the chosen channel, or none. Going back from beta to
/// stable never installs an older version: the app waits until stable passes it.
pub(crate) async fn look(app: &AppHandle) -> Result<Option<Update>, String> {
    if !SUPPORTED {
        return Ok(None);
    }
    let channel = status(app)?.channel;
    let address = REPOSITORY
        .and_then(|repository| channel.url(repository).parse().ok())
        .ok_or_else(|| CHECK_FAILED.to_owned())?;
    let exiting = app.clone();
    let update = app
        .updater_builder()
        .endpoints(vec![address])
        .map_err(|_| CHECK_FAILED.to_owned())?
        .timeout(CHECK_TIMEOUT)
        // Windows: the installer cannot replace a program that is running, and
        // the plugin ends this process without the usual exit event.
        .on_before_exit(move || crate::stop_everything(&exiting))
        .build()
        .map_err(|error| failed(CHECK_FAILED, &error))?
        .check()
        .await
        .map_err(|error| failed(CHECK_FAILED, &error))?;
    // The person may have changed the channel while this was on its way.
    if status(app)?.channel != channel {
        return Ok(None);
    }
    *lock(&app.state::<Updates>().found) = update.clone();
    Ok(update)
}

/// Downloads and installs `version`, which the last check found, then opens it.
#[tauri::command]
pub(crate) async fn update_install(
    app: AppHandle,
    state: State<'_, Updates>,
    version: String,
    language: String,
    on_progress: IpcChannel<UpdateProgress>,
) -> Result<(), String> {
    let _busy = Busy::take(&state.installing)?;
    let update = lock(&state.found)
        .clone()
        // What is installed is what the person was shown.
        .filter(|update| update.version == version)
        .ok_or("Kurulacak güncelleme yok; yeniden kontrol et")?;
    let bytes = fetch(update.clone(), |received, total| {
        let _ = on_progress.send(UpdateProgress { received, total });
    })
    .await?;
    put_in_place(&app, update, bytes, Some(language)).await
}

/// The package, only if its signature is right.
pub(crate) async fn fetch(
    mut update: Update,
    on_progress: impl Fn(u64, Option<u64>),
) -> Result<Vec<u8>, String> {
    // The check's short limit would cut off the download.
    update.timeout = None;
    let mut received = 0;
    update
        .download(
            |chunk, total| {
                received += chunk as u64;
                on_progress(received, total);
            },
            || {},
        )
        .await
        .map_err(|error| failed("Güncelleme indirilemedi ya da imzası doğrulanamadı", &error))
}

/// Installs what `fetch` brought and opens it. After Ok this copy is closing.
pub(crate) async fn put_in_place(
    app: &AppHandle,
    update: Update,
    bytes: Vec<u8>,
    language: Option<String>,
) -> Result<(), String> {
    // Without this note a version that does not install would be tried at every start.
    if !remember_attempt(app, &update.version) {
        return Err(failed(INSTALL_FAILED, &"deneme kaydedilemedi"));
    }
    #[cfg(windows)]
    let dir = update_dir(app);
    #[cfg(not(windows))]
    let _ = language;
    let handed_over = tauri::async_runtime::spawn_blocking(move || {
        #[cfg(windows)]
        if let Some(dir) = dir {
            match crate::finish_update::hand_over(&dir, &bytes, language.as_deref()) {
                Ok(()) => return Ok(true),
                Err(error) => eprintln!("Güncelleme arkada kurulamıyor: {error}"),
            }
        }
        // On Windows this starts the installer, without a window, and does not come back.
        update.install(bytes).map(|()| false)
    })
    .await
    .map_err(|_| INSTALL_FAILED.to_owned())?
    .map_err(|error| failed(INSTALL_FAILED, &error));
    // The services were already stopped for it: this version has to start anew.
    #[cfg(windows)]
    if handed_over.is_err() {
        app.request_restart();
    }
    let handed_over = handed_over?;
    *lock(&app.state::<Updates>().found) = None;
    if handed_over {
        app.exit(0);
        return Ok(());
    }
    crate::relaunch::relaunch(app)
        .map_err(|_| "Güncelleme kuruldu; uygulamayı kapatıp yeniden aç".into())
}

/// Windows: where the installer and the copy that runs it are put.
#[cfg(windows)]
fn update_dir(app: &AppHandle) -> Option<PathBuf> {
    Some(app.path().app_local_data_dir().ok()?.join(crate::finish_update::FOLDER))
}

/// Removes what the last update left, once the copy that installed it is gone.
pub(crate) async fn clean_up(app: &AppHandle) {
    #[cfg(windows)]
    {
        tokio::time::sleep(Duration::from_secs(30)).await;
        let Some(dir) = update_dir(app) else { return };
        let state = app.state::<Updates>();
        // Not while the next one is being put there.
        let Ok(_busy) = Busy::take(&state.installing) else {
            return;
        };
        let _ = tauri::async_runtime::spawn_blocking(move || fs::remove_dir_all(dir)).await;
    }
    #[cfg(not(windows))]
    let _ = app;
}

fn failed(shown: &str, error: &dyn std::fmt::Display) -> String {
    eprintln!("Güncelleme: {error}");
    shown.to_owned()
}

pub(crate) fn lock<T>(mutex: &Mutex<T>) -> std::sync::MutexGuard<'_, T> {
    mutex.lock().unwrap_or_else(|error| error.into_inner())
}

/// One installation at a time, whatever way it ends.
pub(crate) struct Busy<'a>(&'a Mutex<bool>);

impl<'a> Busy<'a> {
    pub(crate) fn take(flag: &'a Mutex<bool>) -> Result<Self, String> {
        let mut busy = lock(flag);
        if *busy {
            return Err(BUSY.into());
        }
        *busy = true;
        Ok(Self(flag))
    }
}

impl Drop for Busy<'_> {
    fn drop(&mut self) {
        *lock(self.0) = false;
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_beta_version_starts_on_the_beta_channel() {
        for (version, channel) in [
            ("1.2.0", ReleaseChannel::Stable),
            ("1.2.0-beta.3", ReleaseChannel::Beta),
            ("1.2.0+build-7", ReleaseChannel::Stable),
        ] {
            assert_eq!(ReleaseChannel::default_for(version), channel, "{version}");
        }
    }

    #[test]
    fn the_choice_is_kept_and_a_broken_file_means_the_default() {
        let dir = std::env::temp_dir().join(format!("amadeus-channel-{}", std::process::id()));
        let file = dir.join("deep/update-channel.json");
        assert_eq!(read_channel(&file, "1.0.0"), ReleaseChannel::Stable);
        write_channel(&file, ReleaseChannel::Beta).unwrap();
        assert_eq!(read_channel(&file, "1.0.0"), ReleaseChannel::Beta);
        fs::write(&file, b"{\"channel\":\"nightly\"}").unwrap();
        assert_eq!(read_channel(&file, "1.0.0-beta.1"), ReleaseChannel::Beta);
        fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn channels_are_https_addresses_of_the_same_project() {
        assert_eq!(
            ReleaseChannel::Stable.url("someone/amadeus"),
            "https://github.com/someone/amadeus/releases/latest/download/latest.json"
        );
        assert_eq!(
            ReleaseChannel::Beta.url("someone/amadeus"),
            "https://github.com/someone/amadeus/releases/download/beta/latest.json"
        );
    }

    #[test]
    fn a_second_installation_waits_for_the_first() {
        let flag = Mutex::new(false);
        let first = Busy::take(&flag).unwrap();
        assert!(Busy::take(&flag).is_err());
        drop(first);
        assert!(Busy::take(&flag).is_ok());
    }

    /// The whole way with a real package: looked up, downloaded, its signature
    /// checked against the key in tauri.conf.json, and put in the place of an
    /// older copy. No window, and nothing outside a temp folder.
    /// UPDATE_PACKAGE=<…app.tar.gz> cargo test a_signed_package -- --ignored
    #[cfg(target_os = "macos")]
    #[test]
    #[ignore = "Needs a package built with the release key"]
    fn a_signed_package_replaces_the_installed_copy_and_a_changed_one_does_not() {
        use std::io::{Read, Write};
        let package = PathBuf::from(std::env::var("UPDATE_PACKAGE").unwrap());
        let signature = fs::read_to_string(format!("{}.sig", package.display())).unwrap();
        let good = fs::read(&package).unwrap();
        let mut changed = good.clone();
        let middle = changed.len() / 2;
        changed[middle] ^= 1;

        let server = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let origin = format!("http://{}", server.local_addr().unwrap());
        let platform = |path: &str| {
            serde_json::json!({ "signature": signature.trim(), "url": format!("{origin}/{path}") })
        };
        let list = |path: &str| {
            serde_json::to_vec(&serde_json::json!({
                "version": "0.2.0-beta.1",
                "notes": "",
                "platforms": { "darwin-aarch64": platform(path), "darwin-x86_64": platform(path) },
            }))
            .unwrap()
        };
        let answers = std::collections::HashMap::from([
            ("/good.json", list("good.tar.gz")),
            ("/changed.json", list("changed.tar.gz")),
            ("/good.tar.gz", good),
            ("/changed.tar.gz", changed),
        ]);
        std::thread::spawn(move || {
            for stream in server.incoming() {
                let mut stream = stream.unwrap();
                let mut head = [0; 4096];
                let read = stream.read(&mut head).unwrap();
                let head = String::from_utf8_lossy(&head[..read]).into_owned();
                let body = &answers[head.split(' ').nth(1).unwrap()];
                let _ = write!(stream, "HTTP/1.1 200 OK\r\nContent-Length: {}\r\nConnection: close\r\n\r\n", body.len());
                let _ = stream.write_all(body);
            }
        });

        let dir = std::env::temp_dir().join(format!("amadeus-update-{}", std::process::id()));
        let installed = dir.join("Amadeus.app");
        fs::create_dir_all(installed.join("Contents/MacOS")).unwrap();
        fs::write(installed.join("Contents/old"), "old").unwrap();

        let config: serde_json::Value =
            serde_json::from_str(include_str!("../tauri.conf.json")).unwrap();
        let mut context = tauri::test::mock_context(tauri::test::noop_assets());
        context.config_mut().plugins.0.insert(
            "updater".into(),
            config["plugins"]["updater"].clone(),
        );
        let app = tauri::test::mock_builder()
            .plugin(tauri_plugin_updater::Builder::new().build())
            .build(context)
            .unwrap();
        let offer = |list: &str| {
            let update = app
                .updater_builder()
                .endpoints(vec![format!("{origin}/{list}").parse().unwrap()])
                .unwrap()
                .executable_path(installed.join("Contents/MacOS/dashboard-v2"))
                .build()
                .unwrap();
            tauri::async_runtime::block_on(async move { update.check().await.unwrap().unwrap() })
        };

        let update = offer("changed.json");
        assert!(tauri::async_runtime::block_on(update.download(|_, _| {}, || {})).is_err());
        assert!(installed.join("Contents/old").is_file());

        let update = offer("good.json");
        let bytes = tauri::async_runtime::block_on(update.download(|_, _| {}, || {})).unwrap();
        update.install(bytes).unwrap();
        assert!(!installed.join("Contents/old").exists());
        assert!(installed.join("Contents/Resources/runtime/backend/dist/main.js").is_file());
        let sealed = std::process::Command::new("/usr/bin/codesign")
            .args(["--verify", "--deep", "--strict"])
            .arg(&installed)
            .status()
            .unwrap();
        assert!(sealed.success());
        fs::remove_dir_all(dir).unwrap();
    }
}
