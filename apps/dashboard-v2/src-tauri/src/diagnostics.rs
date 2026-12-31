//! "Tanı paketi" (H9.4): runs `amadeus diagnose` (in the released app its own
//! gateway, which knows the same word), writes what it prints into ~/Downloads and shows the file in the Finder. The command works with the
//! gateway and the backend down, and sends nothing anywhere.
use crate::api::{DEFAULT_BACKEND_URL, DEFAULT_GATEWAY_URL};
use std::io::Read;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

const TIMEOUT: Duration = Duration::from_secs(40);
const MAX_BYTES: u64 = 2 * 1024 * 1024;

fn command_path(home: &Path) -> PathBuf {
    home.join(".local/bin/amadeus")
}

/// The program and what tells it where to look.
fn command(app: &tauri::AppHandle, home: &Path) -> Result<(PathBuf, Vec<String>), String> {
    if !cfg!(feature = "standalone") {
        return Ok((command_path(home), Vec::new()));
    }
    let resources = tauri::Manager::path(app)
        .resource_dir()
        .map_err(|_| "Tanı komutu başlatılamadı".to_owned())?;
    let program = crate::bundled::Runtime::new(&resources, home).gateway_program();
    let args = ["-packaged", "-gateway", DEFAULT_GATEWAY_URL, "-backend", DEFAULT_BACKEND_URL];
    Ok((program, args.map(str::to_owned).to_vec()))
}

/// The environment is not handed on, it may hold keys; these are where things are.
fn places(child: &mut Command, home: &Path) {
    child.env_clear().env("HOME", home);
    if cfg!(windows) {
        for name in [
            "PATH", "PATHEXT", "SystemRoot", "SystemDrive", "ComSpec", "USERPROFILE", "USERNAME", "APPDATA",
            "LOCALAPPDATA", "ProgramFiles", "TEMP", "TMP",
        ] {
            if let Some(value) = std::env::var_os(name) {
                child.env(name, value);
            }
        }
    } else {
        child.env("PATH", "/usr/bin:/bin:/usr/sbin:/sbin:/opt/homebrew/bin");
    }
}

/// Runs the command and answers its output. Blocking; a command over the time
/// or the size limit is killed.
fn collect(
    program: &Path,
    more: &[String],
    home: &Path,
    app_version: &str,
    timeout: Duration,
) -> Result<Vec<u8>, String> {
    let mut child = Command::new(program);
    places(&mut child, home);
    #[cfg(windows)]
    {
        use std::os::windows::process::CommandExt;
        child.creation_flags(0x0800_0000); // CREATE_NO_WINDOW
    }
    let mut child = child
        .args(["diagnose", "-app-version", app_version])
        .args(more)
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::null())
        .spawn()
        .map_err(|error| match error.kind() {
            std::io::ErrorKind::NotFound => "amadeus komutu bu bilgisayarda yok".to_owned(),
            _ => "Tanı komutu başlatılamadı".to_owned(),
        })?;
    let failed = || "Tanı komutu tamamlanamadı".to_owned();
    // The reader stops past the limit and closes the pipe, which ends a
    // command that keeps on writing.
    let stdout = child.stdout.take().ok_or_else(failed)?;
    let (sender, receiver) = std::sync::mpsc::channel();
    std::thread::spawn(move || {
        let mut bytes = Vec::new();
        let read = stdout.take(MAX_BYTES + 1).read_to_end(&mut bytes);
        let _ = sender.send(read.map(|_| bytes));
    });
    let deadline = Instant::now() + timeout;
    let status = loop {
        match child.try_wait() {
            Ok(Some(status)) => break status,
            Ok(None) if Instant::now() < deadline => {
                std::thread::sleep(Duration::from_millis(50));
            }
            _ => {
                let _ = child.kill();
                let _ = child.wait();
                return Err("Tanı komutu zamanında bitmedi".into());
            }
        }
    };
    // Not a join: a process it left behind may keep the pipe open.
    let bytes = receiver
        .recv_timeout(Duration::from_secs(2))
        .map_err(|_| failed())?
        .map_err(|_| failed())?;
    if !status.success() || bytes.is_empty() || bytes.len() as u64 > MAX_BYTES {
        return Err(failed());
    }
    Ok(bytes)
}

