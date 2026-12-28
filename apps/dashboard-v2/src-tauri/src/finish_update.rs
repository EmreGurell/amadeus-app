//! Windows: puts an update in place without showing its setup window.
//!
//! A running program cannot be replaced there. So the app copies itself next to
//! the downloaded installer and starts that copy with `--finish-update`: it
//! shows the small window ("Kuruluyor…"), waits until the app is gone, runs the
//! installer silently and opens the new version. The copy has another file name,
//! because the installer ends every program that is named like the app.
//!
//! The installer's signature was checked before it got here (updates.rs).
//!
//! The first installation looks the same: the installer unpacks the app's exe,
//! starts it with `--install`, and the same window runs the installer once more
//! without a window of its own (windows/installer-hooks.nsh).
use std::ffi::OsString;
use std::fs;
use std::io::{self, BufRead, BufReader, Read, Write};
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::mpsc;
use std::sync::Once;
use std::time::{Duration, Instant};

const UPDATE: &str = "--finish-update";
const INSTALL: &str = "--install";
const READY: &str = "ready";
/// In the app's local data folder.
pub(crate) const FOLDER: &str = "update";
/// Held open by the copy for as long as it works.
const MARK: &str = "running";
/// For the copy to come up; a virus scanner may read all of it first.
const READY_LIMIT: Duration = Duration::from_secs(20);
/// The window is not worth more waiting than this.
const PAGE_LIMIT: Duration = Duration::from_secs(6);
/// For the app and its services to end.
const EXIT_LIMIT: Duration = Duration::from_secs(60);
const FREE_LIMIT: Duration = Duration::from_secs(20);

#[derive(Debug, PartialEq)]
pub(crate) struct Job {
    /// The first installation, or one over an installed copy by hand.
    first: bool,
    installer: PathBuf,
    app: PathBuf,
    language: String,
}

/// Only a known language goes into the page's address.
fn known(language: Option<&str>) -> &'static str {
    match language {
        Some("tr") => "tr",
        _ => "en",
    }
}

impl Job {
    pub(crate) fn from_args(args: impl IntoIterator<Item = OsString>) -> Option<Self> {
        let mut args = args.into_iter().skip(1);
        let first = match args.next()?.to_str()? {
            UPDATE => false,
            INSTALL => true,
            _ => return None,
        };
        Some(Self {
            first,
            installer: args.next()?.into(),
            app: args.next()?.into(),
            language: known(args.next().as_deref().and_then(|value| value.to_str())).into(),
        })
    }

    fn args(&self) -> [OsString; 4] {
        [
            if self.first { INSTALL } else { UPDATE }.into(),
            self.installer.clone().into(),
            self.app.clone().into(),
            self.language.clone().into(),
        ]
    }
}

/// Starts the copy and comes back when its window is there. The caller then
/// ends the app; that also ends the pipe the copy waits on.
pub(crate) fn hand_over(dir: &Path, bytes: &[u8], language: Option<&str>) -> io::Result<()> {
    if !bytes.starts_with(b"MZ") {
        return Err(io::Error::other("not an installer"));
    }
    let app = std::env::current_exe()?;
    // Left by the update before; what is still in use fails below.
    let _ = fs::remove_dir_all(dir);
    fs::create_dir_all(dir)?;
    let job = Job {
        first: false,
        installer: dir.join("setup.exe"),
        language: known(language).into(),
        app,
    };
    fs::write(&job.installer, bytes)?;
    let copy = dir.join("amadeus-update.exe");
    fs::copy(&job.app, &copy)?;

    let mut child = Command::new(copy)
        .args(job.args())
        .current_dir(dir)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::null())
        .spawn()?;
    let said = child
        .stdout
        .take()
        .ok_or_else(|| io::Error::other("no output"))?;
    let (send, receive) = mpsc::channel();
    std::thread::spawn(move || {
        let mut line = String::new();
        let _ = BufReader::new(said).read_line(&mut line);
        let _ = send.send(line.trim() == READY);
    });
    if receive.recv_timeout(READY_LIMIT) != Ok(true) {
        let _ = child.kill();
        let _ = child.wait();
        return Err(io::Error::other("the copy did not start"));
    }
    // Open until this process ends.
    std::mem::forget(child.stdin.take());
    Ok(())
}

