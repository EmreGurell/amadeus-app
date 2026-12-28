//! USER-ONLY PTYs: no HTTP, gateway, agent, or MCP access.
use portable_pty::{native_pty_system, ChildKiller, CommandBuilder, MasterPty, PtySize};
use serde::{Deserialize, Serialize};
use std::{
    collections::{HashMap, HashSet},
    ffi::OsString,
    io::{Read, Write},
    path::{Path, PathBuf},
    sync::{
        mpsc::{self, SyncSender},
        Arc, Condvar, Mutex, MutexGuard,
    },
    thread,
    time::{Duration, Instant},
};
use tauri::{ipc::Channel, State, Webview};

const MAX_TERMINALS: usize = 8;
const OUTPUT_CHUNK: usize = 4096;
const OUTPUT_WINDOW: u64 = 8;
const MAX_INPUT_BYTES: usize = 64 * 1024;
const INPUT_QUEUE: usize = 4;
const INPUT_WAIT: Duration = Duration::from_millis(250);
const INPUT_RETRY: Duration = Duration::from_millis(5);
const CLEANUP_TIMEOUT: Duration = Duration::from_secs(2);
#[cfg(unix)]
const READ_POLL_MS: i32 = 20;

fn lock<T>(mutex: &Mutex<T>) -> MutexGuard<'_, T> {
    mutex
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner)
}

fn queue_input(
    input: &SyncSender<Vec<u8>>,
    mut data: Vec<u8>,
    closed: impl Fn() -> bool,
) -> Result<(), String> {
    let deadline = Instant::now() + INPUT_WAIT;
    loop {
        if closed() {
            return Err("Terminal kapalı".into());
        }
        match input.try_send(data) {
            Ok(()) => return Ok(()),
            Err(mpsc::TrySendError::Disconnected(_)) => return Err("Terminal kapalı".into()),
            Err(mpsc::TrySendError::Full(bytes)) => {
                data = bytes;
                let remaining = deadline.saturating_duration_since(Instant::now());
                if remaining.is_zero() {
                    // No bytes were queued: the UI can safely retry this exact chunk.
                    return Err("terminal_input_busy".into());
                }
                thread::sleep(INPUT_RETRY.min(remaining));
            }
        }
    }
}

/// Phase 3 contract: acknowledge consumed Data.seq with
/// terminal_write { id, data: "", ack: seq }. ACKs are cumulative.
/// At most 8 output messages (each carrying <= 4 KiB of bytes) can be in
/// Tauri's IPC queue, plus one read chunk and the OS PTY buffer. JSON encoding
/// is bounded too. Without ACKs the PTY reader stops; output is never dropped.
#[derive(Debug, Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
pub(crate) enum TerminalEvent {
    Data {
        id: String,
        seq: u64,
        bytes: Vec<u8>,
    },
    Exit {
        id: String,
        code: Option<u32>,
        signal: Option<String>,
    },
}

#[derive(Default)]
struct Flow {
    sent: u64,
    ack: u64,
    cancelled: bool,
}

#[derive(Default)]
struct Completion {
    exit: Option<(Option<u32>, Option<String>)>,
    waiter: bool,
    reader: bool,
    writer: bool,
}

struct Control {
    master: Option<Box<dyn MasterPty + Send>>,
    killer: Box<dyn ChildKiller + Send + Sync>,
    killed: bool,
}

struct Session {
    owner: String,
    pid: Option<u32>,
    control: Mutex<Control>,
    input: SyncSender<Vec<u8>>,
    flow: Mutex<Flow>,
    credit: Condvar,
    completion: Mutex<Completion>,
    completed: Condvar,
}

impl Session {
    fn cancel(&self) {
        lock(&self.flow).cancelled = true;
        self.credit.notify_all();
        self.kill_processes();
    }

