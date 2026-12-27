//! "Yeniden başlat" for the storage-access warning.
//!
//! macOS ties the app's file permissions (TCC) to how it was opened: a clean
//! LaunchServices launch, as when the person quits (Cmd+Q) and opens it again.
//! `app.restart()` starts the binary as a child of the old process, which keeps
//! the broken state, so this starts a detached helper that waits for the old
//! process to end and then runs `/usr/bin/open <bundle>`.
use std::ffi::OsString;
use std::io;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};

/// The path and the pid are argv ($1 = pid, $2 = bundle), never part of this text.
/// The wait is finite: 150 x 0.2 s = 30 s.
const HELPER_SCRIPT: &str = "pid=\"$1\"; bundle=\"$2\"; n=0; \
while kill -0 \"$pid\" 2>/dev/null && [ \"$n\" -lt 150 ]; do sleep 0.2; n=$((n+1)); done; \
exec /usr/bin/open \"$bundle\"";

const NOT_A_BUNDLE: &str = "Bu sürüm kendini yeniden başlatamıyor; uygulamayı kapatıp açın";

static RELAUNCHING: AtomicBool = AtomicBool::new(false);

/// `<X>.app` when `exe` is `<X>.app/Contents/MacOS/<binary>`; None for a plain
/// binary (a development build) or a relative path.
pub(crate) fn app_bundle_path(exe: &Path) -> Option<PathBuf> {
    if !exe.is_absolute() {
        return None;
    }
    let macos = exe.parent()?;
    let contents = macos.parent()?;
    let bundle = contents.parent()?;
    let named_right = macos.file_name()? == "MacOS"
        && contents.file_name()? == "Contents"
        && bundle
            .extension()
            .is_some_and(|extension| extension == "app");
    named_right.then(|| bundle.to_path_buf())
}

/// The arguments of `/bin/sh` for the helper: `-c <script> relaunch <pid> <bundle>`.
pub(crate) fn helper_args(bundle: &Path, pid: u32) -> Vec<OsString> {
    vec![
        "-c".into(),
        HELPER_SCRIPT.into(),
        "relaunch".into(),
        pid.to_string().into(),
        bundle.as_os_str().to_owned(),
    ]
}

/// Starts the helper once. A second call while one is running does nothing and
/// answers Ok. If the helper cannot start, the claim is released and the error
/// returned, so the caller must not quit.
pub(crate) fn start_helper(
    claim: &AtomicBool,
    exe: &Path,
    pid: u32,
    spawn: impl FnOnce(&[OsString]) -> io::Result<()>,
) -> Result<bool, String> {
    let bundle = app_bundle_path(exe).ok_or_else(|| NOT_A_BUNDLE.to_owned())?;
    if claim
        .compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
        .is_err()
    {
        return Ok(false);
    }
    match spawn(&helper_args(&bundle, pid)) {
        Ok(()) => Ok(true),
        Err(error) => {
            claim.store(false, Ordering::SeqCst);
            Err(format!("Yeniden başlatma başlatılamadı: {error}"))
        }
    }
}

#[cfg(unix)]
fn spawn_detached(args: &[OsString]) -> io::Result<()> {
    use std::os::unix::process::CommandExt;
    use std::process::{Command, Stdio};
    // Its own process group: it must outlive the app that starts it.
    Command::new("/bin/sh")
        .args(args)
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .process_group(0)
        .spawn()
        .map(drop)
}

#[cfg(not(unix))]
fn spawn_detached(_args: &[OsString]) -> io::Result<()> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "desteklenmiyor"))
}

/// Main window only (also enforced by the capability file). Quits the app after
/// the helper started; the normal exit path stops the gateway and the backend.
#[tauri::command]
pub async fn relaunch_app(window: tauri::Window, app: tauri::AppHandle) -> Result<(), String> {
    if window.label() != "main" {
        return Err("Bu komut yalnız ana pencereden çalışır".into());
    }
    relaunch(&app)
}

