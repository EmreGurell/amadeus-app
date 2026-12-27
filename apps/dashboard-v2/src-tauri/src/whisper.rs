use futures_util::{
    future::{select, Either},
    Stream, StreamExt,
};
use serde::{Deserialize, Serialize};
use std::{
    collections::HashMap,
    fs::{self, File, OpenOptions},
    io::Write,
    path::{Path, PathBuf},
    pin::Pin,
    sync::{
        atomic::{AtomicBool, AtomicUsize, Ordering},
        Arc, Condvar, Mutex, MutexGuard,
    },
    time::{Duration, Instant, UNIX_EPOCH},
};

use tauri::{AppHandle, Emitter, Manager, State};

#[cfg(target_os = "macos")]
use std::{
    io::{BufRead, Read, Seek, SeekFrom},
    process::{Child, Command, ExitStatus, Stdio},
    thread::JoinHandle,
};

const MODEL_FILE_NAME: &str = "ggml-large-v3-turbo.bin";
const MODEL_DOWNLOAD_URL: &str =
    "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-large-v3-turbo.bin";
const MODEL_EXPECTED_SIZE: u64 = 1_624_555_275;
const MODEL_EXPECTED_SHA256: &str =
    "1fc70f774d38eb169993ac391eea357ef47c88757ef72ee5943879b7e8e2bc69";
const MODEL_EVENT: &str = "whisper-download";
const MODEL_VERIFICATION_EVENT: &str = "whisper-verification";
const WHISPER_SESSION_EVENT: &str = "whisper-session";
const ACTIVE_SESSION_DELETE_ERROR: &str = "Dikte sürerken model silinemez.";
const WHISPER_TOOL_MISSING_ERROR: &str = "Bu derlemede Whisper aracı yok.";
const MODEL_VERIFICATION_TASK_ERROR: &str = "Whisper model doğrulama işi başarısız";
// Slightly stricter no-speech detection rejects room-noise tails on short VAD clips.
const WHISPER_NO_SPEECH_THRESHOLD: &str = "0.5";
const PROGRESS_INTERVAL: Duration = Duration::from_millis(250);
#[cfg(target_os = "macos")]
// GPU timeout covers Metal shader compilation (~14 seconds) plus slower devices: 2x recording duration + 30 seconds, at least 60 seconds.
const WHISPER_GPU_TIMEOUT_MULTIPLIER: f64 = 2.0;
#[cfg(target_os = "macos")]
const WHISPER_GPU_TIMEOUT_BUFFER: Duration = Duration::from_secs(30);
#[cfg(target_os = "macos")]
const WHISPER_GPU_MIN_TIMEOUT: Duration = Duration::from_secs(60);
#[cfg(target_os = "macos")]
const WHISPER_CLI_POLL_INTERVAL: Duration = Duration::from_millis(100);
#[cfg(target_os = "macos")]
const WHISPER_CHILD_REAP_TIMEOUT: Duration = Duration::from_millis(500);
#[cfg(target_os = "macos")]
const WHISPER_CHILD_REAP_POLL_INTERVAL: Duration = Duration::from_millis(10);
#[cfg(target_os = "macos")]
const POSIX_SIGKILL: i32 = 9;
#[cfg(target_os = "macos")]
const POSIX_ESRCH: i32 = 3;
#[cfg(target_os = "macos")]
const WHISPER_CLI_THREAD_LIMIT: usize = 8;
#[cfg(target_os = "macos")]
const WHISPER_CPU_TIMEOUT_MULTIPLIER: f64 = 4.0;
#[cfg(target_os = "macos")]
const WHISPER_CPU_MIN_TIMEOUT: Duration = Duration::from_secs(30);
#[cfg(target_os = "macos")]
const WHISPER_CPU_FLAG: &str = "-ng";
#[cfg(target_os = "macos")]
const WHISPER_CLI_USER_ERROR: &str = "Ses yazıya dökülemedi. Lütfen tekrar deneyin.";
#[cfg(target_os = "macos")]
const WAV_CONTAINER_HEADER_SIZE: u64 = 12;
#[cfg(target_os = "macos")]
const WAV_CHUNK_HEADER_SIZE: u64 = 8;
#[cfg(target_os = "macos")]
const WAV_CHUNK_ALIGNMENT: u64 = 2;
#[cfg(target_os = "macos")]
const WAV_FORMAT_CHUNK_MIN_SIZE: u32 = 16;
#[cfg(target_os = "macos")]
const WAV_BYTE_RATE_OFFSET: usize = 8;
#[cfg(target_os = "macos")]
const WAV_BYTE_RATE_SIZE: usize = 4;

#[derive(Clone, Default)]
pub struct WhisperManager {
    download: Arc<Mutex<DownloadState>>,
    cancel_download: Arc<AtomicBool>,
    session_start: Arc<Mutex<()>>,
    active_sessions: Arc<AtomicUsize>,
    verification_jobs: Arc<Mutex<HashMap<PathBuf, Arc<VerificationJob>>>>,
    model_file_access: Arc<Mutex<()>>,
}

#[cfg(target_os = "macos")]
pub(crate) struct WhisperSessionStart<'a> {
    _guard: MutexGuard<'a, ()>,
}

pub(crate) struct WhisperSessionLease {
    active_sessions: Arc<AtomicUsize>,
    app: Option<AppHandle>,
}

impl Drop for WhisperSessionLease {
    fn drop(&mut self) {
        let previous = self.active_sessions.fetch_sub(1, Ordering::AcqRel);
        debug_assert!(
            previous > 0,
            "Whisper oturum izni sayacı sıfırın altına indi"
        );
        if let Some(app) = &self.app {
            let _ = app.emit(WHISPER_SESSION_EVENT, ());
        }
    }
}

#[derive(Default)]
struct DownloadState {
    active: bool,
    downloaded: u64,
}

#[derive(Default)]
struct VerificationJob {
    result: Mutex<Option<Result<bool, String>>>,
    finished: Condvar,
}

impl VerificationJob {
    fn complete(&self, result: Result<bool, String>) {
        let mut state = self
            .result
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        *state = Some(result);
        self.finished.notify_all();
    }

    fn wait(&self) -> Result<bool, String> {
        let mut state = self
            .result
            .lock()
            .map_err(|_| "Whisper doğrulama durumu okunamadı".to_owned())?;
        while state.is_none() {
            state = self
                .finished
                .wait(state)
                .map_err(|_| "Whisper doğrulama durumu beklenemedi".to_owned())?;
        }
        state
            .as_ref()
            .expect("Whisper doğrulama işi tamamlandı")
            .clone()
    }
}

#[derive(Clone, Serialize)]
#[serde(tag = "status", rename_all = "snake_case")]
pub enum WhisperModelStatus {
    Missing,
    Verifying,
    Downloading {
        downloaded: u64,
        total: u64,
    },
    Ready {
        path: String,
        managed: bool,
        dictation_active: bool,
    },
    #[cfg(target_os = "macos")]
    ToolMissing,
    #[cfg(not(target_os = "macos"))]
    Unavailable,
}

#[derive(Clone)]
pub struct ModelLocation {
    pub path: PathBuf,
    pub managed: bool,
}

#[derive(Clone, Debug, Deserialize, Serialize)]
struct VerificationEntry {
    path: String,
    size: u64,
    modified_ns: u128,
    valid: bool,
}

#[derive(Default, Deserialize, Serialize)]
struct VerificationCache {
    entries: Vec<VerificationEntry>,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
enum DownloadOutcome {
    Complete,
    Cancelled,
}

#[cfg(target_os = "macos")]
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
enum ModelCandidateState {
    Valid,
    Invalid,
    Verifying,
}

#[cfg(target_os = "macos")]
pub(crate) enum ModelResolution {
    Ready(ModelLocation),
    Missing,
    Verifying,
}

impl WhisperManager {
    #[cfg(target_os = "macos")]
    pub(crate) fn lock_session_start(&self) -> Result<WhisperSessionStart<'_>, String> {
        self.session_start
            .lock()
            .map(|guard| WhisperSessionStart { _guard: guard })
            .map_err(|_| "Whisper modeli oturum kilidi kullanılamıyor".to_owned())
    }

    pub(crate) fn reserve_whisper_session(&self, app: Option<AppHandle>) -> WhisperSessionLease {
        self.active_sessions.fetch_add(1, Ordering::AcqRel);
        if let Some(app) = &app {
            let _ = app.emit(WHISPER_SESSION_EVENT, ());
        }
        WhisperSessionLease {
            active_sessions: Arc::clone(&self.active_sessions),
            app,
        }
    }

    fn start_model_verification<F>(
        &self,
        path: PathBuf,
        app: Option<AppHandle>,
        verify: F,
    ) -> Result<bool, String>
    where
        F: FnOnce() -> Result<bool, String> + Send + 'static,
    {
        let mut jobs = self
            .verification_jobs
            .lock()
            .map_err(|_| "Whisper doğrulama işleri kullanılamıyor".to_owned())?;
        if jobs.contains_key(&path) {
            return Ok(false);
        }

        let job = Arc::new(VerificationJob::default());
        jobs.insert(path.clone(), Arc::clone(&job));
        drop(jobs);

        self.spawn_model_verification(path, app, job, verify);
        Ok(true)
    }

    fn spawn_model_verification<F>(
        &self,
        path: PathBuf,
        app: Option<AppHandle>,
        job: Arc<VerificationJob>,
        verify: F,
    ) where
        F: FnOnce() -> Result<bool, String> + Send + 'static,
    {
        let manager = self.clone();
        tauri::async_runtime::spawn(async move {
            manager.run_model_verification(path, app, job, verify).await;
        });
    }

    async fn run_model_verification<F>(
        &self,
        path: PathBuf,
        app: Option<AppHandle>,
        job: Arc<VerificationJob>,
        verify: F,
    ) where
        F: FnOnce() -> Result<bool, String> + Send + 'static,
    {
        let result = tauri::async_runtime::spawn_blocking(verify)
            .await
            .unwrap_or_else(|error| Err(format!("{MODEL_VERIFICATION_TASK_ERROR}: {error}")));
        let succeeded = result.is_ok();
        if let Err(error) = &result {
            eprintln!("{MODEL_VERIFICATION_TASK_ERROR}: {error}");
            self.clear_verification_job(&path);
        }
        job.complete(result);
        if succeeded {
            self.clear_verification_job(&path);
        }
        if let Some(app) = app {
            if let Err(error) = app.emit(MODEL_VERIFICATION_EVENT, ()) {
                eprintln!("Whisper doğrulama durumu yayımlanamadı: {error}");
            }
        }
    }

    fn clear_verification_job(&self, path: &Path) {
        match self.verification_jobs.lock() {
            Ok(mut jobs) => {
                jobs.remove(path);
            }
            Err(error) => eprintln!("Whisper doğrulama işi temizlenemedi: {error}"),
        }
    }

    fn verification_job(&self, path: &Path) -> Result<Option<Arc<VerificationJob>>, String> {
        self.verification_jobs
            .lock()
            .map(|jobs| jobs.get(path).cloned())
            .map_err(|_| "Whisper doğrulama işleri okunamıyor".to_owned())
    }