    fn kill_processes(&self) {
        let mut control = lock(&self.control);
        if control.killed {
            return;
        }
        control.killed = true;
        #[cfg(unix)]
        if let Some(master) = control.master.as_ref() {
            let tty = master.tty_name();
            let foreground = master.process_group_leader();
            // Keep the shell alive while its jobs terminate so it can wait/reap
            // them. SIGKILL to the whole tty first leaves orphaned zombies.
            for signal in [15, 9] {
                if let Some(tty) = tty.as_ref() {
                    signal_tty_jobs(tty, signal, self.pid);
                }
                if let Some(group) = foreground.filter(|g| Some(*g as u32) != self.pid) {
                    signal_group(group, signal);
                }
                self.wait_for_exit(Duration::from_millis(100));
            }
            // macOS: a process exiting on a pty blocks in exit (state "E")
            // while unread output is pending and the master stays open; once
            // the reader has stopped, nobody drains it. Closing the master
            // releases those exits and hangs up the session.
            drop(control.master.take());
            if lock(&self.completion).exit.is_none() {
                if let Some(pid) = self.pid {
                    signal_group(pid as i32, 1);
                    unsafe {
                        kill(pid as i32, 1);
                    }
                }
                self.wait_for_exit(Duration::from_millis(100));
            }
            if lock(&self.completion).exit.is_none() {
                if let Some(pid) = self.pid {
                    signal_group(pid as i32, 9);
                    // clone_killer().kill() sends only SIGHUP on Unix. A
                    // changed/denied process group must not leave the direct
                    // child alive if it ignores that signal.
                    unsafe {
                        kill(pid as i32, 9);
                    }
                }
            }
        }
        if (cfg!(not(unix)) || self.pid.is_none()) && lock(&self.completion).exit.is_none() {
            let _ = control.killer.kill();
        }
        // Windows: only closing the console ends the reader and whatever still
        // runs in it. That can wait until the output is read, so it must not
        // happen on the reader's own thread or under the lock.
        #[cfg(not(unix))]
        if let Some(master) = control.master.take() {
            thread::spawn(move || drop(master));
        }
    }

    #[cfg(unix)]
    fn wait_for_exit(&self, timeout: Duration) {
        let _ = self
            .completed
            .wait_timeout_while(lock(&self.completion), timeout, |done| done.exit.is_none());
    }

    fn next_sequence(&self) -> Option<u64> {
        let mut flow = lock(&self.flow);
        while !flow.cancelled && flow.sent - flow.ack >= OUTPUT_WINDOW {
            flow = self
                .credit
                .wait(flow)
                .unwrap_or_else(std::sync::PoisonError::into_inner);
        }
        if flow.cancelled {
            return None;
        }
        flow.sent += 1;
        Some(flow.sent)
    }

    fn wait_done(&self, deadline: Instant) -> Result<(), String> {
        let mut done = lock(&self.completion);
        while !(done.waiter && done.reader && done.writer) {
            let remaining = deadline.saturating_duration_since(Instant::now());
            if remaining.is_zero() {
                #[cfg(test)]
                eprintln!(
                    "cleanup diagnostic: exit={}, waiter={}, reader={}, writer={}",
                    done.exit.is_some(),
                    done.waiter,
                    done.reader,
                    done.writer
                );
                return Err("Terminal temizliği zaman aşımına uğradı".into());
            }
            done = self
                .completed
                .wait_timeout(done, remaining)
                .unwrap_or_else(std::sync::PoisonError::into_inner)
                .0;
        }
        Ok(())
    }
}

#[derive(Default)]
struct Registry {
    sessions: HashMap<String, Arc<Session>>,
    next_id: u64,
    shutdown: bool,
    closed_windows: HashSet<String>,
}

#[derive(Default)]
pub(crate) struct TerminalManager {
    registry: Arc<Mutex<Registry>>,
}