/// The copy's whole life. `context` is the app's own, without its windows.
#[cfg(windows)]
pub(crate) fn run(job: Job, mut context: tauri::Context) -> Result<(), tauri::Error> {
    // Before the app hears "ready". Without it: another copy is at work.
    let folder = std::env::current_exe()?.with_file_name("");
    let mark = hold(&folder.join(MARK))?;
    context.config_mut().app.windows.clear();
    tauri::Builder::default()
        .setup(move |app| {
            let step = if job.first { "first" } else { "installing" };
            let page = format!("splash.html?step={step}&language={}", job.language);
            // A data folder of its own: the app's belongs to the app.
            let window = crate::launch::window(app.handle(), &page)
                .data_directory(folder.join("webview"))
                .on_page_load(|window, load| {
                    if load.event() == tauri::webview::PageLoadEvent::Finished {
                        let _ = window.show();
                        let _ = window.set_focus();
                        say_ready();
                    }
                })
                .build();
            if window.is_err() {
                say_ready();
            }
            std::thread::spawn(|| {
                std::thread::sleep(PAGE_LIMIT);
                say_ready();
            });
            let handle = app.handle().clone();
            std::thread::spawn(move || {
                if let Err(error) = work(&job, mark) {
                    let _ = fs::write(folder.join("error.txt"), error.to_string());
                    if job.first {
                        // The installer then shows its own window, which can say what is wrong.
                        std::process::exit(1);
                    }
                }
                handle.exit(0);
            });
            Ok(())
        })
        .build(context)?
        .run(|_, event| {
            // Closing the window must not stop the installation halfway.
            if let tauri::RunEvent::WindowEvent {
                event: tauri::WindowEvent::CloseRequested { api, .. },
                ..
            } = event
            {
                api.prevent_close();
            }
        });
    Ok(())
}

/// Whether a copy is replacing the app right now. An app that opened in the
/// middle of it would keep files in use, and the versions would be mixed.
#[cfg(windows)]
pub(crate) fn is_running(identifier: &str) -> bool {
    std::env::var_os("LOCALAPPDATA")
        .is_some_and(|dir| in_use(&Path::new(&dir).join(identifier).join(FOLDER).join(MARK)))
}

/// Open for nobody else; it ends with the process, whatever way that ends.
#[cfg(windows)]
fn hold(mark: &Path) -> io::Result<fs::File> {
    use std::os::windows::fs::OpenOptionsExt;
    fs::OpenOptions::new()
        .write(true)
        .create(true)
        .truncate(true)
        .share_mode(0)
        .open(mark)
}

#[cfg(not(windows))]
fn hold(mark: &Path) -> io::Result<fs::File> {
    fs::File::create(mark)
}

fn say_ready() {
    static ONCE: Once = Once::new();
    ONCE.call_once(|| {
        let _ = writeln!(io::stdout(), "{READY}");
        let _ = io::stdout().flush();
    });
}

fn work(job: &Job, mark: fs::File) -> io::Result<()> {
    let (send, receive) = mpsc::channel();
    std::thread::spawn(move || {
        let _ = io::stdin().read_to_end(&mut Vec::new());
        let _ = send.send(());
    });
    // Still running: then there is nothing to replace and nothing to open.
    receive
        .recv_timeout(EXIT_LIMIT)
        .map_err(|_| io::Error::other("the app did not end"))?;
    #[cfg(windows)]
    if job.first {
        // An installed copy that is open ends the usual way, with its services.
        if let Some(name) = job.app.file_name().filter(|_| job.app.exists()) {
            let _ = crate::services::taskkill(&["/IM", &name.to_string_lossy()]);
        }
    }
    let installed = install(job);
    drop(mark);
    if job.first && installed.is_err() {
        return installed;
    }
    // The new version, or the old one if it could not be replaced.
    Command::new(&job.app)
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .spawn()?;
    installed
}

fn install(job: &Job) -> io::Result<()> {
    let folder = job
        .app
        .parent()
        .ok_or_else(|| io::Error::other("no folder"))?;
    // A silent installer passes over a file that is in use and leaves a mixture
    // of two versions, so it starts only when none is.
    if !wait_until_free(folder, FREE_LIMIT) {
        return Err(io::Error::other("files of the app are in use"));
    }
    let mut installer = Command::new(&job.installer);
    installer.arg("/S");
    // Its shortcuts are there already, or were removed on purpose.
    if job.app.exists() {
        installer.arg("/UPDATE");
    }
    let status = installer.status()?;
    if status.success() {
        Ok(())
    } else {
        Err(io::Error::other(format!("installer: {status}")))
    }
}