    fn verification_status(&self, path: &Path) -> Result<Option<WhisperModelStatus>, String> {
        let Some(job) = self.verification_job(path)? else {
            return Ok(None);
        };
        let result = job
            .result
            .lock()
            .map_err(|_| "Whisper doğrulama durumu okunamıyor".to_owned())?;
        Ok(Some(if matches!(result.as_ref(), Some(Err(_))) {
            WhisperModelStatus::Missing
        } else {
            WhisperModelStatus::Verifying
        }))
    }

    #[cfg(target_os = "macos")]
    pub(crate) fn resolve_model(&self, app: &AppHandle) -> Result<ModelResolution, String> {
        let managed_path = app_model_path(app)?;
        resolve_model_candidates(managed_path, external_model_path(), |path| {
            self.model_candidate_state(app, path)
        })
    }

    #[cfg(target_os = "macos")]
    fn model_candidate_state(
        &self,
        app: &AppHandle,
        path: &Path,
    ) -> Result<ModelCandidateState, String> {
        match self.verification_status(path)? {
            Some(WhisperModelStatus::Verifying) => return Ok(ModelCandidateState::Verifying),
            Some(WhisperModelStatus::Missing) => return Ok(ModelCandidateState::Invalid),
            _ => {}
        }
        if let Some(valid) = cached_model_validation(app, path)? {
            return Ok(if valid {
                ModelCandidateState::Valid
            } else {
                ModelCandidateState::Invalid
            });
        }

        let app_for_worker = app.clone();
        let path_for_worker = path.to_path_buf();
        let file_access = Arc::clone(&self.model_file_access);
        self.start_model_verification(path.to_path_buf(), Some(app.clone()), move || {
            let _file_access = file_access
                .lock()
                .map_err(|_| "Whisper modeli dosya kilidi kullanılamıyor".to_owned())?;
            verify_model_file(&app_for_worker, &path_for_worker)
        })?;
        Ok(ModelCandidateState::Verifying)
    }

    async fn model_status(&self, app: &AppHandle) -> Result<WhisperModelStatus, String> {
        let download = self
            .download
            .lock()
            .map_err(|_| "Whisper indirme durumu okunamadı".to_owned())?;
        if download.active {
            return Ok(WhisperModelStatus::Downloading {
                downloaded: download.downloaded,
                total: MODEL_EXPECTED_SIZE,
            });
        }
        drop(download);

        #[cfg(target_os = "macos")]
        {
            if whisper_cli_path(app).is_err() {
                return Ok(WhisperModelStatus::ToolMissing);
            }
            return Ok(match self.resolve_model(app)? {
                ModelResolution::Ready(location) => WhisperModelStatus::Ready {
                    path: location.path.to_string_lossy().into_owned(),
                    managed: location.managed,
                    dictation_active: self.active_sessions.load(Ordering::Acquire) > 0,
                },
                ModelResolution::Missing => WhisperModelStatus::Missing,
                ModelResolution::Verifying => WhisperModelStatus::Verifying,
            });
        }

        #[cfg(not(target_os = "macos"))]
        {
            let _ = app;
            Ok(WhisperModelStatus::Unavailable)
        }
    }

    fn start_download(&self, app: AppHandle) -> Result<(), String> {
        #[cfg(not(target_os = "macos"))]
        {
            let _ = app;
            return Err("Bu cihazda Whisper yok".to_owned());
        }

        #[cfg(target_os = "macos")]
        {
            if whisper_cli_path(&app).is_err() {
                return Err(WHISPER_TOOL_MISSING_ERROR.to_owned());
            }
            match self.resolve_model(&app)? {
                ModelResolution::Ready(_) => {
                    return Err("Whisper modeli zaten hazır".to_owned());
                }
                ModelResolution::Verifying => {
                    return Err("Whisper modeli doğrulanıyor".to_owned());
                }
                ModelResolution::Missing => {}
            }
            let part_path = app_model_part_path(&app)?;
            if let Some(parent) = part_path.parent() {
                fs::create_dir_all(parent)
                    .map_err(|error| format!("Whisper dizini oluşturulamadı: {error}"))?;
            }
            let downloaded = fs::metadata(&part_path).map_or(0, |metadata| metadata.len());
            let mut state = self
                .download
                .lock()
                .map_err(|_| "Whisper indirme durumu kullanılamıyor".to_owned())?;
            if state.active {
                return Err("Whisper modeli zaten indiriliyor".to_owned());
            }
            state.active = true;
            state.downloaded = downloaded.min(MODEL_EXPECTED_SIZE);
            self.cancel_download.store(false, Ordering::Relaxed);
            drop(state);

            let manager = self.clone();
            tauri::async_runtime::spawn(async move {
                manager.download_model(app).await;
            });
            Ok(())
        }
    }

    #[cfg(target_os = "macos")]
    async fn download_model(&self, app: AppHandle) {
        let part_path = match app_model_part_path(&app) {
            Ok(path) => path,
            Err(error) => {
                self.finish_download(&app, Err(error));
                return;
            }
        };
        let final_path = match app_model_path(&app) {
            Ok(path) => path,
            Err(error) => {
                self.finish_download(&app, Err(error));
                return;
            }
        };
        let manager = self.clone();
        let app_for_progress = app.clone();
        let result = download_to_part(
            &reqwest::Client::new(),
            MODEL_DOWNLOAD_URL,
            &part_path,
            MODEL_EXPECTED_SIZE,
            MODEL_EXPECTED_SHA256,
            &self.cancel_download,
            move |downloaded, total| {
                if let Ok(mut state) = manager.download.lock() {
                    state.downloaded = downloaded;
                }
                let _ = app_for_progress.emit(
                    MODEL_EVENT,
                    serde_json::json!({
                        "status": "downloading",
                        "downloaded": downloaded,
                        "total": total
                    }),
                );
            },
        )
        .await;

        match result {
            Ok(DownloadOutcome::Complete) => {
                if self.cancel_download.load(Ordering::Relaxed) {
                    self.finish_download(&app, Ok(()));
                    let _ = app.emit(MODEL_EVENT, serde_json::json!({ "status": "cancelled" }));
                    return;
                }
                let file_access = match self.model_file_access.lock() {
                    Ok(guard) => guard,
                    Err(error) => {
                        self.finish_download(
                            &app,
                            Err(format!(
                                "Whisper modeli dosya kilidi kullanılamıyor: {error}"
                            )),
                        );
                        return;
                    }
                };
                if let Err(error) = fs::rename(&part_path, &final_path) {
                    self.finish_download(
                        &app,
                        Err(format!("Whisper modeli yerleştirilemedi: {error}")),
                    );
                    return;
                }
                if let Err(error) = save_verification_entry(&app, &final_path, true) {
                    drop(file_access);
                    self.finish_download(&app, Err(error));
                    return;
                }
                self.clear_verification_job(&final_path);
                drop(file_access);
                self.finish_download(&app, Ok(()));
                let _ = app.emit(
                    MODEL_EVENT,
                    serde_json::json!({
                        "status": "ready",
                        "downloaded": MODEL_EXPECTED_SIZE,
                        "total": MODEL_EXPECTED_SIZE
                    }),
                );
            }
            Ok(DownloadOutcome::Cancelled) => {
                self.finish_download(&app, Ok(()));
                let _ = app.emit(MODEL_EVENT, serde_json::json!({ "status": "cancelled" }));
            }
            Err(error) => {
                self.finish_download(&app, Err(error));
            }
        }
    }

    #[cfg(target_os = "macos")]
    fn finish_download(&self, app: &AppHandle, result: Result<(), String>) {
        if let Err(error) = result {
            let _ = app.emit(
                MODEL_EVENT,
                serde_json::json!({ "status": "error", "error": error }),
            );
        }
        if let Ok(mut state) = self.download.lock() {
            state.active = false;
            state.downloaded = 0;
        }
    }

    fn cancel_download(&self) -> Result<(), String> {
        #[cfg(not(target_os = "macos"))]
        return Err("Bu cihazda Whisper yok".to_owned());

        #[cfg(target_os = "macos")]
        {
            let state = self
                .download
                .lock()
                .map_err(|_| "Whisper indirme durumu kullanılamıyor".to_owned())?;
            if state.active {
                self.cancel_download.store(true, Ordering::Relaxed);
            }
            Ok(())
        }
    }

    fn lock_model_delete(&self) -> Result<MutexGuard<'_, ()>, String> {
        let guard = self
            .session_start
            .lock()
            .map_err(|_| "Whisper modeli oturum kilidi kullanılamıyor".to_owned())?;
        if self.active_sessions.load(Ordering::Acquire) > 0 {
            return Err(ACTIVE_SESSION_DELETE_ERROR.to_owned());
        }
        Ok(guard)
    }

    fn delete_model(&self, app: &AppHandle) -> Result<(), String> {
        #[cfg(not(target_os = "macos"))]
        {
            let _ = app;
            return Err("Bu cihazda Whisper yok".to_owned());
        }

        #[cfg(target_os = "macos")]
        {
            let _model_delete = self.lock_model_delete()?;
            let app_model = app_model_path(app)?;
            if let Some(job) = self.verification_job(&app_model)? {
                if let Err(error) = job.wait() {
                    eprintln!("Whisper doğrulaması başarısız; silme sürdürülüyor: {error}");
                }
            }
            self.clear_verification_job(&app_model);
            let _file_access = self
                .model_file_access
                .lock()
                .map_err(|_| "Whisper modeli dosya kilidi kullanılamıyor".to_owned())?;
            let part_path = app_model_part_path(app)?;
            for path in [&app_model, &part_path] {
                match fs::remove_file(path) {
                    Ok(()) => {}
                    Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
                    Err(error) => return Err(format!("Whisper dosyası silinemedi: {error}")),
                }
            }
            remove_verification_entries(app, &app_model)?;
            Ok(())
        }
    }

    #[cfg(target_os = "macos")]
    pub fn transcribe_wav(
        &self,
        whisper_cli_path: &Path,
        wav_path: &Path,
        model_path: &Path,
        locale: &str,
        cancelled: Arc<AtomicBool>,
        child_processes: WhisperChildProcesses,
    ) -> Result<Option<String>, String> {
        if cancelled.load(Ordering::Acquire) || child_processes.is_cancelled() {
            return Ok(None);
        }
        run_whisper_cli_with_children(
            whisper_cli_path,
            wav_path,
            model_path,
            locale,
            &cancelled,
            &child_processes,
        )
    }
}

#[cfg(target_os = "macos")]
pub(crate) fn whisper_cli_path(app: &AppHandle) -> Result<PathBuf, String> {
    let relative_path = PathBuf::from("whisper-cli");
    if let Ok(resource_dir) = app.path().resource_dir() {
        let bundled = resource_dir.join(&relative_path);
        if bundled.is_file() {
            return Ok(bundled);
        }
    }

    #[cfg(debug_assertions)]
    {
        let development = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
            .join("../../voice-helper/build")
            .join(relative_path);
        if development.is_file() {
            return Ok(development);
        }
    }

    Err(WHISPER_TOOL_MISSING_ERROR.to_owned())
}