impl TerminalManager {
    fn open(
        &self,
        owner: &str,
        command: CommandBuilder,
        cols: u16,
        rows: u16,
        channel: Channel<TerminalEvent>,
    ) -> Result<String, String> {
        let size = terminal_size(cols, rows)?;
        // Serialize admission AND spawn with shutdown so a late open cannot escape
        // a simultaneous window/app close. Failed spawns never consume a slot.
        let mut registry = lock(&self.registry);
        if registry.shutdown || registry.closed_windows.contains(owner) {
            return Err("Terminal penceresi kapanıyor".into());
        }
        if registry.sessions.len() >= MAX_TERMINALS {
            return Err("En fazla 8 terminal açılabilir".into());
        }
        let pair = native_pty_system()
            .openpty(size)
            .map_err(|_| "PTY açılamadı")?;
        let mut reader = pair
            .master
            .try_clone_reader()
            .map_err(|_| "PTY çıktısı açılamadı")?;
        #[cfg(unix)]
        let read_fd = pair.master.as_raw_fd();
        let mut writer = pair
            .master
            .take_writer()
            .map_err(|_| "PTY girdisi açılamadı")?;
        let mut child = pair
            .slave
            .spawn_command(command)
            .map_err(|_| "Terminal shell başlatılamadı")?;
        drop(pair.slave);
        registry.next_id += 1;
        let id = format!("terminal-{}", registry.next_id);
        let (input, receiver) = mpsc::sync_channel::<Vec<u8>>(INPUT_QUEUE);
        let session = Arc::new(Session {
            owner: owner.to_owned(),
            pid: child.process_id(),
            control: Mutex::new(Control {
                master: Some(pair.master),
                killer: child.clone_killer(),
                killed: false,
            }),
            input,
            flow: Mutex::new(Flow::default()),
            credit: Condvar::new(),
            completion: Mutex::new(Completion::default()),
            completed: Condvar::new(),
        });
        registry.sessions.insert(id.clone(), Arc::clone(&session));
        let waiting = Arc::clone(&session);
        // Always reap independently of output/ACKs: a stalled webview must not
        // leave zombies, or prevent close from terminating the process.
        let waiter_thread = thread::spawn(move || {
            let status = child.wait().ok();
            lock(&waiting.completion).exit = Some((
                status.as_ref().map(|s| s.exit_code()),
                status.as_ref().and_then(|s| s.signal().map(str::to_owned)),
            ));
            waiting.completed.notify_all();
            // Publish wait() before cleanup: the closer holds control while
            // giving the shell time to reap jobs. Do not make it wait on itself.
            waiting.kill_processes();
            lock(&waiting.completion).waiter = true;
            waiting.completed.notify_all();
        });
        let writing = Arc::clone(&session);
        let writer_thread = thread::spawn(move || {
            loop {
                if lock(&writing.flow).cancelled || lock(&writing.completion).exit.is_some() {
                    break;
                }
                match receiver.recv_timeout(Duration::from_millis(20)) {
                    Ok(bytes) => {
                        if writer.write_all(&bytes).is_err() {
                            writing.cancel();
                            break;
                        }
                    }
                    Err(mpsc::RecvTimeoutError::Timeout) => {}
                    Err(mpsc::RecvTimeoutError::Disconnected) => break,
                }
            }
            drop(writer);
            lock(&writing.completion).writer = true;
            writing.completed.notify_all();
        });
        let registry_ref = Arc::downgrade(&self.registry);
        let reading = Arc::clone(&session);
        let output_id = id.clone();
        thread::spawn(move || {
            let mut buffer = [0u8; OUTPUT_CHUNK];
            loop {
                if lock(&reading.flow).cancelled {
                    break;
                }
                // A master clone can remain blocked in read even after the
                // master/writer are dropped. Check cancellation independently
                // of slave EOF, including while jobs still hold the tty open.
                #[cfg(unix)]
                if let Some(fd) = read_fd {
                    match readable(fd) {
                        Ok(false) => continue,
                        Ok(true) => {}
                        Err(_) => {
                            reading.cancel();
                            break;
                        }
                    }
                }
                match reader.read(&mut buffer) {
                    Ok(0) => break,
                    Ok(count) => {
                        let Some(seq) = reading.next_sequence() else {
                            break;
                        };
                        if channel
                            .send(TerminalEvent::Data {
                                id: output_id.clone(),
                                seq,
                                bytes: buffer[..count].to_vec(),
                            })
                            .is_err()
                        {
                            reading.cancel();
                            break;
                        }
                    }
                    Err(error) if error.kind() == std::io::ErrorKind::Interrupted => continue,
                    Err(_) => {
                        reading.cancel();
                        break;
                    }
                }
            }
            drop(reader);
            // EOF can precede wait(); preserve output-before-exit ordering.
            reading.kill_processes();
            let mut done = lock(&reading.completion);
            while !done.waiter {
                done = reading
                    .completed
                    .wait(done)
                    .unwrap_or_else(std::sync::PoisonError::into_inner);
            }
            let (code, signal) = done.exit.clone().unwrap();
            drop(done);
            let _ = channel.send(TerminalEvent::Exit {
                id: output_id.clone(),
                code,
                signal,
            });
            let mut done = lock(&reading.completion);
            while !done.writer {
                done = reading
                    .completed
                    .wait(done)
                    .unwrap_or_else(std::sync::PoisonError::into_inner);
            }
            drop(done);
            let _ = waiter_thread.join();
            let _ = writer_thread.join();
            lock(&reading.control).master.take();
            if let Some(registry) = registry_ref.upgrade() {
                lock(&registry).sessions.remove(&output_id);
            }
            lock(&reading.completion).reader = true;
            reading.completed.notify_all();
        });
        Ok(id)
    }