pub(crate) fn relaunch(app: &tauri::AppHandle) -> Result<(), String> {
    if !cfg!(target_os = "macos") {
        // The file permissions this helper is for exist only on macOS.
        app.request_restart();
        return Ok(());
    }
    let exe = std::env::current_exe().map_err(|_| "Uygulamanın yolu okunamadı".to_owned())?;
    if start_helper(&RELAUNCHING, &exe, std::process::id(), spawn_detached)? {
        app.exit(0);
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::cell::Cell;

    fn exe() -> PathBuf {
        PathBuf::from("/Applications/Amadeus.app/Contents/MacOS/amadeus")
    }

    #[test]
    fn finds_the_bundle_of_a_packaged_binary() {
        assert_eq!(
            app_bundle_path(&exe()),
            Some(PathBuf::from("/Applications/Amadeus.app"))
        );
        assert_eq!(
            app_bundle_path(Path::new("/Users/a b/My $App.app/Contents/MacOS/x")),
            Some(PathBuf::from("/Users/a b/My $App.app"))
        );
    }

    #[test]
    fn a_plain_or_misplaced_binary_has_no_bundle() {
        for path in [
            "/repo/target/debug/amadeus",
            "/Applications/Amadeus.app/Contents/amadeus",
            "/Applications/Amadeus.app/Contents/Resources/amadeus",
            "/Applications/Amadeus/Contents/MacOS/amadeus",
            "Amadeus.app/Contents/MacOS/amadeus",
            "/amadeus",
        ] {
            assert_eq!(app_bundle_path(Path::new(path)), None, "{path}");
        }
    }

    #[test]
    fn path_and_pid_travel_as_arguments_not_script_text() {
        let bundle = Path::new("/Users/x/it's \"odd\" $(rm -rf ~).app");
        let args = helper_args(bundle, 4242);
        assert_eq!(args[0], OsString::from("-c"));
        assert_eq!(args[1], OsString::from(HELPER_SCRIPT));
        assert_eq!(args[3], OsString::from("4242"));
        assert_eq!(args[4], bundle.as_os_str());
        assert_eq!(args.len(), 5);
        let script = HELPER_SCRIPT;
        assert!(!script.contains("4242") && !script.contains("odd"));
        assert!(script.contains("/usr/bin/open"));
    }

    #[test]
    fn the_helper_script_is_valid_shell_and_is_not_run() {
        use std::io::Write;
        use std::process::{Command, Stdio};
        let mut child = Command::new("/bin/sh")
            .arg("-n")
            .stdin(Stdio::piped())
            .spawn()
            .expect("sh");
        child
            .stdin
            .take()
            .unwrap()
            .write_all(HELPER_SCRIPT.as_bytes())
            .unwrap();
        assert!(child.wait().unwrap().success());
    }

    #[test]
    fn a_second_press_starts_no_second_helper() {
        let claim = AtomicBool::new(false);
        let spawned = Cell::new(0);
        let spawn = |_: &[OsString]| {
            spawned.set(spawned.get() + 1);
            Ok(())
        };
        assert_eq!(start_helper(&claim, &exe(), 1, spawn), Ok(true));
        assert_eq!(start_helper(&claim, &exe(), 1, spawn), Ok(false));
        assert_eq!(spawned.get(), 1);
    }

    #[test]
    fn a_helper_that_cannot_start_is_an_error_and_can_be_retried() {
        let claim = AtomicBool::new(false);
        let fail = |_: &[OsString]| Err(io::Error::other("yok"));
        assert!(start_helper(&claim, &exe(), 1, fail).is_err());
        assert!(!claim.load(Ordering::SeqCst));
        assert_eq!(
            start_helper(&claim, &exe(), 1, |_: &[OsString]| Ok(())),
            Ok(true)
        );
    }

    #[test]
    fn a_non_bundle_binary_is_refused_with_the_plain_message_and_spawns_nothing() {
        let claim = AtomicBool::new(false);
        let spawned = Cell::new(false);
        let result = start_helper(
            &claim,
            Path::new("/repo/target/debug/amadeus"),
            1,
            |_: &[OsString]| {
                spawned.set(true);
                Ok(())
            },
        );
        assert_eq!(result, Err(NOT_A_BUNDLE.to_owned()));
        assert!(!spawned.get());
        assert!(!claim.load(Ordering::SeqCst));
    }
}