#[cfg(target_os = "macos")]
type WhisperOutputReader = JoinHandle<std::io::Result<Vec<u8>>>;

#[cfg(target_os = "macos")]
type WhisperStderrReader = JoinHandle<std::io::Result<Option<String>>>;

#[cfg(target_os = "macos")]
#[derive(Clone, Default)]
pub(crate) struct WhisperChildProcesses {
    inner: Arc<WhisperChildProcessRegistry>,
}

#[cfg(target_os = "macos")]
#[derive(Default)]
struct WhisperChildProcessRegistry {
    cancelled: AtomicBool,
    children: Mutex<HashMap<u32, Arc<Mutex<Child>>>>,
}

#[cfg(target_os = "macos")]
struct RunningWhisperChild {
    pid: u32,
    child: Arc<Mutex<Child>>,
    processes: WhisperChildProcesses,
}

#[cfg(target_os = "macos")]
impl WhisperChildProcesses {
    fn is_cancelled(&self) -> bool {
        self.inner.cancelled.load(Ordering::Acquire)
    }

    fn spawn(&self, command: &mut Command) -> Result<RunningWhisperChild, WhisperCliFailure> {
        let mut children = self
            .inner
            .children
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if self.is_cancelled() {
            return Err(WhisperCliFailure {
                message: "Whisper oturumu iptal edildi".to_owned(),
                stderr_last_line: None,
                retry_with_cpu: false,
            });
        }
        let child = command.spawn().map_err(|error| WhisperCliFailure {
            message: format!("Whisper CLI başlatılamadı: {error}"),
            stderr_last_line: None,
            retry_with_cpu: false,
        })?;
        let pid = child.id();
        let child = Arc::new(Mutex::new(child));
        children.insert(pid, Arc::clone(&child));
        Ok(RunningWhisperChild {
            pid,
            child,
            processes: self.clone(),
        })
    }

    pub(crate) fn terminate_all(&self) -> Result<(), String> {
        terminate_whisper_processes(std::slice::from_ref(self))
    }

    fn remove(&self, pid: u32) {
        self.inner
            .children
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .remove(&pid);
    }
}

#[cfg(target_os = "macos")]
pub(crate) fn terminate_whisper_processes(
    processes: &[WhisperChildProcesses],
) -> Result<(), String> {
    let mut children_by_pid = HashMap::new();
    for processes in processes {
        processes.inner.cancelled.store(true, Ordering::Release);
        for (pid, child) in processes
            .inner
            .children
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .iter()
        {
            children_by_pid.insert(*pid, Arc::clone(child));
        }
    }

    let children = children_by_pid.into_iter().collect::<Vec<_>>();
    let deadline = Instant::now() + WHISPER_CHILD_REAP_TIMEOUT;
    let signal_error = signal_whisper_children(&children);
    let reap_error = reap_whisper_children(children, deadline);
    signal_error.or(reap_error).map_or(Ok(()), Err)
}

#[cfg(target_os = "macos")]
fn signal_whisper_children(children: &[(u32, Arc<Mutex<Child>>)]) -> Option<String> {
    let mut first_error = None;
    for (pid, child) in children {
        let mut child = child
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if let Err(error) = signal_whisper_process_group(*pid) {
            first_error.get_or_insert(error);
        }
        if !matches!(child.try_wait(), Ok(Some(_))) {
            if let Err(error) = signal_whisper_process(*pid) {
                first_error.get_or_insert(error);
            }
        }
    }
    first_error
}

#[cfg(target_os = "macos")]
fn reap_whisper_children(
    mut pending: Vec<(u32, Arc<Mutex<Child>>)>,
    deadline: Instant,
) -> Option<String> {
    let mut first_error = None;
    while !pending.is_empty() && Instant::now() < deadline {
        let mut still_pending = Vec::new();
        for (pid, child) in pending {
            let status = child
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner)
                .try_wait();
            match status {
                Ok(Some(_)) => {}
                Ok(None) => still_pending.push((pid, child)),
                Err(error) => {
                    first_error.get_or_insert_with(|| {
                        format!("Whisper CLI {pid} süreci reap edilemedi: {error}")
                    });
                    still_pending.push((pid, child));
                }
            }
        }
        pending = still_pending;
        if !pending.is_empty() {
            std::thread::sleep(
                WHISPER_CHILD_REAP_POLL_INTERVAL
                    .min(deadline.saturating_duration_since(Instant::now())),
            );
        }
    }
    if !pending.is_empty() {
        let pids = pending
            .iter()
            .map(|(pid, _)| pid.to_string())
            .collect::<Vec<_>>()
            .join(", ");
        first_error.get_or_insert_with(|| {
            format!(
                "Whisper CLI süreçleri {WHISPER_CHILD_REAP_TIMEOUT:?} içinde reap edilemedi: {pids}"
            )
        });
    }
    first_error
}

#[cfg(target_os = "macos")]
impl RunningWhisperChild {
    fn try_wait(&self) -> std::io::Result<Option<ExitStatus>> {
        self.child
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .try_wait()
    }

    fn terminate(&self) -> Result<(), String> {
        terminate_whisper_child(self.pid, &self.child)
    }
}

#[cfg(target_os = "macos")]
impl Drop for RunningWhisperChild {
    fn drop(&mut self) {
        let still_running = self
            .child
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .try_wait()
            .map_or(true, |status| status.is_none());
        if still_running {
            if let Err(error) = terminate_whisper_child(self.pid, &self.child) {
                eprintln!("Whisper CLI süreci temizlenemedi: {error}");
            }
        }
        self.processes.remove(self.pid);
    }
}

#[cfg(target_os = "macos")]
fn terminate_whisper_child(pid: u32, child: &Arc<Mutex<Child>>) -> Result<(), String> {
    let mut child = child
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner);
    let group_result = signal_whisper_process_group(pid);
    let current_status = child.try_wait();
    let child_result = match current_status {
        Ok(Some(_)) => Ok(()),
        Ok(None) | Err(_) => signal_whisper_process(pid),
    };
    let deadline = Instant::now() + WHISPER_CHILD_REAP_TIMEOUT;
    loop {
        match child.try_wait() {
            Ok(Some(_)) => break,
            Ok(None) if Instant::now() < deadline => {
                std::thread::sleep(
                    WHISPER_CHILD_REAP_POLL_INTERVAL
                        .min(deadline.saturating_duration_since(Instant::now())),
                );
            }
            Ok(None) => {
                return Err(format!(
                    "Whisper CLI {pid} süreci {WHISPER_CHILD_REAP_TIMEOUT:?} içinde reap edilemedi"
                ));
            }
            Err(error) => return Err(format!("Whisper CLI {pid} reap edilemedi: {error}")),
        }
    }
    group_result.and(child_result)
}

#[cfg(target_os = "macos")]
fn signal_whisper_process_group(pid: u32) -> Result<(), String> {
    let pid = i32::try_from(pid).map_err(|error| format!("Whisper CLI PID geçersiz: {error}"))?;
    signal_whisper_target(-pid)
        .map_err(|error| format!("Whisper CLI süreç grubu öldürülemedi: {error}"))
}

#[cfg(target_os = "macos")]
fn signal_whisper_process(pid: u32) -> Result<(), String> {
    let pid = i32::try_from(pid).map_err(|error| format!("Whisper CLI PID geçersiz: {error}"))?;
    signal_whisper_target(pid).map_err(|error| format!("Whisper CLI öldürülemedi: {error}"))
}

#[cfg(target_os = "macos")]
fn signal_whisper_target(pid: i32) -> std::io::Result<()> {
    extern "C" {
        fn kill(pid: i32, signal: i32) -> i32;
    }

    let result = unsafe { kill(pid, POSIX_SIGKILL) };
    if result == 0 {
        return Ok(());
    }
    let error = std::io::Error::last_os_error();
    if error.raw_os_error() == Some(POSIX_ESRCH) {
        Ok(())
    } else {
        Err(error)
    }
}

#[cfg(target_os = "macos")]
#[derive(Debug)]
struct WhisperCliFailure {
    message: String,
    stderr_last_line: Option<String>,
    retry_with_cpu: bool,
}

#[cfg(target_os = "macos")]
enum WhisperCliWaitOutcome {
    Exited(ExitStatus),
    Cancelled,
    TimedOut,
}

#[cfg(target_os = "macos")]
#[cfg(test)]
fn run_whisper_cli(
    whisper_cli_path: &Path,
    wav_path: &Path,
    model_path: &Path,
    locale: &str,
    cancelled: &AtomicBool,
) -> Result<Option<String>, String> {
    run_whisper_cli_with_children(
        whisper_cli_path,
        wav_path,
        model_path,
        locale,
        cancelled,
        &WhisperChildProcesses::default(),
    )
}

#[cfg(target_os = "macos")]
fn run_whisper_cli_with_children(
    whisper_cli_path: &Path,
    wav_path: &Path,
    model_path: &Path,
    locale: &str,
    cancelled: &AtomicBool,
    child_processes: &WhisperChildProcesses,
) -> Result<Option<String>, String> {
    if cancelled.load(Ordering::Acquire) || child_processes.is_cancelled() {
        return Ok(None);
    }
    let gpu_timeout = whisper_gpu_timeout(wav_path).unwrap_or_else(|error| {
        eprintln!("Whisper WAV süresi okunamadı, GPU için en az süre kullanılacak: {error}");
        WHISPER_GPU_MIN_TIMEOUT
    });
    let gpu_result = run_whisper_cli_attempt_with_children(
        whisper_cli_path,
        wav_path,
        model_path,
        locale,
        false,
        gpu_timeout,
        cancelled,
        child_processes,
    );
    let gpu_failure = match gpu_result {
        Ok(result) => return Ok(result),
        Err(failure) if failure.retry_with_cpu => failure,
        Err(failure) => {
            log_whisper_cli_failure(&failure, None);
            return Err(WHISPER_CLI_USER_ERROR.to_owned());
        }
    };
    if cancelled.load(Ordering::Acquire) || child_processes.is_cancelled() {
        return Ok(None);
    }

    let cpu_timeout = whisper_cpu_timeout(wav_path).unwrap_or_else(|error| {
        eprintln!("Whisper WAV süresi okunamadı, CPU için en az süre kullanılacak: {error}");
        WHISPER_CPU_MIN_TIMEOUT
    });
    match run_whisper_cli_attempt_with_children(
        whisper_cli_path,
        wav_path,
        model_path,
        locale,
        true,
        cpu_timeout,
        cancelled,
        child_processes,
    ) {
        Ok(result) => Ok(result),
        Err(cpu_failure) => {
            log_whisper_cli_failure(&cpu_failure, Some(&gpu_failure));
            Err(WHISPER_CLI_USER_ERROR.to_owned())
        }
    }
}