    fn session(&self, owner: &str, id: &str) -> Result<Arc<Session>, String> {
        let registry = lock(&self.registry);
        let session = registry.sessions.get(id).ok_or("Terminal bulunamadı")?;
        if session.owner != owner {
            return Err("Terminal başka pencereye ait".into());
        }
        Ok(Arc::clone(session))
    }

    fn write(&self, owner: &str, id: &str, data: Vec<u8>, ack: Option<u64>) -> Result<(), String> {
        if data.len() > MAX_INPUT_BYTES {
            return Err("Terminal girdisi 64 KiB sınırını aşıyor".into());
        }
        // The final output ACK can race natural exit and slot removal. It has
        // no effect once the session is gone, and must remain idempotent.
        let session = match self.session(owner, id) {
            Ok(session) => session,
            Err(_)
                if data.is_empty()
                    && ack.is_some()
                    && !lock(&self.registry).sessions.contains_key(id) =>
            {
                return Ok(())
            }
            Err(error) => return Err(error),
        };
        {
            let mut flow = lock(&session.flow);
            if flow.cancelled {
                return Err("Terminal kapalı".into());
            }
            if let Some(ack) = ack {
                if ack > flow.sent {
                    return Err("Terminal çıktı onayı geçersiz".into());
                }
                flow.ack = flow.ack.max(ack);
                session.credit.notify_all();
            }
        }
        if !data.is_empty() {
            queue_input(&session.input, data, || {
                lock(&session.flow).cancelled || lock(&session.completion).exit.is_some()
            })?;
        }
        Ok(())
    }

    fn resize(&self, owner: &str, id: &str, cols: u16, rows: u16) -> Result<(), String> {
        let size = terminal_size(cols, rows)?;
        let session = self.session(owner, id)?;
        let control = lock(&session.control);
        control
            .master
            .as_ref()
            .ok_or("Terminal kapalı")?
            .resize(size)
            .map_err(|_| "Terminal boyutu değiştirilemedi".into())
    }

    fn close(&self, owner: &str, id: &str) -> Result<(), String> {
        let session = {
            let registry = lock(&self.registry);
            let Some(session) = registry.sessions.get(id) else {
                return Ok(());
            };
            if session.owner != owner {
                return Err("Terminal başka pencereye ait".into());
            }
            Arc::clone(session)
        };
        session.cancel();
        session.wait_done(Instant::now() + CLEANUP_TIMEOUT)
    }

    pub(crate) fn shutdown_for_window(&self, owner: &str) {
        self.shutdown_matching(Some(owner));
    }

    pub(crate) fn shutdown(&self) {
        self.shutdown_matching(None);
    }

    fn shutdown_matching(&self, owner: Option<&str>) {
        let sessions: Vec<_> = {
            let mut registry = lock(&self.registry);
            if let Some(owner) = owner {
                registry.closed_windows.insert(owner.to_owned());
            } else {
                registry.shutdown = true;
            }
            registry
                .sessions
                .values()
                .filter(|s| owner.is_none_or(|owner| s.owner == owner))
                .cloned()
                .collect()
        };
        for session in &sessions {
            session.cancel();
        }
        let deadline = Instant::now() + CLEANUP_TIMEOUT;
        for session in sessions {
            let _ = session.wait_done(deadline);
        }
    }