fn wait_until_free(folder: &Path, limit: Duration) -> bool {
    let end = Instant::now() + limit;
    let mut programs = Vec::new();
    collect_programs(folder, &mut programs);
    loop {
        programs.retain(|file| in_use(file));
        if programs.is_empty() {
            return true;
        }
        if Instant::now() >= end {
            return false;
        }
        std::thread::sleep(Duration::from_millis(300));
    }
}

fn collect_programs(folder: &Path, found: &mut Vec<PathBuf>) {
    for entry in fs::read_dir(folder).into_iter().flatten().flatten() {
        let path = entry.path();
        match entry.file_type() {
            Ok(kind) if kind.is_dir() => collect_programs(&path, found),
            Ok(kind) if kind.is_file() => {
                let program = path.extension().is_some_and(|extension| {
                    ["exe", "dll", "node"]
                        .iter()
                        .any(|one| extension.eq_ignore_ascii_case(one))
                });
                if program {
                    found.push(path);
                }
            }
            _ => {}
        }
    }
}

fn in_use(file: &Path) -> bool {
    const SHARING_VIOLATION: i32 = 32;
    const LOCK_VIOLATION: i32 = 33;
    cfg!(windows)
        && fs::OpenOptions::new()
            .write(true)
            .open(file)
            .is_err_and(|error| {
                matches!(
                    error.raw_os_error(),
                    Some(SHARING_VIOLATION | LOCK_VIOLATION)
                )
            })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_copy_reads_what_the_app_wrote() {
        for first in [false, true] {
            let job = Job {
                first,
                installer: "C:/Users/a b/setup.exe".into(),
                app: "C:/Users/a b/Amadeus/dashboard-v2.exe".into(),
                language: "tr".into(),
            };
            let args = std::iter::once("copy.exe".into()).chain(job.args());
            assert_eq!(Job::from_args(args), Some(job));
        }
    }

    #[test]
    fn a_usual_start_is_no_job() {
        for args in [
            &["app"][..],
            &["app", "C:/x"],
            &["app", UPDATE],
            &["app", INSTALL, "only.exe"],
        ] {
            assert_eq!(
                Job::from_args(args.iter().map(OsString::from)),
                None,
                "{args:?}"
            );
        }
    }

    #[test]
    fn an_unknown_language_never_reaches_the_address() {
        assert_eq!(known(Some("tr")), "tr");
        assert_eq!(known(Some("en&step=x")), "en");
        assert_eq!(known(None), "en");
    }

    #[test]
    fn what_is_no_program_is_refused_before_anything_is_written() {
        let dir = std::env::temp_dir().join(format!("amadeus-finish-{}", std::process::id()));
        assert!(hand_over(&dir, b"PK..", None).is_err());
        assert!(!dir.exists());
    }

    #[test]
    fn programs_are_found_in_every_folder() {
        let dir = std::env::temp_dir().join(format!("amadeus-programs-{}", std::process::id()));
        fs::create_dir_all(dir.join("runtime/deep")).unwrap();
        for name in [
            "app.exe",
            "runtime/node.EXE",
            "runtime/deep/x.node",
            "runtime/readme.txt",
        ] {
            fs::write(dir.join(name), "").unwrap();
        }
        let mut found = Vec::new();
        collect_programs(&dir, &mut found);
        assert_eq!(found.len(), 3, "{found:?}");
        assert!(wait_until_free(&dir, Duration::ZERO));
        // Windows only: a file somebody holds open without sharing.
        #[cfg(windows)]
        {
            use std::os::windows::fs::OpenOptionsExt;
            let held = fs::OpenOptions::new()
                .read(true)
                .share_mode(0)
                .open(dir.join("app.exe"))
                .unwrap();
            assert!(!wait_until_free(&dir, Duration::from_millis(400)));
            drop(held);
            assert!(wait_until_free(&dir, Duration::ZERO));
        }
        fs::remove_dir_all(dir).unwrap();
    }
}