#[cfg(target_os = "macos")]
#[cfg(test)]
fn run_whisper_cli_attempt(
    whisper_cli_path: &Path,
    wav_path: &Path,
    model_path: &Path,
    locale: &str,
    use_cpu: bool,
    timeout: Duration,
    cancelled: &AtomicBool,
) -> Result<Option<String>, WhisperCliFailure> {
    run_whisper_cli_attempt_with_children(
        whisper_cli_path,
        wav_path,
        model_path,
        locale,
        use_cpu,
        timeout,
        cancelled,
        &WhisperChildProcesses::default(),
    )
}

#[cfg(target_os = "macos")]
fn run_whisper_cli_attempt_with_children(
    whisper_cli_path: &Path,
    wav_path: &Path,
    model_path: &Path,
    locale: &str,
    use_cpu: bool,
    timeout: Duration,
    cancelled: &AtomicBool,
    child_processes: &WhisperChildProcesses,
) -> Result<Option<String>, WhisperCliFailure> {
    let (child, stdout_reader, stderr_reader) = match spawn_whisper_cli(
        whisper_cli_path,
        wav_path,
        model_path,
        locale,
        use_cpu,
        child_processes,
    ) {
        Ok(child) => child,
        Err(_) if cancelled.load(Ordering::Acquire) || child_processes.is_cancelled() => {
            return Ok(None);
        }
        Err(error) => return Err(error),
    };
    let wait_outcome = wait_for_whisper_cli(&child, cancelled, timeout);
    let stdout = collect_whisper_stdout(stdout_reader);
    let stderr = collect_whisper_stderr(stderr_reader);
    if matches!(&wait_outcome, Ok(WhisperCliWaitOutcome::Cancelled))
        || cancelled.load(Ordering::Acquire)
        || child_processes.is_cancelled()
    {
        return Ok(None);
    }
    let stderr_last_line = stderr.map_err(|error| WhisperCliFailure {
        message: format!("Whisper CLI stderr okunamadı: {error}"),
        stderr_last_line: None,
        retry_with_cpu: false,
    })?;
    let wait_outcome = wait_outcome.map_err(|error| WhisperCliFailure {
        message: error,
        stderr_last_line: stderr_last_line.clone(),
        retry_with_cpu: false,
    })?;

    match wait_outcome {
        WhisperCliWaitOutcome::Cancelled => Ok(None),
        WhisperCliWaitOutcome::TimedOut => Err(WhisperCliFailure {
            message: format!("Whisper CLI {timeout:?} içinde tamamlanmadı"),
            stderr_last_line,
            retry_with_cpu: false,
        }),
        WhisperCliWaitOutcome::Exited(status) if !status.success() => Err(WhisperCliFailure {
            message: format!("Whisper CLI başarısız oldu: {status}"),
            stderr_last_line,
            retry_with_cpu: !use_cpu,
        }),
        WhisperCliWaitOutcome::Exited(_) => {
            let output = stdout.map_err(|error| WhisperCliFailure {
                message: error,
                stderr_last_line: stderr_last_line.clone(),
                retry_with_cpu: false,
            })?;
            let text = String::from_utf8(output).map_err(|error| WhisperCliFailure {
                message: format!("Whisper CLI çıktısı UTF-8 değil: {error}"),
                stderr_last_line: stderr_last_line.clone(),
                retry_with_cpu: false,
            })?;
            let text = text
                .lines()
                .map(str::trim)
                .filter(|line| !line.is_empty())
                .collect::<Vec<_>>()
                .join(" ");
            if text.is_empty() {
                return Err(WhisperCliFailure {
                    message: "Whisper CLI boş döküm üretti".to_owned(),
                    stderr_last_line,
                    retry_with_cpu: false,
                });
            }
            Ok(filter_hallucinated_transcription(text))
        }
    }
}

fn filter_hallucinated_transcription(text: String) -> Option<String> {
    let normalized = normalize_whisper_text(&text);
    let english_normalized = normalized.replace('ı', "i");
    let is_hallucination = matches!(
        normalized.as_str(),
        "izlediğiniz için teşekkür ederim"
            | "izlediğiniz için teşekkürler"
            | "abone olmayı unutmayın"
            | "beğenmeyi ve abone olmayı unutmayın"
    ) || normalized == "altyazı"
        || normalized.starts_with("altyazı ")
        || english_normalized == "thank you for watching"
        || english_normalized == "thanks for watching"
        || english_normalized == "please subscribe"
        || english_normalized == "subtitles by"
        || english_normalized.starts_with("subtitles by ");

    (!is_hallucination).then_some(text)
}

fn normalize_whisper_text(text: &str) -> String {
    let mut normalized = String::with_capacity(text.len());
    for character in text.chars() {
        match character {
            'I' => normalized.push('ı'),
            'İ' => normalized.push('i'),
            '\u{0307}' => {}
            character if character.is_alphanumeric() => {
                for lowercase in character.to_lowercase() {
                    if lowercase != '\u{0307}' {
                        normalized.push(lowercase);
                    }
                }
            }
            character if character.is_whitespace() => normalized.push(' '),
            _ => normalized.push(' '),
        }
    }
    normalized.split_whitespace().collect::<Vec<_>>().join(" ")
}

#[cfg(target_os = "macos")]
fn spawn_whisper_cli(
    whisper_cli_path: &Path,
    wav_path: &Path,
    model_path: &Path,
    locale: &str,
    use_cpu: bool,
    child_processes: &WhisperChildProcesses,
) -> Result<
    (
        RunningWhisperChild,
        WhisperOutputReader,
        WhisperStderrReader,
    ),
    WhisperCliFailure,
> {
    let language = whisper_language_code(locale);
    let thread_count = std::thread::available_parallelism()
        .map_or(1, usize::from)
        .min(WHISPER_CLI_THREAD_LIMIT);
    let mut command = Command::new(whisper_cli_path);
    use std::os::unix::process::CommandExt;
    command.process_group(0);
    if use_cpu {
        command.arg(WHISPER_CPU_FLAG);
    }
    command
        .arg("-m")
        .arg(model_path)
        .arg("-l")
        .arg(language)
        .args(["--no-speech-thold", WHISPER_NO_SPEECH_THRESHOLD])
        .args(["-nt", "-np", "-f"])
        .arg(wav_path)
        .arg("-t")
        .arg(thread_count.to_string())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped());
    let child = child_processes.spawn(&mut command)?;
    let (stdout, stderr) = {
        let mut process = child
            .child
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        (process.stdout.take(), process.stderr.take())
    };
    let (Some(mut stdout), Some(stderr)) = (stdout, stderr) else {
        return Err(fail_after_terminating_cli(
            &child,
            "Whisper CLI boruları açılamadı",
        ));
    };
    let output_reader = std::thread::spawn(move || {
        let mut output = Vec::new();
        stdout.read_to_end(&mut output).map(|_| output)
    });
    let stderr_reader = std::thread::spawn(move || {
        let mut reader = std::io::BufReader::new(stderr);
        let mut last_line = None;
        let mut line = Vec::new();
        loop {
            line.clear();
            if reader.read_until(b'\n', &mut line)? == 0 {
                break;
            }
            let line = String::from_utf8_lossy(&line);
            let line = line.trim();
            if !line.is_empty() {
                last_line = Some(line.to_owned());
            }
        }
        Ok(last_line)
    });
    Ok((child, output_reader, stderr_reader))
}

#[cfg(target_os = "macos")]
fn wait_for_whisper_cli(
    child: &RunningWhisperChild,
    cancelled: &AtomicBool,
    timeout: Duration,
) -> Result<WhisperCliWaitOutcome, String> {
    let started = Instant::now();
    loop {
        if cancelled.load(Ordering::Acquire) || child.processes.is_cancelled() {
            child.terminate()?;
            return Ok(WhisperCliWaitOutcome::Cancelled);
        }
        match child.try_wait() {
            Ok(Some(status)) => return Ok(WhisperCliWaitOutcome::Exited(status)),
            Ok(None) => {}
            Err(error) => {
                let cleanup = child.terminate();
                return Err(match cleanup {
                    Ok(()) => format!("Whisper CLI durumu okunamadı: {error}"),
                    Err(cleanup_error) => format!(
                        "Whisper CLI durumu okunamadı: {error}; süreç kapatılamadı: {cleanup_error}"
                    ),
                });
            }
        }
        if started.elapsed() >= timeout {
            child.terminate()?;
            return Ok(WhisperCliWaitOutcome::TimedOut);
        }
        std::thread::sleep(WHISPER_CLI_POLL_INTERVAL);
    }
}

#[cfg(target_os = "macos")]
fn collect_whisper_stdout(output_reader: WhisperOutputReader) -> Result<Vec<u8>, String> {
    output_reader
        .join()
        .map_err(|_| "Whisper CLI stdout okuyucusu çöktü".to_owned())?
        .map_err(|error| format!("Whisper CLI çıktısı okunamadı: {error}"))
}

#[cfg(target_os = "macos")]
fn collect_whisper_stderr(stderr_reader: WhisperStderrReader) -> Result<Option<String>, String> {
    stderr_reader
        .join()
        .map_err(|_| "Whisper CLI stderr okuyucusu çöktü".to_owned())?
        .map_err(|error| format!("Whisper CLI stderr okunamadı: {error}"))
}

#[cfg(target_os = "macos")]
fn fail_after_terminating_cli(child: &RunningWhisperChild, message: &str) -> WhisperCliFailure {
    let cleanup_error = child.terminate().err();
    WhisperCliFailure {
        message: cleanup_error.map_or_else(
            || message.to_owned(),
            |error| format!("{message}; Whisper CLI kapatılamadı: {error}"),
        ),
        stderr_last_line: None,
        retry_with_cpu: false,
    }
}

#[cfg(target_os = "macos")]
fn whisper_gpu_timeout(wav_path: &Path) -> Result<Duration, String> {
    let recording_duration = whisper_wav_duration(wav_path)?;
    let scaled_timeout = Duration::from_secs_f64(
        recording_duration.as_secs_f64() * WHISPER_GPU_TIMEOUT_MULTIPLIER
            + WHISPER_GPU_TIMEOUT_BUFFER.as_secs_f64(),
    );
    Ok(scaled_timeout.max(WHISPER_GPU_MIN_TIMEOUT))
}

#[cfg(target_os = "macos")]
fn whisper_cpu_timeout(wav_path: &Path) -> Result<Duration, String> {
    let recording_duration = whisper_wav_duration(wav_path)?;
    let seconds = recording_duration.as_secs_f64() * WHISPER_CPU_TIMEOUT_MULTIPLIER;
    Ok(Duration::from_secs_f64(seconds).max(WHISPER_CPU_MIN_TIMEOUT))
}

#[cfg(target_os = "macos")]
fn whisper_wav_duration(wav_path: &Path) -> Result<Duration, String> {
    let (byte_rate, data_size) = whisper_wav_metrics(wav_path)?;
    let seconds = f64::from(data_size) / f64::from(byte_rate);
    Ok(Duration::from_secs_f64(seconds))
}