    #[cfg(test)]
    fn active_count(&self) -> usize {
        lock(&self.registry).sessions.len()
    }
}

impl Drop for TerminalManager {
    fn drop(&mut self) {
        self.shutdown();
    }
}

fn terminal_size(cols: u16, rows: u16) -> Result<PtySize, String> {
    if cols == 0 || rows == 0 || cols > 1000 || rows > 1000 {
        return Err("Terminal boyutu 1–1000 arasında olmalı".into());
    }
    Ok(PtySize {
        cols,
        rows,
        pixel_width: 0,
        pixel_height: 0,
    })
}

#[cfg(unix)]
unsafe extern "C" {
    fn kill(pid: std::os::raw::c_int, sig: std::os::raw::c_int) -> std::os::raw::c_int;
    fn poll(fds: *mut PollFd, count: PollCount, timeout: i32) -> i32;
}

#[cfg(all(unix, target_os = "macos"))]
type PollCount = u32;
#[cfg(all(unix, not(target_os = "macos")))]
type PollCount = std::os::raw::c_ulong;

#[cfg(unix)]
#[repr(C)]
struct PollFd {
    fd: i32,
    events: i16,
    revents: i16,
}

#[cfg(unix)]
fn readable(fd: i32) -> std::io::Result<bool> {
    let mut descriptor = PollFd {
        fd,
        events: 1,
        revents: 0,
    }; // POLLIN
    match unsafe { poll(&mut descriptor, 1, READ_POLL_MS) } {
        -1 => {
            let error = std::io::Error::last_os_error();
            if error.kind() == std::io::ErrorKind::Interrupted {
                Ok(false)
            } else {
                Err(error)
            }
        }
        0 => Ok(false),
        _ => Ok(true), // Includes hangup/error: read drains bytes or observes EOF.
    }
}

#[cfg(unix)]
fn signal_group(group: i32, signal: i32) {
    // portable-pty starts a new Unix session. Never signal group 0 / our own group.
    if group > 1 {
        unsafe {
            let result = kill(-group, signal);
            #[cfg(test)]
            if result != 0 {
                eprintln!(
                    "terminal diagnostic: group signal {signal}: {:?}",
                    std::io::Error::last_os_error().kind()
                );
            }
            let _ = result;
        }
    }
}

#[cfg(all(test, unix))]
fn process_exists(pid: i32) -> bool {
    unsafe { kill(pid, 0) == 0 }
}

#[cfg(unix)]
fn signal_tty_jobs(tty: &Path, signal: i32, shell: Option<u32>) {
    use std::process::{Command, Stdio};
    let Some(tty) = tty
        .strip_prefix("/dev/")
        .ok()
        .filter(|p| !p.as_os_str().is_empty())
    else {
        return;
    };
    // Query only numeric PIDs/PGIDs on the OS-owned tty, never command lines.
    // macOS `pgrep -t` matches nothing for a pty and has no `-s`, so use ps.
    // Exclude the shell so it can reap its children before we terminate its
    // own group. Group signals remain a fallback when enumeration is denied.
    let child = Command::new("/bin/ps")
        .arg("-t")
        .arg(tty)
        .arg("-o")
        .arg("pid=,pgid=")
        .env_clear()
        .env("LC_ALL", "C")
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::null())
        .spawn();
    let mut child = match child {
        Ok(child) => child,
        Err(error) => {
            #[cfg(test)]
            eprintln!(
                "terminal diagnostic: tty enumeration spawn: {:?}",
                error.kind()
            );
            let _ = error;
            return;
        }
    };
    let deadline = Instant::now() + Duration::from_millis(200);
    loop {
        match child.try_wait() {
            Ok(Some(status)) => {
                #[cfg(test)]
                if !status.success() {
                    eprintln!("terminal diagnostic: tty enumeration status: {status}");
                }
                if status.success() {
                    let mut pids = String::new();
                    if let Some(stdout) = child.stdout.take() {
                        let _ = stdout.take(64 * 1024).read_to_string(&mut pids);
                    }
                    for line in pids.lines() {
                        let mut fields = line.split_whitespace().map(|f| f.parse::<u32>().ok());
                        let (Some(Some(pid)), Some(Some(pgid))) = (fields.next(), fields.next()) else {
                            continue;
                        };
                        if pid > 1 && pid <= i32::MAX as u32 && Some(pid) != shell {
                            unsafe {
                                kill(pid as i32, signal);
                            }
                            // Job-control shells (`set -m`) put background jobs
                            // in their own group; signal it so grandchildren die.
                            if pgid > 1 && pgid <= i32::MAX as u32 && Some(pgid) != shell {
                                signal_group(pgid as i32, signal);
                            }
                        }
                    }
                }
                return;
            }
            Ok(None) if Instant::now() < deadline => thread::sleep(Duration::from_millis(5)),
            _ => {
                let _ = child.kill();
                let _ = child.wait();
                return;
            }
        }
    }
}