/// Main window only (also enforced by the capability file). Answers the name
/// of the file written.
#[tauri::command]
pub async fn diagnostics_export(
    window: tauri::Window,
    app: tauri::AppHandle,
) -> Result<String, String> {
    if window.label() != "main" {
        return Err("Bu komut yalnız ana pencereden çalışır".into());
    }
    let home = std::env::var_os("HOME")
        .filter(|home| !home.is_empty())
        .map(PathBuf::from)
        .ok_or_else(|| "HOME ortam değişkeni bulunamadı".to_owned())?;
    let version = app.package_info().version.to_string();
    let source = home.clone();
    let (program, more) = command(&app, &home)?;
    let bytes = tokio::task::spawn_blocking(move || collect(&program, &more, &source, &version, TIMEOUT))
        .await
        .map_err(|_| "Tanı komutu tamamlanamadı".to_owned())??;

    let downloads = home.join("Downloads");
    std::fs::create_dir_all(&downloads).map_err(|_| "İndirilenler klasörü açılamadı".to_owned())?;
    let stamp = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |elapsed| elapsed.as_secs());
    let path =
        crate::desktop::write_download(&downloads, &format!("amadeus-tani-{stamp}.txt"), &bytes)?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        if std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o600)).is_err() {
            let _ = std::fs::remove_file(&path);
            return Err("Tanı paketi kaydedilemedi".into());
        }
    }
    #[cfg(target_os = "macos")]
    let _ = Command::new("/usr/bin/open").arg("-R").arg(&path).spawn();
    #[cfg(windows)]
    let _ = Command::new("explorer.exe").arg("/select,").arg(&path).spawn();
    Ok(path
        .file_name()
        .map(|name| name.to_string_lossy().into_owned())
        .unwrap_or_default())
}

#[cfg(all(test, unix))]
mod tests {
    use super::*;
    use std::os::unix::fs::PermissionsExt;

    fn home_with(name: &str, script: Option<&str>) -> PathBuf {
        let home = std::env::temp_dir().join(format!("amadeus-diag-{}-{name}", std::process::id()));
        let _ = std::fs::remove_dir_all(&home);
        std::fs::create_dir_all(home.join(".local/bin")).unwrap();
        if let Some(script) = script {
            let path = command_path(&home);
            std::fs::write(&path, script).unwrap();
            std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o755)).unwrap();
        }
        home
    }

    #[test]
    fn takes_the_commands_output_and_passes_the_version_as_data() {
        let home = home_with("ok", Some("#!/bin/sh\necho \"$1|$2|$3|$SECRET\"\n"));
        std::env::set_var("SECRET", "gizli");
        assert_eq!(
            collect(&command_path(&home), &[], &home, "0.1.0; ls", TIMEOUT).unwrap(),
            b"diagnose|-app-version|0.1.0; ls|\n"
        );
        let _ = std::fs::remove_dir_all(home);
    }

    #[test]
    fn a_command_that_hangs_or_floods_is_stopped() {
        for (name, script, limit) in [
            ("hangs", "#!/bin/sh\nexec sleep 30\n", 300),
            ("leaves", "#!/bin/sh\necho x\nsleep 20 &\n", 20_000),
            ("floods", "#!/bin/sh\nexec yes\n", 20_000),
        ] {
            let home = home_with(name, Some(script));
            let start = Instant::now();
            assert!(
                collect(&command_path(&home), &[], &home, "1", Duration::from_millis(limit)).is_err(),
                "{name}"
            );
            assert!(start.elapsed() < Duration::from_secs(15), "{name}");
            let _ = std::fs::remove_dir_all(home);
        }
    }

    #[test]
    fn a_missing_failing_or_silent_command_is_an_error() {
        for (name, script) in [
            ("missing", None),
            ("failing", Some("#!/bin/sh\necho x\nexit 1\n")),
            ("silent", Some("#!/bin/sh\nexit 0\n")),
        ] {
            let home = home_with(name, script);
            assert!(collect(&command_path(&home), &[], &home, "1", TIMEOUT).is_err(), "{name}");
            let _ = std::fs::remove_dir_all(home);
        }
    }
}