#[cfg(target_os = "macos")]
fn whisper_wav_metrics(wav_path: &Path) -> Result<(u32, u32), String> {
    let mut wav = File::open(wav_path).map_err(|error| format!("WAV açılamadı: {error}"))?;
    let mut header = [0_u8; WAV_CONTAINER_HEADER_SIZE as usize];
    wav.read_exact(&mut header)
        .map_err(|error| format!("WAV başlığı okunamadı: {error}"))?;
    if &header[..4] != b"RIFF" || &header[8..12] != b"WAVE" {
        return Err("Dosya RIFF/WAVE değil".to_owned());
    }

    let file_size = wav
        .metadata()
        .map_err(|error| format!("WAV boyutu okunamadı: {error}"))?
        .len();
    let (mut byte_rate, mut data_size) = (None, None);
    while byte_rate.is_none() || data_size.is_none() {
        let Some((chunk_id, chunk_size)) = read_wav_chunk_header(&mut wav, file_size)? else {
            break;
        };
        match &chunk_id {
            b"fmt " => byte_rate = Some(read_wav_byte_rate(&mut wav, chunk_size)?),
            b"data" => {
                data_size = Some(chunk_size);
                if byte_rate.is_none() {
                    skip_wav_chunk(&mut wav, chunk_size)?;
                }
            }
            _ => skip_wav_chunk(&mut wav, chunk_size)?,
        }
    }
    let byte_rate = byte_rate.ok_or_else(|| "WAV biçim parçası yok".to_owned())?;
    let data_size = data_size.ok_or_else(|| "WAV ses verisi yok".to_owned())?;
    if byte_rate == 0 {
        return Err("WAV byte rate sıfır".to_owned());
    }
    Ok((byte_rate, data_size))
}

#[cfg(target_os = "macos")]
fn read_wav_chunk_header(wav: &mut File, file_size: u64) -> Result<Option<([u8; 4], u32)>, String> {
    let position = wav
        .stream_position()
        .map_err(|error| format!("WAV konumu okunamadı: {error}"))?;
    let remaining = file_size.saturating_sub(position);
    if remaining == 0 {
        return Ok(None);
    }
    if remaining < WAV_CHUNK_HEADER_SIZE {
        return Err("WAV parça başlığı eksik".to_owned());
    }
    let mut header = [0_u8; WAV_CHUNK_HEADER_SIZE as usize];
    wav.read_exact(&mut header)
        .map_err(|error| format!("WAV parça başlığı okunamadı: {error}"))?;
    let chunk_size = u32::from_le_bytes(header[4..8].try_into().unwrap());
    let padded_size = u64::from(chunk_size) + u64::from(chunk_size) % WAV_CHUNK_ALIGNMENT;
    if remaining - WAV_CHUNK_HEADER_SIZE < padded_size {
        return Err("WAV parçası eksik".to_owned());
    }
    Ok(Some((header[..4].try_into().unwrap(), chunk_size)))
}

#[cfg(target_os = "macos")]
fn read_wav_byte_rate(wav: &mut File, chunk_size: u32) -> Result<u32, String> {
    if chunk_size < WAV_FORMAT_CHUNK_MIN_SIZE {
        return Err("WAV biçim parçası eksik".to_owned());
    }
    let mut format = [0_u8; WAV_FORMAT_CHUNK_MIN_SIZE as usize];
    wav.read_exact(&mut format)
        .map_err(|error| format!("WAV biçimi okunamadı: {error}"))?;
    let byte_rate = u32::from_le_bytes(
        format[WAV_BYTE_RATE_OFFSET..WAV_BYTE_RATE_OFFSET + WAV_BYTE_RATE_SIZE]
            .try_into()
            .unwrap(),
    );
    let remaining_size = u64::from(chunk_size - WAV_FORMAT_CHUNK_MIN_SIZE)
        + u64::from(chunk_size) % WAV_CHUNK_ALIGNMENT;
    wav.seek(SeekFrom::Current(remaining_size as i64))
        .map_err(|error| format!("WAV biçim parçası atlanamadı: {error}"))?;
    Ok(byte_rate)
}

#[cfg(target_os = "macos")]
fn skip_wav_chunk(wav: &mut File, chunk_size: u32) -> Result<(), String> {
    let padded_size = u64::from(chunk_size) + u64::from(chunk_size) % WAV_CHUNK_ALIGNMENT;
    wav.seek(SeekFrom::Current(padded_size as i64))
        .map_err(|error| format!("WAV parçası atlanamadı: {error}"))?;
    Ok(())
}

#[cfg(target_os = "macos")]
fn log_whisper_cli_failure(failure: &WhisperCliFailure, fallback: Option<&WhisperCliFailure>) {
    let last_line = failure
        .stderr_last_line
        .as_deref()
        .or_else(|| fallback.and_then(|previous| previous.stderr_last_line.as_deref()));
    match last_line {
        Some(line) => eprintln!("Whisper CLI stderr son satırı: {line}"),
        None => eprintln!("Whisper CLI başarısız: {}", failure.message),
    }
}

#[tauri::command]
pub async fn whisper_model_status(
    app: AppHandle,
    manager: State<'_, WhisperManager>,
) -> Result<WhisperModelStatus, String> {
    manager.inner().clone().model_status(&app).await
}

#[tauri::command]
pub async fn whisper_model_download(
    app: AppHandle,
    manager: State<'_, WhisperManager>,
) -> Result<(), String> {
    let manager = manager.inner().clone();
    tauri::async_runtime::spawn_blocking(move || manager.start_download(app))
        .await
        .map_err(|error| format!("Whisper indirme başlatma işi başarısız: {error}"))?
}

#[tauri::command]
pub fn whisper_model_cancel(manager: State<'_, WhisperManager>) -> Result<(), String> {
    manager.cancel_download()
}

#[tauri::command]
pub async fn whisper_model_delete(
    app: AppHandle,
    manager: State<'_, WhisperManager>,
) -> Result<(), String> {
    let manager = manager.inner().clone();
    tauri::async_runtime::spawn_blocking(move || manager.delete_model(&app))
        .await
        .map_err(|error| format!("Whisper model silme işi başarısız: {error}"))?
}

#[tauri::command]
pub fn voice_engine_get(app: AppHandle) -> Result<String, String> {
    #[cfg(target_os = "macos")]
    {
        let preference_path = app
            .path()
            .app_data_dir()
            .map_err(|error| format!("Uygulama veri dizini bulunamadı: {error}"))?
            .join("voice-engine.json");
        return Ok(fs::read_to_string(preference_path)
            .ok()
            .and_then(|json| serde_json::from_str::<EnginePreference>(&json).ok())
            .map_or_else(|| "apple".to_owned(), |preference| preference.engine));
    }

    #[cfg(not(target_os = "macos"))]
    {
        let _ = app;
        Err("Bu cihazda dikte yok".to_owned())
    }
}

#[tauri::command]
pub fn voice_engine_set(app: AppHandle, engine: String) -> Result<(), String> {
    #[cfg(target_os = "macos")]
    {
        if engine != "apple" && engine != "whisper" {
            return Err("Bilinmeyen dikte motoru".to_owned());
        }
        let data_dir = app
            .path()
            .app_data_dir()
            .map_err(|error| format!("Uygulama veri dizini bulunamadı: {error}"))?;
        fs::create_dir_all(&data_dir)
            .map_err(|error| format!("Ses ayarı dizini oluşturulamadı: {error}"))?;
        let path = data_dir.join("voice-engine.json");
        let temporary = data_dir.join("voice-engine.json.part");
        let json = serde_json::to_vec(&EnginePreference { engine })
            .map_err(|error| format!("Ses tercihi kodlanamadı: {error}"))?;
        fs::write(&temporary, json).map_err(|error| format!("Ses tercihi yazılamadı: {error}"))?;
        fs::rename(&temporary, &path)
            .map_err(|error| format!("Ses tercihi kaydedilemedi: {error}"))?;
        return Ok(());
    }

    #[cfg(not(target_os = "macos"))]
    {
        let _ = (app, engine);
        Err("Bu cihazda dikte yok".to_owned())
    }
}

#[cfg(target_os = "macos")]
#[derive(Deserialize, Serialize)]
struct EnginePreference {
    engine: String,
}

#[cfg(target_os = "macos")]
fn app_model_path(app: &AppHandle) -> Result<PathBuf, String> {
    app.path()
        .app_data_dir()
        .map(|path| path.join("whisper").join(MODEL_FILE_NAME))
        .map_err(|error| format!("Uygulama veri dizini bulunamadı: {error}"))
}

#[cfg(target_os = "macos")]
fn app_model_part_path(app: &AppHandle) -> Result<PathBuf, String> {
    Ok(app_model_path(app)?.with_file_name(format!("{MODEL_FILE_NAME}.part")))
}

#[cfg(target_os = "macos")]
fn external_model_path() -> Option<PathBuf> {
    std::env::var_os("HOME").map(|home| {
        PathBuf::from(home)
            .join(".local/share/whisper")
            .join(MODEL_FILE_NAME)
    })
}

#[cfg(target_os = "macos")]
fn resolve_model_candidates<F>(
    managed_path: PathBuf,
    external_path: Option<PathBuf>,
    mut validate: F,
) -> Result<ModelResolution, String>
where
    F: FnMut(&Path) -> Result<ModelCandidateState, String>,
{
    match validate(&managed_path)? {
        ModelCandidateState::Valid => {
            return Ok(ModelResolution::Ready(ModelLocation {
                path: managed_path,
                managed: true,
            }));
        }
        ModelCandidateState::Verifying => return Ok(ModelResolution::Verifying),
        ModelCandidateState::Invalid => {}
    }
    if let Some(path) = external_path {
        match validate(&path)? {
            ModelCandidateState::Valid => {
                return Ok(ModelResolution::Ready(ModelLocation {
                    path,
                    managed: false,
                }));
            }
            ModelCandidateState::Verifying => return Ok(ModelResolution::Verifying),
            ModelCandidateState::Invalid => {}
        }
    }
    Ok(ModelResolution::Missing)
}

#[cfg(target_os = "macos")]
fn cached_model_validation(app: &AppHandle, path: &Path) -> Result<Option<bool>, String> {
    let metadata = match fs::metadata(path) {
        Ok(metadata) => metadata,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(Some(false)),
        Err(error) => return Err(format!("Whisper dosyası okunamadı: {error}")),
    };
    if metadata.len() != MODEL_EXPECTED_SIZE {
        return Ok(Some(false));
    }
    let modified_ns = metadata
        .modified()
        .map_err(|error| format!("Whisper dosya zamanı okunamadı: {error}"))?
        .duration_since(UNIX_EPOCH)
        .map_err(|error| format!("Whisper dosya zamanı geçersiz: {error}"))?
        .as_nanos();
    let path_key = path.to_string_lossy();
    Ok(load_verification_cache(app)?
        .entries
        .into_iter()
        .find_map(|entry| {
            (entry.path == path_key
                && entry.size == metadata.len()
                && entry.modified_ns == modified_ns)
                .then_some(entry.valid)
        }))
}