#[cfg(test)]
mod tests;

/// A project's folder may be saved as "~/…"; the gateway reads it that way too.
fn expand_home(path: PathBuf, home: Option<&Path>) -> PathBuf {
    match (path.strip_prefix("~"), home) {
        (Ok(rest), Some(home)) if rest.as_os_str().is_empty() => home.to_path_buf(),
        (Ok(rest), Some(home)) => home.join(rest),
        _ => path,
    }
}

pub(crate) fn home_dir() -> Option<PathBuf> {
    std::env::var_os("HOME")
        .map(PathBuf::from)
        .filter(|p| p.is_absolute())
}

fn validate_cwd(cwd: &Path, projects: &[PathBuf], home: Option<&Path>) -> Result<PathBuf, String> {
    if !cwd.is_absolute() || !cwd.is_dir() {
        return Err("Klasör bulunamadı; taşınmış ya da silinmiş olabilir".into());
    }
    let cwd = cwd
        .canonicalize()
        .map_err(|_| "Terminal klasörü doğrulanamadı")?;
    let known = projects.iter().map(PathBuf::as_path).chain(home);
    if known
        .filter_map(|path| path.canonicalize().ok())
        .any(|path| path == cwd)
    {
        Ok(cwd)
    } else {
        Err("Bu klasör kayıtlı projelerin arasında değil".into())
    }
}

/// PowerShell 7 where it is installed, else the one every Windows has.
#[cfg(windows)]
fn windows_shell(env: &[(OsString, OsString)]) -> PathBuf {
    let get = |name: &str| {
        env.iter()
            .find(|(key, _)| key.eq_ignore_ascii_case(name))
            .map(|(_, value)| value.clone())
    };
    let newer = get("PATH").and_then(|path| {
        std::env::split_paths(&path)
            .filter(|dir| dir.is_absolute())
            .map(|dir| dir.join("pwsh.exe"))
            .find(|program| program.is_file())
    });
    newer.unwrap_or_else(|| {
        PathBuf::from(get("SystemRoot").unwrap_or_else(|| r"C:\Windows".into()))
            .join(r"System32\WindowsPowerShell\v1.0\powershell.exe")
    })
}

fn shell_command(
    cwd: &Path,
    shell: Option<OsString>,
    env: Vec<(OsString, OsString)>,
) -> CommandBuilder {
    #[cfg(not(windows))]
    let mut command = {
        let shell = shell
            .filter(|value| Path::new(value).is_absolute())
            .unwrap_or_else(|| "/bin/zsh".into());
        let mut command = CommandBuilder::new(shell);
        command.arg("-l");
        command
    };
    // SHELL is no Windows setting; where it exists, Git's shell wrote it.
    #[cfg(windows)]
    let mut command = {
        let _ = shell;
        let mut command = CommandBuilder::new(windows_shell(&env));
        command.arg("-NoLogo");
        command
    };
    // PowerShell cannot work in a folder named `\\?\C:\…`.
    command.cwd(crate::bundled::plain_path(cwd));
    command.env_clear();
    for (key, value) in env {
        let name = key.to_string_lossy().to_ascii_uppercase();
        // Remove all AMADEUS_* values, including future secret names.
        if name != "NODE_OPTIONS" && !name.starts_with("AMADEUS_") {
            command.env(key, value);
        }
    }
    command.env("TERM", "xterm-256color");
    command
}

pub(crate) fn project_paths(body: &[u8], home: Option<&Path>) -> Result<Vec<PathBuf>, String> {
    #[derive(Deserialize)]
    struct Project {
        repo: Option<Repo>,
    }
    #[derive(Deserialize)]
    struct Repo {
        repo_path: PathBuf,
    }
    let projects: Vec<Project> =
        serde_json::from_slice(body).map_err(|_| "Terminal proje listesi geçersiz")?;
    Ok(projects
        .into_iter()
        .filter_map(|p| p.repo)
        .map(|r| expand_home(r.repo_path, home))
        .filter(|path| path.is_absolute())
        .collect())
}

fn user_window(window: &Webview) -> Result<(), String> {
    if window.label() != "main" {
        return Err("Terminal yalnız ana kullanıcı penceresinde kullanılabilir".into());
    }
    Ok(())
}

#[tauri::command]
pub(crate) async fn terminal_open(
    window: Webview,
    api: State<'_, crate::api::ApiState>,
    cwd: String,
    cols: u16,
    rows: u16,
    on_event: Channel<TerminalEvent>,
) -> Result<String, String> {
    use tauri::Manager;
    user_window(&window)?;
    terminal_size(cols, rows)?;
    let home = home_dir();
    let requested = expand_home(PathBuf::from(cwd), home.as_deref());
    // Only exact HOME is the no-project fallback. Being somewhere under HOME
    // does not grant access to a project that is absent from the trusted list.
    let projects = if validate_cwd(&requested, &[], home.as_deref()).is_ok() {
        Vec::new()
    } else {
        tokio::time::timeout(Duration::from_secs(5), api.terminal_project_paths())
            .await
            .map_err(|_| "Terminal proje doğrulaması zaman aşımına uğradı")??
    };
    let app = window.app_handle().clone();
    let owner = window.label().to_owned();
    tokio::task::spawn_blocking(move || {
        let cwd = validate_cwd(&requested, &projects, home.as_deref())?;
        let command = shell_command(
            &cwd,
            std::env::var_os("SHELL"),
            std::env::vars_os().collect(),
        );
        let result = app
            .state::<TerminalManager>()
            .open(&owner, command, cols, rows, on_event);
        result
    })
    .await
    .map_err(|_| "Terminal açma görevi tamamlanamadı")?
}

#[tauri::command]
pub(crate) async fn terminal_write(
    window: Webview,
    id: String,
    data: String,
    ack: Option<u64>,
) -> Result<(), String> {
    use tauri::Manager;
    user_window(&window)?;
    let app = window.app_handle().clone();
    let owner = window.label().to_owned();
    // A full input queue must not block the async runtime or output ACK handling.
    tokio::task::spawn_blocking(move || {
        app.state::<TerminalManager>()
            .write(&owner, &id, data.into_bytes(), ack)
    })
    .await
    .map_err(|_| "Terminal yazma görevi tamamlanamadı")?
}

#[tauri::command]
pub(crate) async fn terminal_resize(
    window: Webview,
    state: State<'_, TerminalManager>,
    id: String,
    cols: u16,
    rows: u16,
) -> Result<(), String> {
    user_window(&window)?;
    state.resize(window.label(), &id, cols, rows)
}

#[tauri::command]
pub(crate) async fn terminal_close(window: Webview, id: String) -> Result<(), String> {
    use tauri::Manager;
    user_window(&window)?;
    let app = window.app_handle().clone();
    let owner = window.label().to_owned();
    tokio::task::spawn_blocking(move || {
        let result = app.state::<TerminalManager>().close(&owner, &id);
        result
    })
    .await
    .map_err(|_| "Terminal kapatma görevi tamamlanamadı")?
}