#[cfg(target_os = "macos")]
fn verify_model_file(app: &AppHandle, path: &Path) -> Result<bool, String> {
    if let Some(valid) = cached_model_validation(app, path)? {
        return Ok(valid);
    }
    let metadata = match fs::metadata(path) {
        Ok(metadata) => metadata,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(false),
        Err(error) => return Err(format!("Whisper dosyası okunamadı: {error}")),
    };
    if metadata.len() != MODEL_EXPECTED_SIZE {
        return Ok(false);
    }
    let modified = metadata
        .modified()
        .map_err(|error| format!("Whisper dosya zamanı okunamadı: {error}"))?
        .duration_since(UNIX_EPOCH)
        .map_err(|error| format!("Whisper dosya zamanı geçersiz: {error}"))?
        .as_nanos();
    let path_key = path.to_string_lossy().into_owned();
    if let Some(entry) = load_verification_cache(app)?
        .entries
        .into_iter()
        .find(|entry| {
            entry.path == path_key && entry.size == metadata.len() && entry.modified_ns == modified
        })
    {
        return Ok(entry.valid);
    }

    let valid = sha256_file(path)? == MODEL_EXPECTED_SHA256;
    save_verification_entry_with_snapshot(
        app,
        VerificationEntry {
            path: path_key,
            size: metadata.len(),
            modified_ns: modified,
            valid,
        },
    )?;
    Ok(valid)
}

#[cfg(target_os = "macos")]
fn save_verification_entry(app: &AppHandle, path: &Path, valid: bool) -> Result<(), String> {
    let metadata = fs::metadata(path)
        .map_err(|error| format!("Whisper modeli doğrulaması kaydedilemedi: {error}"))?;
    let modified_ns = metadata
        .modified()
        .map_err(|error| format!("Whisper dosya zamanı okunamadı: {error}"))?
        .duration_since(UNIX_EPOCH)
        .map_err(|error| format!("Whisper dosya zamanı geçersiz: {error}"))?
        .as_nanos();
    save_verification_entry_with_snapshot(
        app,
        VerificationEntry {
            path: path.to_string_lossy().into_owned(),
            size: metadata.len(),
            modified_ns,
            valid,
        },
    )
}

#[cfg(target_os = "macos")]
fn save_verification_entry_with_snapshot(
    app: &AppHandle,
    entry: VerificationEntry,
) -> Result<(), String> {
    let cache_path = verification_cache_path(app)?;
    let mut cache = load_verification_cache(app)?;
    cache.entries.retain(|existing| existing.path != entry.path);
    cache.entries.push(entry);
    let Some(parent) = cache_path.parent() else {
        return Err("Whisper doğrulama önbelleği yolu geçersiz".to_owned());
    };
    fs::create_dir_all(parent)
        .map_err(|error| format!("Whisper doğrulama dizini oluşturulamadı: {error}"))?;
    let temporary = cache_path.with_extension("json.part");
    let json = serde_json::to_vec(&cache)
        .map_err(|error| format!("Whisper doğrulama önbelleği kodlanamadı: {error}"))?;
    fs::write(&temporary, json)
        .map_err(|error| format!("Whisper doğrulama önbelleği yazılamadı: {error}"))?;
    fs::rename(&temporary, &cache_path)
        .map_err(|error| format!("Whisper doğrulama önbelleği kaydedilemedi: {error}"))
}

#[cfg(target_os = "macos")]
fn remove_verification_entries(app: &AppHandle, path: &Path) -> Result<(), String> {
    let cache_path = verification_cache_path(app)?;
    let mut cache = load_verification_cache(app)?;
    let path = path.to_string_lossy();
    cache.entries.retain(|entry| entry.path != path);
    if !cache_path.exists() {
        return Ok(());
    }
    let json = serde_json::to_vec(&cache)
        .map_err(|error| format!("Whisper doğrulama önbelleği kodlanamadı: {error}"))?;
    fs::write(&cache_path, json)
        .map_err(|error| format!("Whisper doğrulama önbelleği güncellenemedi: {error}"))
}

#[cfg(target_os = "macos")]
fn verification_cache_path(app: &AppHandle) -> Result<PathBuf, String> {
    app.path()
        .app_data_dir()
        .map(|path| path.join("whisper").join("model-validation.json"))
        .map_err(|error| format!("Uygulama veri dizini bulunamadı: {error}"))
}

#[cfg(target_os = "macos")]
fn load_verification_cache(app: &AppHandle) -> Result<VerificationCache, String> {
    let path = verification_cache_path(app)?;
    match fs::read(path) {
        Ok(bytes) => Ok(serde_json::from_slice(&bytes).unwrap_or_default()),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => {
            Ok(VerificationCache::default())
        }
        Err(error) => Err(format!("Whisper doğrulama önbelleği okunamadı: {error}")),
    }
}

#[cfg(target_os = "macos")]
fn sha256_file(path: &Path) -> Result<String, String> {
    let command = if Path::new("/usr/bin/shasum").is_file() {
        "/usr/bin/shasum"
    } else {
        "shasum"
    };
    let output = std::process::Command::new(command)
        .args(["-a", "256"])
        .arg(path)
        .output()
        .map_err(|error| format!("SHA-256 aracı çalıştırılamadı: {error}"))?;
    if !output.status.success() {
        return Err("Whisper SHA-256 doğrulaması çalıştırılamadı".to_owned());
    }
    String::from_utf8(output.stdout)
        .map_err(|error| format!("SHA-256 çıktısı okunamadı: {error}"))?
        .split_whitespace()
        .next()
        .map(str::to_owned)
        .ok_or_else(|| "SHA-256 çıktısı boş".to_owned())
}

#[cfg(target_os = "macos")]
async fn download_to_part<F>(
    client: &reqwest::Client,
    url: &str,
    part_path: &Path,
    expected_size: u64,
    expected_hash: &str,
    cancelled: &AtomicBool,
    on_progress: F,
) -> Result<DownloadOutcome, String>
where
    F: FnMut(u64, u64),
{
    if let Some(parent) = part_path.parent() {
        fs::create_dir_all(parent)
            .map_err(|error| format!("Whisper indirme dizini oluşturulamadı: {error}"))?;
    }
    let mut downloaded = fs::metadata(part_path).map_or(0, |metadata| metadata.len());
    if downloaded == expected_size {
        validate_completed_part(part_path, expected_size, expected_hash)?;
        return Ok(DownloadOutcome::Complete);
    }
    if downloaded > expected_size {
        fs::remove_file(part_path)
            .map_err(|error| format!("Geçersiz Whisper parçası silinemedi: {error}"))?;
        downloaded = 0;
    }
    if cancelled.load(Ordering::Relaxed) {
        return Ok(DownloadOutcome::Cancelled);
    }

    let mut request = client.get(url);
    if let Some(range_header) = resume_range_header(downloaded) {
        request = request.header(reqwest::header::RANGE, range_header);
    }
    let response = match select(
        Box::pin(request.send()),
        Box::pin(wait_for_cancel(cancelled)),
    )
    .await
    {
        Either::Left((response, _)) => {
            response.map_err(|error| format!("Whisper modeli indirilemedi: {error}"))?
        }
        Either::Right(((), _)) => return Ok(DownloadOutcome::Cancelled),
    };
    let status = response.status();
    let content_range = response
        .headers()
        .get(reqwest::header::CONTENT_RANGE)
        .and_then(|value| value.to_str().ok())
        .map(str::to_owned);
    let content_length = response.content_length();
    let stream = response.bytes_stream().map(|chunk| {
        chunk
            .map(|bytes| bytes.to_vec())
            .map_err(|error| error.to_string())
    });
    consume_download_response(
        Box::pin(stream),
        status,
        content_range.as_deref(),
        content_length,
        downloaded,
        part_path,
        expected_size,
        expected_hash,
        cancelled,
        on_progress,
    )
    .await
}

#[cfg(target_os = "macos")]
type DownloadByteStream = Pin<Box<dyn Stream<Item = Result<Vec<u8>, String>> + Send>>;

#[cfg(target_os = "macos")]
async fn consume_download_response<F>(
    mut stream: DownloadByteStream,
    status: reqwest::StatusCode,
    content_range: Option<&str>,
    content_length: Option<u64>,
    mut downloaded: u64,
    part_path: &Path,
    expected_size: u64,
    expected_hash: &str,
    cancelled: &AtomicBool,
    mut on_progress: F,
) -> Result<DownloadOutcome, String>
where
    F: FnMut(u64, u64),
{
    let (total, append) = if downloaded > 0 && status == reqwest::StatusCode::PARTIAL_CONTENT {
        let content_range =
            content_range.ok_or_else(|| "Whisper sunucusu Range yanıtı vermedi".to_owned())?;
        (
            validate_resume_range(content_range, downloaded, expected_size)?,
            true,
        )
    } else if status == reqwest::StatusCode::OK {
        if downloaded > 0 {
            downloaded = 0;
        }
        (content_length.unwrap_or(expected_size), false)
    } else {
        return Err(format!("Whisper indirme sunucusu HTTP {status} döndürdü"));
    };
    if total != expected_size {
        return Err("Whisper modelinin bildirilen boyutu beklenenle uyuşmuyor".to_owned());
    }

    let mut file = if append {
        OpenOptions::new()
            .create(true)
            .append(true)
            .open(part_path)
            .map_err(|error| format!("Whisper parçası açılamadı: {error}"))?
    } else {
        File::create(part_path).map_err(|error| format!("Whisper parçası açılamadı: {error}"))?
    };
    let mut last_progress = Instant::now() - PROGRESS_INTERVAL;
    loop {
        let next_chunk = stream.next();
        let chunk = match select(Box::pin(next_chunk), Box::pin(wait_for_cancel(cancelled))).await {
            Either::Left((Some(chunk), _)) => chunk,
            Either::Left((None, _)) => break,
            Either::Right(((), _)) => {
                return finish_cancelled_part(file);
            }
        };
        let chunk = chunk.map_err(|error| format!("Whisper indirmesi yarıda kaldı: {error}"))?;
        write_download_chunk(&mut file, &chunk, &mut downloaded)?;
        if last_progress.elapsed() >= PROGRESS_INTERVAL {
            on_progress(downloaded, total);
            last_progress = Instant::now();
        }
    }
    file.flush()
        .map_err(|error| format!("Whisper parçası kapatılamadı: {error}"))?;
    file.sync_all()
        .map_err(|error| format!("Whisper parçası eşitlenemedi: {error}"))?;
    if cancelled.load(Ordering::Relaxed) {
        return Ok(DownloadOutcome::Cancelled);
    }
    on_progress(downloaded, total);
    if downloaded != expected_size {
        return Err(format!(
            "Whisper indirmesi eksik: {downloaded} / {expected_size} bayt"
        ));
    }
    validate_completed_part(part_path, expected_size, expected_hash)?;
    Ok(DownloadOutcome::Complete)
}

#[cfg(target_os = "macos")]
async fn wait_for_cancel(cancelled: &AtomicBool) {
    while !cancelled.load(Ordering::Relaxed) {
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
}

fn parse_content_range(value: &str) -> Option<(u64, u64)> {
    let range = value.strip_prefix("bytes ")?;
    let (span, total) = range.split_once('/')?;
    let (start, _end) = span.split_once('-')?;
    Some((start.parse().ok()?, total.parse().ok()?))
}

#[cfg(target_os = "macos")]
fn resume_range_header(offset: u64) -> Option<String> {
    (offset > 0).then(|| format!("bytes={offset}-"))
}

#[cfg(target_os = "macos")]
fn validate_resume_range(
    value: &str,
    expected_offset: u64,
    expected_total: u64,
) -> Result<u64, String> {
    let (start, total) =
        parse_content_range(value).ok_or_else(|| "Whisper Range başlığı geçersiz".to_owned())?;
    if start != expected_offset {
        return Err("Whisper Range yanıtı yanlış bayttan başladı".to_owned());
    }
    if total != expected_total {
        return Err("Whisper Range toplam boyutu beklenenle uyuşmuyor".to_owned());
    }
    Ok(total)
}

#[cfg(target_os = "macos")]
fn write_download_chunk(file: &mut File, chunk: &[u8], downloaded: &mut u64) -> Result<(), String> {
    file.write_all(chunk)
        .map_err(|error| format!("Whisper parçası yazılamadı: {error}"))?;
    *downloaded = downloaded.saturating_add(chunk.len() as u64);
    Ok(())
}

#[cfg(target_os = "macos")]
fn finish_cancelled_part(mut file: File) -> Result<DownloadOutcome, String> {
    file.flush()
        .map_err(|error| format!("Whisper parçası kapatılamadı: {error}"))?;
    file.sync_all()
        .map_err(|error| format!("Whisper parçası eşitlenemedi: {error}"))?;
    Ok(DownloadOutcome::Cancelled)
}

#[cfg(target_os = "macos")]
fn validate_completed_part(
    path: &Path,
    expected_size: u64,
    expected_hash: &str,
) -> Result<(), String> {
    let size = fs::metadata(path)
        .map_err(|error| format!("Whisper parçası okunamadı: {error}"))?
        .len();
    if size != expected_size {
        return Err(format!(
            "Whisper indirmesi eksik: {size} / {expected_size} bayt"
        ));
    }
    if sha256_file(path)? == expected_hash {
        return Ok(());
    }
    fs::remove_file(path)
        .map_err(|error| format!("Geçersiz Whisper modeli silinemedi: {error}"))?;
    Err("Whisper SHA-256 uyuşmuyor; indirilen dosya silindi".to_owned())
}

#[cfg(target_os = "macos")]
fn whisper_language_code(locale: &str) -> String {
    locale
        .split(['-', '_'])
        .next()
        .filter(|language| !language.is_empty())
        .unwrap_or("tr")
        .to_ascii_lowercase()
}

#[cfg(test)]
mod tests {
    use super::filter_hallucinated_transcription;

    #[test]
    fn known_whisper_hallucinations_are_filtered_after_normalization() {
        for text in [
            "İzlediğiniz için teşekkür ederim.",
            "İZLEDİĞİNİZ İÇİN TEŞEKKÜR EDERİM!!!",
            "izlediğiniz   için, teşekkürler!",
            "thank-you for watching.",
            "Altyazı M.K.",
            "ALTYAZI MK",
            "Altyazı: D.S.",
            "Altyazı düzenleyen: Mehmet Yılmaz",
            "Abone olmayı unutmayın.",
            "BEĞENMEYİ VE ABONE OLMAYI UNUTMAYIN!",
            "THANK YOU FOR WATCHING.",
            "Thanks for watching!!!",
            "Subtitles by Jane Doe.",
            "PLEASE SUBSCRIBE!",
        ] {
            assert_eq!(
                filter_hallucinated_transcription(text.to_owned()),
                None,
                "{text:?} should be filtered"
            );
        }
    }

    #[test]
    fn hallucination_phrases_inside_sentences_are_preserved() {
        for text in [
            "Dünkü videoda izlediğiniz için teşekkür ederim demiş.",
            "Şunu aynen yaz: please subscribe.",
            "Please subscribe to our channel tomorrow.",
        ] {
            assert_eq!(
                filter_hallucinated_transcription(text.to_owned()),
                Some(text.to_owned()),
                "{text:?} should be preserved"
            );
        }
    }

    #[cfg(target_os = "macos")]
    use super::{
        consume_download_response, resolve_model_candidates, resume_range_header, run_whisper_cli,
        run_whisper_cli_attempt, sha256_file, validate_resume_range, whisper_cpu_timeout,
        whisper_gpu_timeout, whisper_language_code, DownloadOutcome, ModelCandidateState,
        ModelResolution, WhisperChildProcesses, MODEL_FILE_NAME, WHISPER_GPU_MIN_TIMEOUT,
    };
    use super::{
        parse_content_range, WhisperManager, WhisperModelStatus, ACTIVE_SESSION_DELETE_ERROR,
    };
    #[cfg(target_os = "macos")]
    use std::{
        fs,
        os::unix::fs::PermissionsExt,
        path::Path,
        sync::atomic::{AtomicBool, AtomicU64},
        thread,
    };
    use std::{
        path::PathBuf,
        sync::{
            atomic::{AtomicUsize, Ordering},
            mpsc, Arc,
        },
        time::{Duration, Instant},
    };

    #[test]
    fn parses_content_range_start_and_total() {
        assert_eq!(parse_content_range("bytes 640-999/1000"), Some((640, 1000)));
        assert_eq!(parse_content_range("items 640-999/1000"), None);
        assert_eq!(parse_content_range("bytes 640-999/*"), None);
    }

    #[test]
    fn model_delete_is_rejected_while_a_whisper_session_is_active() {
        let manager = WhisperManager::default();
        let session = manager.reserve_whisper_session(None);

        assert_eq!(
            manager.lock_model_delete().unwrap_err(),
            ACTIVE_SESSION_DELETE_ERROR
        );

        drop(session);
        assert!(manager.lock_model_delete().is_ok());
    }

    #[test]
    fn active_model_verification_reports_verifying_and_deduplicates_work() {
        let manager = WhisperManager::default();
        let path = PathBuf::from("model-under-verification.bin");
        let (started_sender, started_receiver) = mpsc::channel();
        let (release_sender, release_receiver) = mpsc::channel();

        assert!(manager
            .start_model_verification(path.clone(), None, move || {
                started_sender.send(()).unwrap();
                release_receiver.recv().map_err(|error| error.to_string())?;
                Ok(true)
            })
            .unwrap());
        started_receiver
            .recv_timeout(Duration::from_secs(5))
            .expect("verification worker started");

        assert!(matches!(
            manager.verification_status(&path).unwrap(),
            Some(WhisperModelStatus::Verifying)
        ));

        let duplicate_runs = Arc::new(AtomicUsize::new(0));
        let duplicate_runs_for_worker = Arc::clone(&duplicate_runs);
        assert!(!manager
            .start_model_verification(path.clone(), None, move || {
                duplicate_runs_for_worker.fetch_add(1, Ordering::Relaxed);
                Ok(true)
            })
            .unwrap());
        assert_eq!(duplicate_runs.load(Ordering::Relaxed), 0);

        let job = manager.verification_job(&path).unwrap().unwrap();
        release_sender.send(()).unwrap();
        assert!(job.wait().unwrap());
        let deadline = Instant::now() + Duration::from_secs(5);
        while manager.verification_job(&path).unwrap().is_some() {
            assert!(
                Instant::now() < deadline,
                "verification job was not cleared"
            );
            std::thread::sleep(Duration::from_millis(1));
        }
    }

    #[test]
    fn failed_model_verification_is_cleared_and_can_be_retried() {
        let manager = WhisperManager::default();
        let path = PathBuf::from("model-retry-after-verification-error.bin");
        let attempts = Arc::new(AtomicUsize::new(0));
        let retry_succeeded = Arc::new(std::sync::atomic::AtomicBool::new(false));

        for expected_attempts in 1..=2 {
            let attempts_for_worker = Arc::clone(&attempts);
            let succeeded_for_worker = Arc::clone(&retry_succeeded);
            assert!(manager
                .start_model_verification(path.clone(), None, move || {
                    if attempts_for_worker.fetch_add(1, Ordering::Relaxed) == 0 {
                        return Err("simulated hash failure".to_owned());
                    }
                    succeeded_for_worker.store(true, Ordering::Relaxed);
                    Ok(true)
                })
                .unwrap());

            let deadline = Instant::now() + Duration::from_secs(5);
            while attempts.load(Ordering::Relaxed) < expected_attempts
                || manager.verification_job(&path).unwrap().is_some()
            {
                assert!(
                    Instant::now() < deadline,
                    "verification attempt did not finish"
                );
                std::thread::sleep(Duration::from_millis(1));
            }
        }

        assert_eq!(attempts.load(Ordering::Relaxed), 2);
        assert!(retry_succeeded.load(Ordering::Relaxed));
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn verified_model_resolution_prefers_app_data_then_external_install() {
        let managed = PathBuf::from("/app/data/whisper/model.bin");
        let external = PathBuf::from("/home/user/.local/share/whisper/model.bin");
        let selected = resolve_model_candidates(managed.clone(), Some(external.clone()), |path| {
            Ok(if path == managed {
                ModelCandidateState::Valid
            } else {
                ModelCandidateState::Invalid
            })
        })
        .unwrap();
        let ModelResolution::Ready(selected) = selected else {
            panic!("managed model should be selected");
        };
        assert_eq!(selected.path, managed);
        assert!(selected.managed);

        let selected = resolve_model_candidates(
            PathBuf::from("/missing/model.bin"),
            Some(external.clone()),
            |path| {
                Ok(if path == external {
                    ModelCandidateState::Valid
                } else {
                    ModelCandidateState::Invalid
                })
            },
        )
        .unwrap();
        let ModelResolution::Ready(selected) = selected else {
            panic!("external model should be selected");
        };
        assert_eq!(selected.path, external);
        assert!(!selected.managed);

        assert!(matches!(
            resolve_model_candidates(PathBuf::from("/verifying/model.bin"), None, |_| {
                Ok(ModelCandidateState::Verifying)
            }),
            Ok(ModelResolution::Verifying)
        ));
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn download_resumes_with_range_and_validates_the_completed_file() {
        assert_eq!(resume_range_header(0), None);
        assert_eq!(resume_range_header(3).as_deref(), Some("bytes=3-"));
        assert_eq!(validate_resume_range("bytes 3-5/6", 3, 6), Ok(6));
        assert!(validate_resume_range("bytes 2-5/6", 3, 6).is_err());

        let part_path = test_path("range.part");
        fs::write(&part_path, b"abc").unwrap();
        let expected_file = test_path("expected.bin");
        fs::write(&expected_file, b"abcdef").unwrap();
        let expected_hash = sha256_file(&expected_file).unwrap();
        let runtime = tokio::runtime::Builder::new_current_thread()
            .enable_time()
            .build()
            .unwrap();
        let stream = Box::pin(futures_util::stream::iter([Ok(b"def".to_vec())]));
        let outcome = runtime
            .block_on(consume_download_response(
                stream,
                reqwest::StatusCode::PARTIAL_CONTENT,
                Some("bytes 3-5/6"),
                Some(3),
                3,
                &part_path,
                6,
                &expected_hash,
                &AtomicBool::new(false),
                |_, _| {},
            ))
            .unwrap();

        assert_eq!(outcome, DownloadOutcome::Complete);
        assert_eq!(fs::read(&part_path).unwrap(), b"abcdef");
        fs::remove_file(part_path).unwrap();
        fs::remove_file(expected_file).unwrap();
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn sha_mismatch_removes_the_downloaded_partial_file() {
        let part_path = test_path("bad-hash.part");
        let runtime = tokio::runtime::Builder::new_current_thread()
            .enable_time()
            .build()
            .unwrap();
        let stream = Box::pin(futures_util::stream::iter([Ok(b"abc".to_vec())]));
        let error = runtime
            .block_on(consume_download_response(
                stream,
                reqwest::StatusCode::OK,
                None,
                Some(3),
                0,
                &part_path,
                3,
                "not-a-real-hash",
                &AtomicBool::new(false),
                |_, _| {},
            ))
            .unwrap_err();

        assert!(error.contains("SHA-256"));
        assert!(!part_path.exists());
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn cancelling_download_keeps_the_partial_file_for_resume() {
        let part_path = test_path("cancelled.part");
        let cancelled = AtomicBool::new(false);
        let runtime = tokio::runtime::Builder::new_current_thread()
            .enable_time()
            .build()
            .unwrap();
        let stream = Box::pin(futures_util::stream::iter([Ok(b"abc".to_vec())]));
        let result = runtime
            .block_on(consume_download_response(
                stream,
                reqwest::StatusCode::OK,
                None,
                Some(6),
                0,
                &part_path,
                6,
                "unused-after-cancel",
                &cancelled,
                |_, _| cancelled.store(true, Ordering::Relaxed),
            ))
            .unwrap();

        assert_eq!(result, DownloadOutcome::Cancelled);
        assert!(part_path.exists());
        assert_eq!(fs::read(&part_path).unwrap(), b"abc");
        fs::remove_file(part_path).unwrap();
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn language_code_uses_only_locale_language() {
        assert_eq!(whisper_language_code("tr-TR"), "tr");
        assert_eq!(whisper_language_code("en_US"), "en");
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn whisper_cli_joins_and_trims_stdout_lines() {
        let cli = write_stub_cli(r#"printf ' first \n second\n'"#);
        let text = run_whisper_cli(
            &cli,
            Path::new("unused.wav"),
            Path::new("unused-model.bin"),
            "tr-TR",
            &AtomicBool::new(false),
        )
        .unwrap()
        .unwrap();

        assert_eq!(text, "first second");
        fs::remove_file(cli).unwrap();
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn whisper_cli_retries_a_failed_gpu_run_with_cpu_and_the_same_wav() {
        let wav = write_stub_wav(8);
        let cli = write_stub_cli(
            r#"
calls_file="${0}.calls"
same_wav_file="${0}.wav"
calls=0
if [ -f "$calls_file" ]; then calls=$(cat "$calls_file"); fi
calls=$((calls + 1))
printf '%s' "$calls" > "$calls_file"
audio_file=
want_audio=0
for arg in "$@"; do
  if [ "$want_audio" = 1 ]; then audio_file=$arg; want_audio=0
  elif [ "$arg" = "-f" ]; then want_audio=1
  fi
done
[ -n "$audio_file" ] || exit 20
if [ "$calls" -eq 1 ]; then
  case " $* " in *" -ng "*) exit 21;; esac
  printf '%s' "$audio_file" > "$same_wav_file"
  printf 'GGML_ASSERT(buffer)\n' >&2
  exit 7
fi
[ "$audio_file" = "$(cat "$same_wav_file")" ] || exit 22
case " $* " in
  *" -ng "*) printf ' recovered transcript \n';;
  *) exit 23;;
esac
"#,
        );
        let text = run_whisper_cli(
            &cli,
            &wav,
            Path::new("unused-model.bin"),
            "tr-TR",
            &AtomicBool::new(false),
        )
        .unwrap()
        .unwrap();

        assert_eq!(text, "recovered transcript");
        assert_eq!(
            fs::read_to_string(format!("{}.calls", cli.display())).unwrap(),
            "2"
        );
        fs::remove_file(wav).unwrap();
        fs::remove_file(format!("{}.calls", cli.display())).unwrap();
        fs::remove_file(format!("{}.wav", cli.display())).unwrap();
        fs::remove_file(cli).unwrap();
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn whisper_cpu_timeout_uses_four_times_recording_duration_and_thirty_second_minimum() {
        let eight_seconds = write_stub_wav(8);
        let five_seconds = write_stub_wav(5);

        assert_eq!(
            whisper_cpu_timeout(&eight_seconds).unwrap(),
            Duration::from_secs(32)
        );
        assert_eq!(
            whisper_cpu_timeout(&five_seconds).unwrap(),
            Duration::from_secs(30)
        );

        fs::remove_file(eight_seconds).unwrap();
        fs::remove_file(five_seconds).unwrap();
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn whisper_gpu_timeout_scales_with_ten_minute_recording_instead_of_using_sixty_seconds() {
        let ten_minutes = write_stub_wav(10 * 60);
        let five_seconds = write_stub_wav(5);

        assert_eq!(
            whisper_gpu_timeout(&ten_minutes).unwrap(),
            Duration::from_secs(1_230)
        );
        assert_eq!(
            whisper_gpu_timeout(&five_seconds).unwrap(),
            WHISPER_GPU_MIN_TIMEOUT
        );

        fs::remove_file(ten_minutes).unwrap();
        fs::remove_file(five_seconds).unwrap();
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn whisper_cli_rejects_nonzero_exit_and_empty_stdout() {
        let failing_cli = write_stub_cli("exit 7");
        let failed = run_whisper_cli_attempt(
            &failing_cli,
            Path::new("unused.wav"),
            Path::new("unused-model.bin"),
            "tr-TR",
            false,
            WHISPER_GPU_MIN_TIMEOUT,
            &AtomicBool::new(false),
        )
        .unwrap_err();
        assert!(failed.message.contains("exit status: 7"));
        fs::remove_file(failing_cli).unwrap();

        let empty_cli = write_stub_cli("exit 0");
        let empty = run_whisper_cli_attempt(
            &empty_cli,
            Path::new("unused.wav"),
            Path::new("unused-model.bin"),
            "tr-TR",
            false,
            WHISPER_GPU_MIN_TIMEOUT,
            &AtomicBool::new(false),
        )
        .unwrap_err();
        assert!(empty.message.contains("boş döküm"));
        fs::remove_file(empty_cli).unwrap();
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn cancelling_whisper_cli_terminates_the_child_process() {
        let cli = write_stub_cli("exec /bin/sleep 30");
        let cancelled = Arc::new(AtomicBool::new(false));
        let cancel_signal = Arc::clone(&cancelled);
        let cancel_thread = thread::spawn(move || {
            thread::sleep(Duration::from_millis(100));
            cancel_signal.store(true, Ordering::Relaxed);
        });
        let started = Instant::now();
        let result = run_whisper_cli(
            &cli,
            Path::new("unused.wav"),
            Path::new("unused-model.bin"),
            "tr-TR",
            &cancelled,
        );
        cancel_thread.join().unwrap();

        assert_eq!(result.unwrap(), None);
        assert!(started.elapsed() < Duration::from_secs(5));
        fs::remove_file(cli).unwrap();
    }

    #[cfg(target_os = "macos")]
    #[test]
    #[ignore = "Whisper CLI requires the local 1.6 GB model and sufficient unified memory"]
    fn bundled_whisper_cli_transcribes_the_local_sample() {
        let home = std::env::var_os("HOME").expect("HOME exists");
        let model = PathBuf::from(&home)
            .join(".local/share/whisper")
            .join(MODEL_FILE_NAME);
        let wav = PathBuf::from(home).join("Documents/amadeus-voice-test/mac-cumle-5.wav");
        let whisper_cli =
            PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../../voice-helper/build/whisper-cli");
        let text = WhisperManager::default()
            .transcribe_wav(
                &whisper_cli,
                &wav,
                &model,
                "tr-TR",
                Arc::new(AtomicBool::new(false)),
                WhisperChildProcesses::default(),
            )
            .expect("Whisper transcribes the local test recording")
            .expect("test recording was not cancelled");
        println!("Whisper örnek dökümü: {text}");
        assert!(text.to_lowercase().contains("migration"));
        assert!(text.to_lowercase().contains("health check"));
    }

    #[cfg(target_os = "macos")]
    static NEXT_TEST_FILE: AtomicU64 = AtomicU64::new(1);

    #[cfg(target_os = "macos")]
    fn test_path(label: &str) -> PathBuf {
        let id = NEXT_TEST_FILE.fetch_add(1, Ordering::Relaxed);
        std::env::temp_dir().join(format!("amadeus-whisper-{id}-{label}"))
    }

    #[cfg(target_os = "macos")]
    fn write_stub_cli(script: &str) -> PathBuf {
        let path = test_path("whisper-cli.sh");
        fs::write(&path, format!("#!/bin/sh\n{script}\n")).unwrap();
        let mut permissions = fs::metadata(&path).unwrap().permissions();
        permissions.set_mode(0o755);
        fs::set_permissions(&path, permissions).unwrap();
        path
    }

    #[cfg(target_os = "macos")]
    fn write_stub_wav(duration_seconds: u32) -> PathBuf {
        const SAMPLE_RATE: u32 = 16_000;
        const CHANNELS: u32 = 1;
        const SAMPLE_BYTES: u32 = 2;
        const WAV_HEADER_SIZE: u32 = 44;
        let byte_rate = SAMPLE_RATE * CHANNELS * SAMPLE_BYTES;
        let data_size = duration_seconds * byte_rate;
        let mut wav = Vec::with_capacity((WAV_HEADER_SIZE + data_size) as usize);
        wav.extend_from_slice(b"RIFF");
        wav.extend_from_slice(&(36 + data_size).to_le_bytes());
        wav.extend_from_slice(b"WAVEfmt ");
        wav.extend_from_slice(&16_u32.to_le_bytes());
        wav.extend_from_slice(&1_u16.to_le_bytes());
        wav.extend_from_slice(&(CHANNELS as u16).to_le_bytes());
        wav.extend_from_slice(&SAMPLE_RATE.to_le_bytes());
        wav.extend_from_slice(&byte_rate.to_le_bytes());
        wav.extend_from_slice(&(CHANNELS as u16 * SAMPLE_BYTES as u16).to_le_bytes());
        wav.extend_from_slice(&(SAMPLE_BYTES as u16 * 8).to_le_bytes());
        wav.extend_from_slice(b"data");
        wav.extend_from_slice(&data_size.to_le_bytes());
        wav.resize((WAV_HEADER_SIZE + data_size) as usize, 0);
        let path = test_path("recording.wav");
        fs::write(&path, wav).unwrap();
        path
    }
}
