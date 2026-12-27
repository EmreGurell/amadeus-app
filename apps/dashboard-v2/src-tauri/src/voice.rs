#[cfg(target_os = "macos")]
use crate::whisper::{terminate_whisper_processes, WhisperChildProcesses};
use crate::whisper::{WhisperManager, WhisperSessionLease};
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};
use std::{
    fs,
    path::Path,
    time::{Duration, SystemTime},
};
use tauri::{AppHandle, Emitter, Manager, State, Webview};

#[cfg(target_os = "macos")]
use std::{
    collections::{HashMap, VecDeque},
    io::{BufRead, BufReader, Write},
    path::PathBuf,
    process::{Child, ChildStdin, Command, ExitStatus, Stdio},
    sync::{
        atomic::{AtomicBool, AtomicU64, Ordering},
        Arc, Condvar, Mutex, OnceLock,
    },
    thread,
    thread::JoinHandle,
    time::Instant,
};

const DICTATION_EVENT: &str = "voice-dictation";
#[cfg(target_os = "macos")]
const SPEECH_EVENT: &str = "voice-speech-ended";
const LIVE_VOICE_EVENT: &str = "voice-live";
const LIVE_PREVIEW_REJECTED_MESSAGE: &str = "Canlı sesli sohbet sürerken önizleme çalınamaz.";
const RECORDING_DIRECTORY_NAME: &str = "whisper-recordings";
const RECORDING_RETENTION: Duration = Duration::from_secs(60 * 60);
#[cfg(target_os = "macos")]
const MAX_SPEECH_CHARACTERS: usize = 2000;
#[cfg(target_os = "macos")]
const LIVE_TRANSCRIPTION_STOP_TIMEOUT: Duration = Duration::from_secs(10);
#[cfg(target_os = "macos")]
const LIVE_WHISPER_QUEUE_CAPACITY: usize = 3;
#[cfg(any(target_os = "macos", test))]
const MINIMUM_MACOS_DICTATION_MAJOR: u32 = 26;

#[cfg(target_os = "macos")]
static VOICE_DICTATION_SUPPORTED: OnceLock<bool> = OnceLock::new();

#[tauri::command]
pub fn voice_dictation_supported() -> bool {
    #[cfg(target_os = "macos")]
    {
        *VOICE_DICTATION_SUPPORTED.get_or_init(|| {
            installed_macos_product_version()
                .is_some_and(|version| macos_version_supports_dictation(&version))
        })
    }

    #[cfg(not(target_os = "macos"))]
    {
        false
    }
}

#[cfg(any(target_os = "macos", test))]
fn macos_version_supports_dictation(product_version: &str) -> bool {
    let mut components = product_version.trim().split('.');
    let Some(major) = components.next() else {
        return false;
    };
    if major.is_empty()
        || !major.bytes().all(|byte| byte.is_ascii_digit())
        || !components.all(|component| {
            !component.is_empty() && component.bytes().all(|byte| byte.is_ascii_digit())
        })
    {
        return false;
    }

    major
        .parse::<u32>()
        .is_ok_and(|major| major >= MINIMUM_MACOS_DICTATION_MAJOR)
}

#[cfg(target_os = "macos")]
fn installed_macos_product_version() -> Option<String> {
    let output = Command::new("/usr/sbin/sysctl")
        .args(["-n", "kern.osproductversion"])
        .output()
        .ok()?;
    if !output.status.success() {
        return None;
    }
    String::from_utf8(output.stdout).ok()
}

#[cfg(target_os = "macos")]
const STOP_TIMEOUT: Duration = Duration::from_secs(5);

#[cfg(target_os = "macos")]
const POST_KILL_STDOUT_DRAIN_TIMEOUT: Duration = Duration::from_secs(1);

#[cfg(target_os = "macos")]
const CLOSED_SESSION_CACHE_LIMIT: usize = 8;

#[cfg(target_os = "macos")]
const RECORDING_RMS_WINDOW: Duration = Duration::from_millis(30);

#[cfg(target_os = "macos")]
// Whisper can hallucinate on silence; this floor rejects silence and room noise while keeping quiet speech.
const SILENCE_THRESHOLD_DBFS: f64 = -50.0;

#[cfg(target_os = "macos")]
static NEXT_SESSION_ID: AtomicU64 = AtomicU64::new(1);
#[cfg(target_os = "macos")]
static NEXT_SPEECH_ID: AtomicU64 = AtomicU64::new(1);

#[derive(Clone, Debug, Deserialize, Serialize, PartialEq, Eq)]
pub struct InstalledVoice {
    pub id: String,
    pub name: String,
    pub language: String,
}

#[derive(Clone, Debug, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct SpeechSegment {
    pub text: String,
    pub voice_id: String,
    pub language: String,
}

#[derive(Clone, Default)]
pub struct VoiceSpeechState {
    #[cfg(target_os = "macos")]
    active: Arc<Mutex<Option<SpeechSession>>>,
}

#[derive(Clone, Default)]
pub struct LiveVoiceState {
    #[cfg(target_os = "macos")]
    active: Arc<Mutex<Option<Arc<LiveVoiceSession>>>>,
}

#[derive(Clone, Copy, Debug, Default, Serialize, PartialEq, Eq)]
pub struct LiveVoiceStopResult {
    pub dropped_utterances: usize,
}

#[cfg(target_os = "macos")]
struct LiveVoiceSession {
    app: AppHandle,
    id: String,
    window_label: String,
    locale: String,
    engine: DictationEngine,
    model_path: Option<PathBuf>,
    recording_directory: PathBuf,
    child: Mutex<Option<Child>>,
    stdin: Mutex<Option<ChildStdin>>,
    cancelled: Arc<AtomicBool>,
    stop_requested: AtomicBool,
    stop_transcription_timed_out: AtomicBool,
    worker_finished: Arc<(Mutex<bool>, Condvar)>,
    helper_reported_error: AtomicBool,
    expected_exit: AtomicBool,
    whisper_children: WhisperChildProcesses,
    reader: Mutex<Option<JoinHandle<()>>>,
    worker: Mutex<Option<JoinHandle<usize>>>,
    _whisper_session: Option<WhisperSessionLease>,
}

#[cfg(target_os = "macos")]
#[derive(Default)]
struct LiveWhisperQueue {
    state: Mutex<LiveWhisperQueueState>,
    available: Condvar,
}

#[cfg(target_os = "macos")]
#[derive(Default)]
struct LiveWhisperQueueState {
    pending: VecDeque<PathBuf>,
    dropped: usize,
    closed: bool,
}

#[cfg(target_os = "macos")]
impl LiveWhisperQueue {
    fn enqueue(&self, wav_path: PathBuf) -> Result<Option<PathBuf>, String> {
        let mut state = self
            .state
            .lock()
            .map_err(|_| "Canlı Whisper kuyruğu kilidi kullanılamıyor".to_owned())?;
        if state.closed {
            return Err("Canlı Whisper kuyruğu kapanmış".to_owned());
        }
        let dropped = if state.pending.len() == LIVE_WHISPER_QUEUE_CAPACITY {
            state.pending.pop_front()
        } else {
            None
        };
        if dropped.is_some() {
            state.dropped += 1;
        }
        state.pending.push_back(wav_path);
        self.available.notify_one();
        Ok(dropped)
    }

    fn receive(&self) -> Option<PathBuf> {
        let mut state = self
            .state
            .lock()
            .expect("live Whisper queue lock is not poisoned");
        loop {
            if let Some(wav_path) = state.pending.pop_front() {
                return Some(wav_path);
            }
            if state.closed {
                return None;
            }
            state = self
                .available
                .wait(state)
                .expect("live Whisper queue lock is not poisoned");
        }
    }

    fn close(&self) {
        let mut state = self
            .state
            .lock()
            .expect("live Whisper queue lock is not poisoned");
        state.closed = true;
        self.available.notify_all();
    }

    fn dropped_count(&self) -> usize {
        self.state
            .lock()
            .expect("live Whisper queue lock is not poisoned")
            .dropped
    }

    #[cfg(test)]
    fn waiting_count(&self) -> usize {
        self.state
            .lock()
            .expect("live Whisper queue lock is not poisoned")
            .pending
            .len()
    }
}

#[cfg(target_os = "macos")]
struct SpeechSession {
    id: String,
    window_label: String,
    child: Arc<Mutex<Child>>,
}

#[tauri::command]
pub fn voice_list_voices(app: AppHandle) -> Result<Vec<InstalledVoice>, String> {
    #[cfg(target_os = "macos")]
    {
        if !voice_dictation_supported() {
            return Ok(Vec::new());
        }
        let helper = voice_helper_path(&app)?;
        return list_voices_from_helper(&helper);
    }

    #[cfg(not(target_os = "macos"))]
    {
        let _ = app;
        Ok(Vec::new())
    }
}

#[cfg(target_os = "macos")]
fn list_voices_from_helper(helper: &Path) -> Result<Vec<InstalledVoice>, String> {
    let output = Command::new(helper)
        .arg("voices")
        .output()
        .map_err(|error| format!("Ses listesi alınamadı: {error}"))?;
    if !output.status.success() {
        return Err("Ses listesi alınamadı.".to_owned());
    }
    parse_installed_voices(&output.stdout)
}

#[tauri::command]
pub fn voice_speak(
    app: AppHandle,
    window: Webview,
    state: State<'_, VoiceSpeechState>,
    live: State<'_, LiveVoiceState>,
    model: State<'_, WhisperManager>,
    voice_id: String,
    rate: f64,
    text: String,
    segments: Option<Vec<SpeechSegment>>,
) -> Result<String, String> {
    #[cfg(target_os = "macos")]
    {
        if !voice_dictation_supported() {
            return Err("Bu cihazda sesli önizleme yok".to_owned());
        }
        let _session_start = model.inner().lock_session_start()?;
        ensure_voice_preview_allowed(live.inner().is_active()?)?;
        let segments = speech_segments_for_preview(&text, &voice_id, segments);
        if segments.is_empty() {
            return Err("Önizlenecek metin yok.".to_owned());
        }
        return state.inner().start(
            app,
            window.label().to_owned(),
            voice_id,
            clamp_speech_rate(rate),
            segments,
        );
    }

    #[cfg(not(target_os = "macos"))]
    {
        let _ = (
            app, window, state, live, model, voice_id, rate, text, segments,
        );
        Err("Bu cihazda sesli önizleme yok".to_owned())
    }
}

#[tauri::command]
pub fn voice_stop_speech(
    window: Webview,
    state: State<'_, VoiceSpeechState>,
) -> Result<(), String> {
    #[cfg(target_os = "macos")]
    {
        return state.inner().stop_for_window(window.label());
    }

    #[cfg(not(target_os = "macos"))]
    {
        let _ = (window, state);
        Ok(())
    }
}

#[tauri::command]
pub async fn voice_live_start(
    app: AppHandle,
    window: Webview,
    dictation: State<'_, DictationState>,
    live: State<'_, LiveVoiceState>,
    speech: State<'_, VoiceSpeechState>,
    model: State<'_, WhisperManager>,
    locale: String,
    engine: String,
) -> Result<String, String> {
    #[cfg(target_os = "macos")]
    {
        if !voice_dictation_supported() {
            return Err("Canlı ses bu cihazda kullanılamıyor".to_owned());
        }
        let label = window.label().to_owned();
        let dictation = dictation.inner().clone();
        let live = live.inner().clone();
        let speech = speech.inner().clone();
        let model = model.inner().clone();
        return tauri::async_runtime::spawn_blocking(move || {
            start_live_voice(app, label, dictation, live, speech, model, locale, engine)
        })
        .await
        .map_err(|error| format!("Canlı ses başlatma işi başarısız: {error}"))?;
    }

    #[cfg(not(target_os = "macos"))]
    {
        let _ = (app, window, dictation, live, speech, model, locale, engine);
        Err("Canlı ses bu cihazda kullanılamıyor".to_owned())
    }
}

#[tauri::command]
pub fn voice_live_active(live: State<'_, LiveVoiceState>) -> Result<bool, String> {
    #[cfg(target_os = "macos")]
    {
        return live.inner().is_active();
    }

    #[cfg(not(target_os = "macos"))]
    {
        live.inner().is_active()
    }
}

#[tauri::command]
pub async fn voice_live_stop(
    live: State<'_, LiveVoiceState>,
    model: State<'_, WhisperManager>,
    session_id: String,
) -> Result<LiveVoiceStopResult, String> {
    #[cfg(target_os = "macos")]
    {
        let live = live.inner().clone();
        let model = model.inner().clone();
        return tauri::async_runtime::spawn_blocking(move || {
            let _session_start = model.lock_session_start()?;
            live.stop(&session_id, &model)
        })
        .await
        .map_err(|error| format!("Canlı ses durdurma işi başarısız: {error}"))?;
    }

    #[cfg(not(target_os = "macos"))]
    {
        let _ = (live, model, session_id);
        Ok(LiveVoiceStopResult::default())
    }
}

#[tauri::command]
pub fn voice_live_speak(
    live: State<'_, LiveVoiceState>,
    session_id: String,
    segments: Vec<SpeechSegment>,
    rate: f64,
) -> Result<(), String> {
    #[cfg(target_os = "macos")]
    {
        let payload = serde_json::json!({ "cmd": "speak", "segments": segments, "rate": clamp_speech_rate(rate) });
        return live.send_for_session(&session_id, &payload);
    }

    #[cfg(not(target_os = "macos"))]
    {
        let _ = (live, session_id, segments, rate);
        Err("Canlı ses bu cihazda kullanılamıyor".to_owned())
    }
}

#[tauri::command]
pub fn voice_live_stop_speech(
    live: State<'_, LiveVoiceState>,
    session_id: String,
) -> Result<(), String> {
    #[cfg(target_os = "macos")]
    {
        return live.send_for_session(&session_id, &serde_json::json!({ "cmd": "stop_speech" }));
    }

    #[cfg(not(target_os = "macos"))]
    {
        let _ = (live, session_id);
        Ok(())
    }
}

#[tauri::command]
pub fn voice_live_mute(
    live: State<'_, LiveVoiceState>,
    session_id: String,
    on: bool,
) -> Result<(), String> {
    #[cfg(target_os = "macos")]
    {
        return live.send_for_session(
            &session_id,
            &serde_json::json!({ "cmd": "mute_mic", "on": on }),
        );
    }

    #[cfg(not(target_os = "macos"))]
    {
        let _ = (live, session_id, on);
        Ok(())
    }
}

#[cfg(any(target_os = "macos", test))]
fn parse_installed_voices(output: &[u8]) -> Result<Vec<InstalledVoice>, String> {
    let voices: Vec<InstalledVoice> = serde_json::from_slice(output)
        .map_err(|error| format!("Ses listesi okunamadı: {error}"))?;
    if voices.iter().any(|voice| {
        voice.id.trim().is_empty()
            || voice.name.trim().is_empty()
            || voice.language.trim().is_empty()
    }) {
        return Err("Ses listesinde eksik bilgi var.".to_owned());
    }
    Ok(voices)
}

#[cfg(target_os = "macos")]
fn speech_segments_for_preview(
    text: &str,
    voice_id: &str,
    segments: Option<Vec<SpeechSegment>>,
) -> Vec<SpeechSegment> {
    let provided = segments
        .filter(|segments| !segments.is_empty())
        .unwrap_or_else(|| {
            vec![SpeechSegment {
                text: text.to_owned(),
                voice_id: voice_id.to_owned(),
                language: String::new(),
            }]
        });
    limit_speech_segments(provided)
}

#[cfg(target_os = "macos")]
fn limit_speech_segments(segments: Vec<SpeechSegment>) -> Vec<SpeechSegment> {
    let mut remaining = MAX_SPEECH_CHARACTERS;
    segments
        .into_iter()
        .filter_map(|mut segment| {
            if remaining == 0 {
                return None;
            }
            segment.text = segment.text.chars().take(remaining).collect();
            remaining -= segment.text.chars().count();
            (!segment.text.trim().is_empty()).then_some(segment)
        })
        .collect()
}

#[cfg(target_os = "macos")]
fn clamp_speech_rate(rate: f64) -> f64 {
    if !rate.is_finite() {
        return 0.5;
    }
    rate.clamp(0.35, 0.6)
}

#[cfg(target_os = "macos")]
impl VoiceSpeechState {
    fn start(
        &self,
        app: AppHandle,
        window_label: String,
        voice_id: String,
        rate: f64,
        segments: Vec<SpeechSegment>,
    ) -> Result<String, String> {
        let mut active = self
            .active
            .lock()
            .map_err(|_| "Ses önizleme kilidi kullanılamıyor".to_owned())?;
        stop_active_speech(&mut active)?;
        let helper = voice_helper_path(&app)?;
        let child = spawn_speech_helper(&helper, &voice_id, rate, &segments)?;
        let speech_id = next_speech_id();
        let child = Arc::new(Mutex::new(child));
        *active = Some(SpeechSession {
            id: speech_id.clone(),
            window_label: window_label.clone(),
            child: Arc::clone(&child),
        });
        drop(active);
        self.watch_speech(app, window_label, speech_id.clone(), child);
        Ok(speech_id)
    }

    fn watch_speech(
        &self,
        app: AppHandle,
        window_label: String,
        speech_id: String,
        child: Arc<Mutex<Child>>,
    ) {
        let state = self.clone();
        thread::spawn(move || monitor_speech(state, app, window_label, speech_id, child));
    }

    fn stop_for_window(&self, closing_label: &str) -> Result<(), String> {
        let mut active = self
            .active
            .lock()
            .map_err(|_| "Ses önizleme kilidi kullanılamıyor".to_owned())?;
        if active
            .as_ref()
            .is_some_and(|session| session.window_label == closing_label)
        {
            stop_active_speech(&mut active)?;
        }
        Ok(())
    }

    fn stop_all(&self) -> Result<(), String> {
        let mut active = self
            .active
            .lock()
            .map_err(|_| "Ses önizleme kilidi kullanılamıyor".to_owned())?;
        stop_active_speech(&mut active)
    }

    pub fn shutdown_for_window(&self, closing_label: &str) {
        if let Err(error) = self.stop_for_window(closing_label) {
            eprintln!("Pencere ses önizlemesi kapatılamadı: {error}");
        }
    }

    pub fn shutdown(&self) {
        if let Err(error) = self.stop_all() {
            eprintln!("Ses önizleme süreci kapatılamadı: {error}");
        }
    }
}

#[cfg(not(target_os = "macos"))]
impl VoiceSpeechState {
    pub fn shutdown_for_window(&self, _closing_label: &str) {}
    pub fn shutdown(&self) {}
}

#[cfg(target_os = "macos")]
fn start_live_voice(
    app: AppHandle,
    window_label: String,
    dictation: DictationState,
    live: LiveVoiceState,
    speech: VoiceSpeechState,
    model: WhisperManager,
    locale: String,
    preference: String,
) -> Result<String, String> {
    with_exclusive_voice_session(
        &model,
        || stop_live_start_conflicts(|| dictation.cancel_current(), &speech),
        || {
            if preference != "apple" && preference != "whisper" {
                return Err("Bilinmeyen canlı ses motoru".to_owned());
            }
            let model_path = live_model_path(&app, &model, &preference)?;
            let (engine, fallback) = select_engine(&preference, model_path.is_some());
            let whisper_session = (engine == DictationEngine::Whisper)
                .then(|| model.reserve_whisper_session(Some(app.clone())));
            live.start(
                app,
                window_label,
                locale,
                engine,
                model_path,
                fallback,
                model.clone(),
                whisper_session,
            )
        },
    )
}

#[cfg(target_os = "macos")]
fn stop_live_start_conflicts(
    cancel_dictation: impl FnOnce() -> Result<(), String>,
    speech: &VoiceSpeechState,
) -> Result<(), String> {
    cancel_dictation()?;
    speech.stop_all()
}

fn ensure_voice_preview_allowed(live_voice_active: bool) -> Result<(), String> {
    if live_voice_active {
        Err(LIVE_PREVIEW_REJECTED_MESSAGE.to_owned())
    } else {
        Ok(())
    }
}

#[cfg(target_os = "macos")]
fn with_exclusive_voice_session<T>(
    model: &WhisperManager,
    stop_other_mode: impl FnOnce() -> Result<(), String>,
    start_mode: impl FnOnce() -> Result<T, String>,
) -> Result<T, String> {
    let _session_start = model.lock_session_start()?;
    stop_other_mode()?;
    start_mode()
}

#[cfg(target_os = "macos")]
fn live_model_path(
    app: &AppHandle,
    model: &WhisperManager,
    preference: &str,
) -> Result<Option<PathBuf>, String> {
    if preference != "whisper" || crate::whisper::whisper_cli_path(app).is_err() {
        return Ok(None);
    }
    match model.resolve_model(app)? {
        crate::whisper::ModelResolution::Ready(location) => Ok(Some(location.path)),
        crate::whisper::ModelResolution::Missing | crate::whisper::ModelResolution::Verifying => {
            Ok(None)
        }
    }
}

#[cfg(target_os = "macos")]
impl LiveVoiceState {
    fn is_active(&self) -> Result<bool, String> {
        self.active
            .lock()
            .map(|active| active.is_some())
            .map_err(|_| "Canlı ses oturumu kilidi kullanılamıyor".to_owned())
    }

    fn start(
        &self,
        app: AppHandle,
        window_label: String,
        locale: String,
        engine: DictationEngine,
        model_path: Option<PathBuf>,
        fallback: bool,
        model: WhisperManager,
        whisper_session: Option<WhisperSessionLease>,
    ) -> Result<String, String> {
        self.stop_current(&model)?;
        let helper = voice_helper_path(&app)?;
        let id = next_session_id();
        let directory = live_recording_directory(&app, &id)?;
        let engine_name = engine.as_str();
        let directory_arg = directory.to_string_lossy().into_owned();
        let mut child = Command::new(helper)
            .args(["live", locale.as_str(), engine_name, directory_arg.as_str()])
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .spawn()
            .map_err(|error| format!("Canlı ses yardımcısı başlatılamadı: {error}"))?;
        let stdout = child
            .stdout
            .take()
            .ok_or_else(|| "Canlı ses çıktısı açılamadı".to_owned())?;
        let stdin = child
            .stdin
            .take()
            .ok_or_else(|| "Canlı ses komut girişi açılamadı".to_owned())?;
        let session = Arc::new(LiveVoiceSession {
            app: app.clone(),
            id: id.clone(),
            window_label: window_label.clone(),
            locale,
            engine,
            model_path,
            recording_directory: directory,
            child: Mutex::new(Some(child)),
            stdin: Mutex::new(Some(stdin)),
            cancelled: Arc::new(AtomicBool::new(false)),
            stop_requested: AtomicBool::new(false),
            stop_transcription_timed_out: AtomicBool::new(false),
            worker_finished: Arc::new((Mutex::new(true), Condvar::new())),
            helper_reported_error: AtomicBool::new(false),
            expected_exit: AtomicBool::new(false),
            whisper_children: WhisperChildProcesses::default(),
            reader: Mutex::new(None),
            worker: Mutex::new(None),
            _whisper_session: whisper_session,
        });
        self.set_active(Arc::clone(&session))?;
        emit_live_event(&session, &serde_json::json!({ "state": "starting" }));
        let utterances = self.start_transcriber(&app, &session, &model)?;
        self.start_event_reader(app, Arc::clone(&session), stdout, utterances)?;
        if fallback {
            emit_live_event(&session, &serde_json::json!({ "fallback": true }));
        }
        Ok(id)
    }

    fn set_active(&self, session: Arc<LiveVoiceSession>) -> Result<(), String> {
        *self
            .active
            .lock()
            .map_err(|_| "Canlı ses oturumu kilidi kullanılamıyor".to_owned())? = Some(session);
        Ok(())
    }

    fn start_transcriber(
        &self,
        app: &AppHandle,
        session: &Arc<LiveVoiceSession>,
        model: &WhisperManager,
    ) -> Result<Option<Arc<LiveWhisperQueue>>, String> {
        if session.engine != DictationEngine::Whisper {
            return Ok(None);
        }
        let utterances = Arc::new(LiveWhisperQueue::default());
        let app = app.clone();
        let worker_session = Arc::clone(session);
        let model = model.clone();
        let worker_utterances = Arc::clone(&utterances);
        let worker_finished = Arc::clone(&session.worker_finished);
        *worker_finished
            .0
            .lock()
            .map_err(|_| "Canlı döküm işi durumu kullanılamıyor".to_owned())? = false;
        let worker = thread::spawn(move || {
            let dropped_utterances =
                transcribe_live_utterances(app, worker_session, model, worker_utterances);
            mark_live_worker_finished(&worker_finished);
            dropped_utterances
        });
        *session
            .worker
            .lock()
            .map_err(|_| "Canlı döküm işi kilidi kullanılamıyor".to_owned())? = Some(worker);
        Ok(Some(utterances))
    }

    fn start_event_reader(
        &self,
        app: AppHandle,
        session: Arc<LiveVoiceSession>,
        stdout: std::process::ChildStdout,
        utterances: Option<Arc<LiveWhisperQueue>>,
    ) -> Result<(), String> {
        let active = Arc::clone(&self.active);
        let reader_session = Arc::clone(&session);
        let reader = thread::spawn(move || {
            read_live_events(app, reader_session, stdout, active, utterances)
        });
        *session
            .reader
            .lock()
            .map_err(|_| "Canlı ses okuyucu kilidi kullanılamıyor".to_owned())? = Some(reader);
        Ok(())
    }

    fn send_for_session(&self, session_id: &str, payload: &Value) -> Result<(), String> {
        let active = self
            .active
            .lock()
            .map_err(|_| "Canlı ses oturumu kilidi kullanılamıyor".to_owned())?;
        let session = active
            .as_ref()
            .filter(|session| session.id == session_id)
            .ok_or_else(|| "Canlı ses oturumu artık etkin değil".to_owned())?;
        write_live_command(session, payload)
    }

    fn stop(
        &self,
        session_id: &str,
        _model: &WhisperManager,
    ) -> Result<LiveVoiceStopResult, String> {
        let session = {
            let mut active = self
                .active
                .lock()
                .map_err(|_| "Canlı ses oturumu kilidi kullanılamıyor".to_owned())?;
            take_matching_session(&mut active, session_id, |session| session.id.as_str())
        };
        if let Some(session) = session {
            stop_live_session(session)
        } else {
            Ok(LiveVoiceStopResult::default())
        }
    }

    fn stop_current(&self, _model: &WhisperManager) -> Result<(), String> {
        let session = self
            .active
            .lock()
            .map_err(|_| "Canlı ses oturumu kilidi kullanılamıyor".to_owned())?
            .take();
        if let Some(session) = session {
            stop_live_session(session)?;
        }
        Ok(())
    }

    fn stop_for_window(&self, closing_label: &str, model: &WhisperManager) -> Result<(), String> {
        let session = {
            let mut active = self
                .active
                .lock()
                .map_err(|_| "Canlı ses oturumu kilidi kullanılamıyor".to_owned())?;
            take_matching_window_session(&mut active, closing_label, |session| {
                session.window_label.as_str()
            })
        };
        if let Some(session) = session {
            stop_live_session(session)?;
        }
        let _ = model;
        Ok(())
    }

    pub fn shutdown_for_window(&self, closing_label: &str, model: &WhisperManager) {
        if let Err(error) = self.stop_for_window(closing_label, model) {
            eprintln!("Pencere canlı ses oturumu kapatılamadı: {error}");
        }
    }

    pub fn shutdown(&self, model: &WhisperManager) {
        if let Err(error) = self.stop_current(model) {
            eprintln!("Canlı ses oturumu kapatılamadı: {error}");
        }
    }
}

#[cfg(not(target_os = "macos"))]
impl LiveVoiceState {
    fn is_active(&self) -> Result<bool, String> {
        Ok(false)
    }

    fn send_for_session(&self, _session_id: &str, _payload: &Value) -> Result<(), String> {
        Ok(())
    }
    pub fn shutdown_for_window(&self, _closing_label: &str, _model: &WhisperManager) {}
    pub fn shutdown(&self, _model: &WhisperManager) {}
}

#[cfg(target_os = "macos")]
fn live_recording_directory(app: &AppHandle, session_id: &str) -> Result<PathBuf, String> {
    let directory = app
        .path()
        .app_cache_dir()
        .map_err(|error| format!("Canlı ses kayıt dizini bulunamadı: {error}"))?
        .join(RECORDING_DIRECTORY_NAME)
        .join(format!("live-{session_id}"));
    fs::create_dir_all(&directory)
        .map_err(|error| format!("Canlı ses kayıt dizini oluşturulamadı: {error}"))?;
    Ok(directory)
}

#[cfg(target_os = "macos")]
fn stop_live_session(session: Arc<LiveVoiceSession>) -> Result<LiveVoiceStopResult, String> {
    let transcription_deadline = Instant::now() + LIVE_TRANSCRIPTION_STOP_TIMEOUT;
    session.stop_requested.store(true, Ordering::Release);
    session.expected_exit.store(true, Ordering::Release);
    let stop_error = request_live_stop(&session).err();
    let reap_error = reap_live_child(&session).err();
    let reader_error = join_live_reader(&session).err();
    let mut transcription_timed_out = false;
    let mut worker_error = match wait_for_live_worker_until(&session, transcription_deadline) {
        Ok(true) => None,
        Ok(false) => {
            transcription_timed_out = true;
            session
                .stop_transcription_timed_out
                .store(true, Ordering::Release);
            terminate_whisper_processes(&[session.whisper_children.clone()]).err()
        }
        Err(error) => {
            transcription_timed_out = true;
            session
                .stop_transcription_timed_out
                .store(true, Ordering::Release);
            terminate_whisper_processes(&[session.whisper_children.clone()])
                .err()
                .or(Some(error))
        }
    };
    let queued_dropped = match join_live_worker(&session) {
        Ok(dropped) => dropped,
        Err(error) => {
            worker_error.get_or_insert(error);
            0
        }
    };
    remove_live_recording_directory(&session.recording_directory);
    let dropped_utterances = live_dropped_utterance_count(transcription_timed_out, queued_dropped);
    emit_live_event(&session, &serde_json::json!({ "state": "ended" }));
    match stop_error.or(reap_error).or(reader_error).or(worker_error) {
        Some(error) => Err(error),
        None => Ok(LiveVoiceStopResult { dropped_utterances }),
    }
}

fn live_dropped_utterance_count(transcription_timed_out: bool, queued_dropped: usize) -> usize {
    queued_dropped + usize::from(transcription_timed_out)
}

#[cfg(target_os = "macos")]
fn request_live_stop(session: &LiveVoiceSession) -> Result<(), String> {
    let mut stdin = session
        .stdin
        .lock()
        .map_err(|_| "Canlı ses komut girişi kilidi kullanılamıyor".to_owned())?;
    let Some(mut stdin) = stdin.take() else {
        return Ok(());
    };
    let payload = serde_json::to_vec(&serde_json::json!({ "cmd": "stop" }))
        .map_err(|error| format!("Canlı ses durdurma komutu kodlanamadı: {error}"))?;
    stdin
        .write_all(&payload)
        .and_then(|_| stdin.write_all(b"\n"))
        .and_then(|_| stdin.flush())
        .map_err(|error| format!("Canlı ses durdurma komutu gönderilemedi: {error}"))
}

#[cfg(target_os = "macos")]
fn write_live_command(session: &LiveVoiceSession, payload: &Value) -> Result<(), String> {
    let data = serde_json::to_vec(payload)
        .map_err(|error| format!("Canlı ses komutu kodlanamadı: {error}"))?;
    let mut stdin = session
        .stdin
        .lock()
        .map_err(|_| "Canlı ses komut girişi kilidi kullanılamıyor".to_owned())?;
    let stdin = stdin
        .as_mut()
        .ok_or_else(|| "Canlı ses oturumu kapanıyor".to_owned())?;
    stdin
        .write_all(&data)
        .and_then(|_| stdin.write_all(b"\n"))
        .and_then(|_| stdin.flush())
        .map_err(|error| format!("Canlı ses komutu gönderilemedi: {error}"))
}

#[cfg(target_os = "macos")]
fn reap_live_child(session: &LiveVoiceSession) -> Result<(), String> {
    let mut child_slot = session
        .child
        .lock()
        .map_err(|_| "Canlı ses süreci kilidi kullanılamıyor".to_owned())?;
    let Some(mut child) = child_slot.take() else {
        return Ok(());
    };
    let deadline = Instant::now() + STOP_TIMEOUT;
    loop {
        if child
            .try_wait()
            .map_err(|error| format!("Canlı ses süreci okunamadı: {error}"))?
            .is_some()
        {
            return Ok(());
        }
        if Instant::now() >= deadline {
            child
                .kill()
                .map_err(|error| format!("Canlı ses süreci durdurulamadı: {error}"))?;
            child
                .wait()
                .map_err(|error| format!("Canlı ses süreci tamamlanamadı: {error}"))?;
            return Ok(());
        }
        thread::sleep(Duration::from_millis(25));
    }
}

#[cfg(target_os = "macos")]
fn join_live_reader(session: &LiveVoiceSession) -> Result<(), String> {
    let reader = session
        .reader
        .lock()
        .map_err(|_| "Canlı ses okuyucusu kilidi kullanılamıyor".to_owned())?
        .take();
    if let Some(reader) = reader {
        reader
            .join()
            .map_err(|_| "Canlı ses olay okuyucusu kapatılamadı".to_owned())?;
    }
    Ok(())
}

#[cfg(target_os = "macos")]
fn join_live_worker(session: &LiveVoiceSession) -> Result<usize, String> {
    let worker = session
        .worker
        .lock()
        .map_err(|_| "Canlı döküm işi kilidi kullanılamıyor".to_owned())?
        .take();
    if let Some(worker) = worker {
        worker
            .join()
            .map_err(|_| "Canlı Whisper işi kapatılamadı".to_owned())
    } else {
        Ok(0)
    }
}

#[cfg(target_os = "macos")]
fn wait_for_live_worker_until(
    session: &LiveVoiceSession,
    deadline: Instant,
) -> Result<bool, String> {
    let (finished, changed) = &*session.worker_finished;
    let mut finished = finished
        .lock()
        .map_err(|_| "Canlı döküm işi durumu kullanılamıyor".to_owned())?;
    while !*finished {
        let remaining = deadline.saturating_duration_since(Instant::now());
        if remaining.is_zero() {
            return Ok(false);
        }
        let (updated, timeout) = changed
            .wait_timeout(finished, remaining)
            .map_err(|_| "Canlı döküm işi durumu kullanılamıyor".to_owned())?;
        finished = updated;
        if timeout.timed_out() && !*finished {
            return Ok(false);
        }
    }
    Ok(true)
}

#[cfg(target_os = "macos")]
fn mark_live_worker_finished(worker_finished: &Arc<(Mutex<bool>, Condvar)>) {
    let (finished, changed) = &**worker_finished;
    match finished.lock() {
        Ok(mut finished) => {
            *finished = true;
            changed.notify_all();
        }
        Err(error) => eprintln!("Canlı döküm işi kapanışı kaydedilemedi: {error}"),
    }
}

#[cfg(target_os = "macos")]
fn remove_live_recording_directory(directory: &Path) {
    if let Err(error) = fs::remove_dir_all(directory) {
        if error.kind() != std::io::ErrorKind::NotFound {
            eprintln!("Canlı Whisper kayıtları silinemedi: {error}");
        }
    }
}

#[cfg(target_os = "macos")]
fn read_live_events(
    app: AppHandle,
    session: Arc<LiveVoiceSession>,
    stdout: std::process::ChildStdout,
    active: Arc<Mutex<Option<Arc<LiveVoiceSession>>>>,
    utterances: Option<Arc<LiveWhisperQueue>>,
) {
    for line in BufReader::new(stdout).lines() {
        let line = match line {
            Ok(line) if !line.trim().is_empty() => line,
            Ok(_) => continue,
            Err(error) => {
                session.helper_reported_error.store(true, Ordering::Release);
                emit_live_event(
                    &session,
                    &serde_json::json!({ "error": format!("Canlı ses çıktısı okunamadı: {error}") }),
                );
                break;
            }
        };
        match process_live_event(&app, &session, &line, utterances.as_deref()) {
            Ok(true) => {}
            Ok(false) => break,
            Err(error) => {
                session.helper_reported_error.store(true, Ordering::Release);
                emit_live_event(&session, &serde_json::json!({ "error": error }));
                if let Err(stop_error) = request_live_stop(&session) {
                    eprintln!("Canlı ses yardımcısı durdurulamadı: {stop_error}");
                }
                break;
            }
        }
    }
    if let Some(utterances) = utterances.as_ref() {
        utterances.close();
    }
    emit_unexpected_live_exit(&app, &session);
    clear_active_live(&active, &session);
    if !session.expected_exit.load(Ordering::Acquire) {
        session.cancelled.store(true, Ordering::Release);
        if let Err(error) = terminate_whisper_processes(&[session.whisper_children.clone()]) {
            eprintln!("Canlı Whisper süreçleri durdurulamadı: {error}");
        }
    }
    if let Err(error) = reap_live_child(&session) {
        eprintln!("Canlı ses yardımcısı toplanamadı: {error}");
    }
    if session.engine == DictationEngine::Apple {
        remove_live_recording_directory(&session.recording_directory);
    }
}

#[cfg(target_os = "macos")]
fn process_live_event(
    app: &AppHandle,
    session: &LiveVoiceSession,
    line: &str,
    utterances: Option<&LiveWhisperQueue>,
) -> Result<bool, String> {
    let payload = live_event_payload(line, &session.id)?;
    if payload.get("error").is_some() {
        session.helper_reported_error.store(true, Ordering::Release);
        if let Err(error) = request_live_stop(session) {
            eprintln!("Hata bildiren canlı ses yardımcısı durdurulamadı: {error}");
        }
    }
    if let Some(path) = payload.get("utterance").and_then(Value::as_str) {
        let path = live_utterance_path(&session.recording_directory, path)
            .ok_or_else(|| "Canlı ses yardımcısı geçersiz WAV yolu gönderdi".to_owned())?;
        let utterances =
            utterances.ok_or_else(|| "Whisper canlı oturumu döküm kanalı açılmadı".to_owned())?;
        if let Some(dropped_path) = utterances.enqueue(path)? {
            remove_live_recording(&dropped_path);
            emit_live_event(session, &serde_json::json!({ "dropped_utterances": 1 }));
        }
        if let Err(error) = app.emit_to(
            &session.window_label,
            LIVE_VOICE_EVENT,
            serde_json::json!({
                "sessionId": session.id, "state": "transcribing"
            }),
        ) {
            eprintln!("Canlı döküm durumu pencereye gönderilemedi: {error}");
        }
        return Ok(true);
    }
    Ok(emit_live_event(session, &payload))
}

#[cfg(target_os = "macos")]
fn transcribe_live_utterances(
    app: AppHandle,
    session: Arc<LiveVoiceSession>,
    model: WhisperManager,
    utterances: Arc<LiveWhisperQueue>,
) -> usize {
    let stopping = Arc::clone(&session);
    let dropped_utterances = process_live_utterance_queue(
        &utterances,
        move || {
            stopping.stop_requested.load(Ordering::Acquire)
                || stopping.cancelled.load(Ordering::Acquire)
        },
        |wav_path| transcribe_live_utterance(&app, &session, &model, wav_path),
    );
    remove_live_recording_directory(&session.recording_directory);
    dropped_utterances
}

#[cfg(target_os = "macos")]
fn process_live_utterance_queue(
    utterances: &LiveWhisperQueue,
    should_discard: impl Fn() -> bool,
    mut process: impl FnMut(&Path),
) -> usize {
    let mut discarded_while_stopping = 0;
    while let Some(wav_path) = utterances.receive() {
        if !should_discard() {
            process(&wav_path);
        } else {
            discarded_while_stopping += 1;
        }
        remove_live_recording(&wav_path);
    }
    discarded_while_stopping + utterances.dropped_count()
}

#[cfg(target_os = "macos")]
fn transcribe_live_utterance(
    app: &AppHandle,
    session: &LiveVoiceSession,
    model: &WhisperManager,
    wav_path: &Path,
) {
    let Some(model_path) = session.model_path.as_ref() else {
        session.cancelled.store(true, Ordering::Release);
        emit_live_event(
            session,
            &serde_json::json!({ "error": "Whisper modeli hazır değil." }),
        );
        return;
    };
    let result = transcribe_live_recording(&session.cancelled, || {
        let cli = crate::whisper::whisper_cli_path(app)?;
        model.transcribe_wav(
            &cli,
            wav_path,
            model_path,
            &session.locale,
            Arc::clone(&session.cancelled),
            session.whisper_children.clone(),
        )
    });
    match result {
        Ok(Some(text)) => {
            emit_live_event(session, &serde_json::json!({ "utterance_text": text }));
        }
        Ok(_) => {}
        Err(error) if session.stop_transcription_timed_out.load(Ordering::Acquire) => {
            eprintln!("Durdurma zaman aşımındaki canlı Whisper işi sonlandırıldı: {error}");
        }
        Err(error) => report_live_transcription_error(session, error),
    }
}

#[cfg(target_os = "macos")]
fn report_live_transcription_error(session: &LiveVoiceSession, error: String) {
    session.cancelled.store(true, Ordering::Release);
    session.helper_reported_error.store(true, Ordering::Release);
    emit_live_event(session, &serde_json::json!({ "error": error }));
    if let Err(stop_error) = request_live_stop(session) {
        eprintln!("Canlı ses yardımcısı döküm hatasından sonra durdurulamadı: {stop_error}");
    }
    if let Err(stop_error) = terminate_whisper_processes(&[session.whisper_children.clone()]) {
        eprintln!("Canlı Whisper süreçleri döküm hatasından sonra durdurulamadı: {stop_error}");
    }
}

#[cfg(target_os = "macos")]
fn remove_live_recording(wav_path: &Path) {
    if let Err(error) = fs::remove_file(wav_path) {
        if error.kind() != std::io::ErrorKind::NotFound {
            eprintln!("Canlı WAV silinemedi: {error}");
        }
    }
}

#[cfg(target_os = "macos")]
fn live_utterance_path(directory: &Path, raw_path: &str) -> Option<PathBuf> {
    let path = PathBuf::from(raw_path);
    (path.parent() == Some(directory)
        && path.extension().and_then(|extension| extension.to_str()) == Some("wav"))
    .then_some(path)
}

#[cfg(target_os = "macos")]
fn emit_live_event(session: &LiveVoiceSession, payload: &Value) -> bool {
    if !live_event_should_emit(payload) {
        return true;
    }
    let mut event = payload.as_object().cloned().unwrap_or_default();
    event.insert("sessionId".to_owned(), Value::String(session.id.clone()));
    if let Err(error) = session.app.emit_to(
        &session.window_label,
        LIVE_VOICE_EVENT,
        Value::Object(event),
    ) {
        eprintln!("Canlı ses olayı pencereye gönderilemedi: {error}");
        return false;
    }
    true
}

#[cfg(target_os = "macos")]
fn live_event_should_emit(payload: &Value) -> bool {
    match payload.get("utterance_text").and_then(Value::as_str) {
        Some(text) => text.chars().any(char::is_alphanumeric),
        None => true,
    }
}

#[cfg(target_os = "macos")]
fn live_event_payload(line: &str, session_id: &str) -> Result<Value, String> {
    let mut payload = serde_json::from_str::<Map<String, Value>>(line)
        .map_err(|error| format!("Canlı ses olayı JSON değil: {error}"))?;
    payload.insert("sessionId".to_owned(), Value::String(session_id.to_owned()));
    Ok(Value::Object(payload))
}

#[cfg(target_os = "macos")]
fn emit_unexpected_live_exit(app: &AppHandle, session: &LiveVoiceSession) {
    if session.expected_exit.load(Ordering::Acquire)
        || session.helper_reported_error.load(Ordering::Acquire)
    {
        return;
    }
    let _ = app.emit_to(
        &session.window_label,
        LIVE_VOICE_EVENT,
        serde_json::json!({
            "sessionId": session.id, "error": "Canlı ses süreci beklenmedik şekilde kapandı"
        }),
    );
}

#[cfg(target_os = "macos")]
fn clear_active_live(active: &Mutex<Option<Arc<LiveVoiceSession>>>, session: &LiveVoiceSession) {
    match active.lock() {
        Ok(mut current) if current.as_ref().is_some_and(|entry| entry.id == session.id) => {
            current.take();
        }
        Ok(_) => {}
        Err(error) => eprintln!("Canlı ses oturumu kaydı temizlenemedi: {error}"),
    }
}

#[cfg(target_os = "macos")]
fn stop_active_speech(active: &mut Option<SpeechSession>) -> Result<(), String> {
    let Some(session) = active.take() else {
        return Ok(());
    };
    if let Err(error) = terminate_speech_session(&session) {
        *active = Some(session);
        return Err(error);
    }
    Ok(())
}

#[cfg(target_os = "macos")]
fn terminate_speech_session(session: &SpeechSession) -> Result<(), String> {
    let mut child = session
        .child
        .lock()
        .map_err(|_| "Ses süreci kilidi kullanılamıyor".to_owned())?;
    terminate_speech_child(&mut child)
}

#[cfg(target_os = "macos")]
fn terminate_speech_child(child: &mut Child) -> Result<(), String> {
    if child
        .try_wait()
        .map_err(|error| format!("Ses süreci durumu okunamadı: {error}"))?
        .is_some()
    {
        return Ok(());
    }
    child
        .kill()
        .map_err(|error| format!("Ses önizlemesi durdurulamadı: {error}"))?;
    child
        .wait()
        .map_err(|error| format!("Ses süreci kapatılamadı: {error}"))?;
    Ok(())
}

#[cfg(target_os = "macos")]
fn spawn_speech_helper(
    helper: &Path,
    voice_id: &str,
    rate: f64,
    segments: &[SpeechSegment],
) -> Result<Child, String> {
    let rate_arg = rate.to_string();
    let payload = serde_json::to_vec(&serde_json::json!({ "segments": segments }))
        .map_err(|error| format!("Ses metni hazırlanamadı: {error}"))?;
    let mut child = Command::new(helper)
        .args([
            "speak",
            if voice_id.is_empty() { "-" } else { voice_id },
            &rate_arg,
        ])
        .stdin(Stdio::piped())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .spawn()
        .map_err(|error| format!("Ses yardımcısı başlatılamadı: {error}"))?;
    let write_result = child
        .stdin
        .take()
        .ok_or_else(|| "Ses yardımcısının girişi açılamadı".to_owned())?
        .write_all(&payload)
        .map_err(|error| format!("Ses metni gönderilemedi: {error}"));
    if let Err(error) = write_result {
        let _ = terminate_speech_child(&mut child);
        return Err(error);
    }
    Ok(child)
}

#[cfg(target_os = "macos")]
fn monitor_speech(
    state: VoiceSpeechState,
    app: AppHandle,
    window_label: String,
    speech_id: String,
    child: Arc<Mutex<Child>>,
) {
    let result = loop {
        let status = match child.lock() {
            Ok(mut child) => child.try_wait(),
            Err(poisoned) => poisoned.into_inner().try_wait(),
        };
        match status {
            Ok(Some(status)) => break status.success().then_some(()),
            Ok(None) => thread::sleep(Duration::from_millis(100)),
            Err(error) => {
                eprintln!("Ses yardımcısı durumu okunamadı: {error}");
                if let Ok(mut child) = child.lock() {
                    let _ = terminate_speech_child(&mut child);
                }
                break None;
            }
        }
    };
    clear_finished_speech(&state, &speech_id);
    let mut event = serde_json::json!({ "speechId": speech_id });
    if result.is_none() {
        event["error"] = serde_json::json!("Önizleme çalınamadı.");
    }
    let _ = app.emit_to(&window_label, SPEECH_EVENT, event);
}

#[cfg(target_os = "macos")]
fn clear_finished_speech(state: &VoiceSpeechState, speech_id: &str) {
    let mut active = state.active.lock().unwrap_or_else(|poisoned| {
        eprintln!("Ses önizleme kilidi zehirlendi; kilit kurtarılıyor");
        poisoned.into_inner()
    });
    if active
        .as_ref()
        .is_some_and(|session| session.id == speech_id)
    {
        *active = None;
    }
}

#[cfg(target_os = "macos")]
fn next_speech_id() -> String {
    let sequence = NEXT_SPEECH_ID.fetch_add(1, Ordering::Relaxed);
    format!("{}-speech-{sequence}", std::process::id())
}

#[cfg(all(target_os = "macos", test))]
fn helper_voice_list_path() -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("../../voice-helper/build/AmadeusVoice.app/Contents/MacOS/AmadeusVoice")
}

#[cfg(test)]
mod speech_tests {
    use super::*;

    #[test]
    fn installed_voice_output_is_parsed_and_validated() {
        let output = br#"[{"id":"com.apple.voice.yelda","name":"Yelda","language":"tr-TR"}]"#;
        let voices = parse_installed_voices(output).expect("helper voice JSON parses");

        assert_eq!(voices.len(), 1);
        assert_eq!(voices[0].language, "tr-TR");
        assert!(parse_installed_voices(b"not json").is_err());
        assert!(parse_installed_voices(br#"[{"id":"","name":"","language":""}]"#).is_err());
    }

    #[test]
    fn voice_preview_is_rejected_while_live_voice_is_active() {
        assert!(ensure_voice_preview_allowed(false).is_ok());
        assert_eq!(
            ensure_voice_preview_allowed(true),
            Err("Canlı sesli sohbet sürerken önizleme çalınamaz.".to_owned())
        );
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn live_start_cancels_dictation_and_stops_active_preview() {
        let speech = VoiceSpeechState::default();
        let child = spawn_test_speech_process();
        let child_handle = Arc::clone(&child);
        *speech.active.lock().expect("speech state lock") = Some(SpeechSession {
            id: "preview".to_owned(),
            window_label: "main".to_owned(),
            child,
        });
        let mut dictation_cancelled = false;

        stop_live_start_conflicts(
            || {
                dictation_cancelled = true;
                Ok(())
            },
            &speech,
        )
        .expect("live start stops competing audio modes");

        assert!(dictation_cancelled);
        assert!(speech.active.lock().expect("speech state lock").is_none());
        assert!(child_handle
            .lock()
            .expect("speech child lock")
            .try_wait()
            .expect("speech child status")
            .is_some());
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn speech_state_stops_previous_process_before_replacement() {
        let first = spawn_test_speech_process();
        let first_handle = Arc::clone(&first);
        let mut active = Some(SpeechSession {
            id: "first".to_owned(),
            window_label: "main".to_owned(),
            child: first,
        });

        stop_active_speech(&mut active).expect("previous speech process stops");
        let first_status = first_handle
            .lock()
            .expect("first child lock")
            .try_wait()
            .expect("first child status is readable");
        assert!(first_status.is_some());
        assert!(active.is_none());

        active = Some(SpeechSession {
            id: "second".to_owned(),
            window_label: "main".to_owned(),
            child: spawn_test_speech_process(),
        });
        assert_eq!(
            active.as_ref().map(|session| session.id.as_str()),
            Some("second")
        );
        stop_active_speech(&mut active).expect("replacement speech process stops");
    }

    #[cfg(target_os = "macos")]
    fn spawn_test_speech_process() -> Arc<Mutex<Child>> {
        let child = Command::new("sleep")
            .arg("10")
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .spawn()
            .expect("test speech process starts");
        Arc::new(Mutex::new(child))
    }

    #[cfg(target_os = "macos")]
    #[test]
    #[ignore = "Requires apps/voice-helper/build/AmadeusVoice.app to be built locally"]
    fn built_voice_helper_voices_output_is_readable() {
        let voices = list_voices_from_helper(&helper_voice_list_path())
            .expect("voice helper emits a readable JSON voice list");
        assert!(
            !voices.is_empty(),
            "the Mac has at least one installed speech voice"
        );
    }
}

#[derive(Clone, Default)]
pub struct DictationState {
    #[cfg(target_os = "macos")]
    active: Arc<Mutex<Option<Arc<DictationSession>>>>,
    #[cfg(target_os = "macos")]
    recently_closed: Arc<Mutex<VecDeque<ClosedDictationSession>>>,
    #[cfg(target_os = "macos")]
    processing: Arc<Mutex<HashMap<String, ProcessingDictationSession>>>,
}

#[cfg(target_os = "macos")]
struct DictationSession {
    id: String,
    window_label: String,
    app: Option<AppHandle>,
    engine: DictationEngine,
    locale: String,
    model_path: Option<PathBuf>,
    record_path: Option<PathBuf>,
    child: Mutex<Option<Child>>,
    exit_status: Mutex<Option<ExitStatus>>,
    stdin: Mutex<Option<ChildStdin>>,
    stdout_finished: (Mutex<bool>, Condvar),
    finals: Mutex<Vec<String>>,
    expected_exit: std::sync::atomic::AtomicBool,
    helper_reported_error: std::sync::atomic::AtomicBool,
    helper_reported_incomplete: std::sync::atomic::AtomicBool,
    recording_confirmed: AtomicBool,
    transcription_claimed: AtomicBool,
    cancelled: Arc<AtomicBool>,
    whisper_children: WhisperChildProcesses,
    _whisper_session: Option<WhisperSessionLease>,
}

#[cfg(target_os = "macos")]
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
enum DictationEngine {
    Apple,
    Whisper,
}

#[cfg(target_os = "macos")]
impl DictationEngine {
    fn as_str(self) -> &'static str {
        match self {
            Self::Apple => "apple",
            Self::Whisper => "whisper",
        }
    }
}

#[cfg(target_os = "macos")]
struct ProcessingDictationSession {
    window_label: String,
    cancelled: Arc<AtomicBool>,
    whisper_children: WhisperChildProcesses,
}

#[cfg(target_os = "macos")]
struct ClosedDictationSession {
    id: String,
    finals: Vec<String>,
}

#[cfg(target_os = "macos")]
#[derive(Clone, Copy, Default)]
struct StopResultConditions {
    stop_requested: bool,
    timed_out: bool,
    helper_exit_succeeded: bool,
    stdout_finished: bool,
    helper_reported_error: bool,
    helper_reported_incomplete: bool,
    recording_requested: bool,
    recording_confirmed: bool,
}

#[derive(Serialize)]
pub struct DictationStopResult {
    finals: Vec<String>,
    incomplete: bool,
}

#[tauri::command]
pub async fn voice_dictate_start(
    app: AppHandle,
    window: Webview,
    state: State<'_, DictationState>,
    live: State<'_, LiveVoiceState>,
    model: State<'_, WhisperManager>,
    locale: Option<String>,
) -> Result<String, String> {
    #[cfg(target_os = "macos")]
    {
        let state = state.inner().clone();
        let live = live.inner().clone();
        let model = model.inner().clone();
        let window_label = window.label().to_owned();
        let locale = locale.unwrap_or_else(|| "tr-TR".to_owned());
        return tauri::async_runtime::spawn_blocking(move || {
            start_dictation(app, window_label, state, live, model, locale)
        })
        .await
        .map_err(|error| format!("Dikte başlatma işi başarısız: {error}"))?;
    }

    #[cfg(not(target_os = "macos"))]
    {
        let _ = (app, window, state, live, model, locale);
        Err("Bu cihazda dikte yok".to_owned())
    }
}

#[cfg(target_os = "macos")]
fn start_dictation(
    app: AppHandle,
    window_label: String,
    state: DictationState,
    live: LiveVoiceState,
    model: WhisperManager,
    locale: String,
) -> Result<String, String> {
    with_exclusive_voice_session(
        &model,
        || live.stop_current(&model),
        || {
            let preference = crate::whisper::voice_engine_get(app.clone())?;
            let model_path = if preference == "whisper"
                && crate::whisper::whisper_cli_path(&app).is_ok()
            {
                match model.resolve_model(&app).ok() {
                    Some(crate::whisper::ModelResolution::Ready(location)) => Some(location.path),
                    Some(crate::whisper::ModelResolution::Missing)
                    | Some(crate::whisper::ModelResolution::Verifying)
                    | None => None,
                }
            } else {
                None
            };
            let (engine, fallback) = select_engine(&preference, model_path.is_some());
            let whisper_session = if engine == DictationEngine::Whisper {
                Some(model.reserve_whisper_session(Some(app.clone())))
            } else {
                None
            };
            state.start(
                app,
                window_label,
                locale,
                engine,
                model_path,
                fallback,
                whisper_session,
            )
        },
    )
}

#[tauri::command]
pub async fn voice_dictate_stop(
    state: State<'_, DictationState>,
    model: State<'_, WhisperManager>,
    session_id: String,
) -> Result<DictationStopResult, String> {
    #[cfg(target_os = "macos")]
    {
        let state = state.inner().clone();
        let model = model.inner().clone();
        return tauri::async_runtime::spawn_blocking(move || {
            state.stop_active(&session_id, &model)
        })
        .await
        .map_err(|error| format!("Dikte durdurma işi başarısız: {error}"))?;
    }

    #[cfg(not(target_os = "macos"))]
    {
        let _ = (state, model, session_id);
        Err("Bu cihazda dikte yok".to_owned())
    }
}

#[tauri::command]
pub fn voice_dictate_cancel(
    state: State<'_, DictationState>,
    session_id: String,
) -> Result<(), String> {
    #[cfg(target_os = "macos")]
    {
        return state.cancel_active(&session_id);
    }

    #[cfg(not(target_os = "macos"))]
    {
        let _ = (state, session_id);
        Err("Bu cihazda dikte yok".to_owned())
    }
}

impl DictationState {
    #[cfg(target_os = "macos")]
    fn start(
        &self,
        app: AppHandle,
        window_label: String,
        locale: String,
        engine: DictationEngine,
        model_path: Option<PathBuf>,
        fallback: bool,
        whisper_session: Option<WhisperSessionLease>,
    ) -> Result<String, String> {
        let mut active = self
            .active
            .lock()
            .map_err(|_| "Dikte oturumu kilidi kullanılamıyor".to_owned())?;
        if let Some(previous) = active.take() {
            previous.cancelled.store(true, Ordering::Relaxed);
            previous.expected_exit.store(true, Ordering::Relaxed);
            remove_recording_file(&previous);
            terminate_session(previous)?;
        }

        let helper = voice_helper_path(&app)?;
        let locale = if locale.trim().is_empty() {
            "tr-TR".to_owned()
        } else {
            locale
        };
        let session_id = next_session_id();
        let record_path = if engine == DictationEngine::Whisper {
            Some(recording_wav_path(&app, &session_id)?)
        } else {
            None
        };
        let mut command = Command::new(helper);
        match (engine, record_path.as_ref()) {
            (DictationEngine::Apple, _) => {
                command.args(["dictate", locale.as_str()]);
            }
            (DictationEngine::Whisper, Some(path)) => {
                command.arg("record").arg(path);
            }
            (DictationEngine::Whisper, None) => {
                return Err("Whisper kayıt yolu hazırlanamadı".to_owned());
            }
        }
        let mut child = command
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .spawn()
            .map_err(|error| format!("Ses yardımcısı başlatılamadı: {error}"))?;
        let stdout = child
            .stdout
            .take()
            .ok_or_else(|| "Ses yardımcısının çıktısı açılamadı".to_owned())?;
        let stdin = child
            .stdin
            .take()
            .ok_or_else(|| "Ses yardımcısının komut girişi açılamadı".to_owned())?;
        let session = Arc::new(DictationSession {
            id: session_id.clone(),
            window_label: window_label.clone(),
            app: Some(app.clone()),
            engine,
            locale,
            model_path,
            record_path,
            child: Mutex::new(Some(child)),
            exit_status: Mutex::new(None),
            stdin: Mutex::new(Some(stdin)),
            stdout_finished: (Mutex::new(false), Condvar::new()),
            finals: Mutex::new(Vec::new()),
            expected_exit: std::sync::atomic::AtomicBool::new(false),
            helper_reported_error: std::sync::atomic::AtomicBool::new(false),
            helper_reported_incomplete: std::sync::atomic::AtomicBool::new(false),
            recording_confirmed: AtomicBool::new(false),
            transcription_claimed: AtomicBool::new(false),
            cancelled: Arc::new(AtomicBool::new(false)),
            whisper_children: WhisperChildProcesses::default(),
            _whisper_session: whisper_session,
        });
        *active = Some(Arc::clone(&session));
        drop(active);

        if let Err(error) = app.emit_to(
            &window_label,
            DICTATION_EVENT,
            serde_json::json!({
                "sessionId": session_id,
                "engine": engine.as_str(),
                "fallback": fallback
            }),
        ) {
            eprintln!("Dikte başlangıç olayı gönderilemedi: {error}");
        }

        let active_sessions = Arc::clone(&self.active);
        let recently_closed = Arc::clone(&self.recently_closed);
        thread::spawn(move || {
            read_helper_events(app, session, stdout, active_sessions, recently_closed)
        });
        Ok(session_id)
    }

    #[cfg(target_os = "macos")]
    fn stop_active(
        &self,
        session_id: &str,
        model: &WhisperManager,
    ) -> Result<DictationStopResult, String> {
        let mut active = self
            .active
            .lock()
            .map_err(|_| "Dikte oturumu kilidi kullanılamıyor".to_owned())?;
        let session = take_matching_session(&mut active, session_id, |session| session.id.as_str());
        if let Some(session) = session {
            if session.engine == DictationEngine::Whisper {
                self.processing
                    .lock()
                    .map_err(|_| "Dikte işlemi kilidi kullanılamıyor".to_owned())?
                    .insert(
                        session.id.clone(),
                        ProcessingDictationSession {
                            window_label: session.window_label.clone(),
                            cancelled: Arc::clone(&session.cancelled),
                            whisper_children: session.whisper_children.clone(),
                        },
                    );
            }
            let stdout_finished = session
                .stdout_finished
                .0
                .lock()
                .map_err(|_| "Dikte stdout kilidi kullanılamıyor".to_owned())?;
            if session.engine == DictationEngine::Whisper {
                session.transcription_claimed.store(true, Ordering::Release);
            }
            if *stdout_finished {
                drop(stdout_finished);
                let finals = session
                    .finals
                    .lock()
                    .map_err(|_| "Dikte sonucu kilidi kullanılamıyor".to_owned())?
                    .clone();
                if !session.expected_exit.load(Ordering::Relaxed) {
                    record_unexpectedly_closed_session(&self.recently_closed, &session);
                }
                let mut result = DictationStopResult {
                    finals,
                    incomplete: stop_result_is_incomplete(StopResultConditions {
                        stdout_finished: true,
                        helper_reported_error: session
                            .helper_reported_error
                            .load(Ordering::Relaxed),
                        helper_reported_incomplete: session
                            .helper_reported_incomplete
                            .load(Ordering::Relaxed),
                        recording_requested: session.engine == DictationEngine::Whisper,
                        recording_confirmed: session.recording_confirmed.load(Ordering::Relaxed),
                        ..StopResultConditions::default()
                    }),
                };
                drop(active);
                self.transcribe_recording(&session, model, &mut result)?;
                return Ok(result);
            }
            drop(stdout_finished);
            session.expected_exit.store(true, Ordering::Relaxed);
            drop(active);
            let mut result = match stop_session(Arc::clone(&session)) {
                Ok(result) => result,
                Err(error) => {
                    self.finish_whisper_session(&session);
                    return Err(error);
                }
            };
            self.transcribe_recording(&session, model, &mut result)?;
            return Ok(result);
        }

        let recently_closed = self
            .recently_closed
            .lock()
            .map_err(|_| "Dikte kapanış kaydı kilidi kullanılamıyor".to_owned())?;
        if let Some(session) = recently_closed
            .iter()
            .rev()
            .find(|session| session.id == session_id)
        {
            return Ok(DictationStopResult {
                finals: session.finals.clone(),
                incomplete: stop_result_is_incomplete(StopResultConditions {
                    stdout_finished: true,
                    ..StopResultConditions::default()
                }),
            });
        }
        Ok(DictationStopResult {
            finals: Vec::new(),
            incomplete: stop_result_is_incomplete(StopResultConditions::default()),
        })
    }

    #[cfg(target_os = "macos")]
    fn cancel_active(&self, session_id: &str) -> Result<(), String> {
        if let Some(session) = self.take_matching_active(session_id)? {
            session.cancelled.store(true, Ordering::Relaxed);
            session.whisper_children.terminate_all()?;
            remove_recording_file(&session);
            terminate_session(session)?;
            return Ok(());
        }
        if let Some(session) = self
            .processing
            .lock()
            .map_err(|_| "Dikte işlemi kilidi kullanılamıyor".to_owned())?
            .get(session_id)
        {
            session.cancelled.store(true, Ordering::Relaxed);
            session.whisper_children.terminate_all()?;
        }
        Ok(())
    }

    #[cfg(target_os = "macos")]
    fn transcribe_recording(
        &self,
        session: &Arc<DictationSession>,
        model: &WhisperManager,
        result: &mut DictationStopResult,
    ) -> Result<(), String> {
        if session.engine != DictationEngine::Whisper {
            return Ok(());
        }
        let wav_path = session.record_path.as_ref();
        let model_path = session.model_path.as_ref();
        let transcription = if result.incomplete {
            Ok(None)
        } else if let (Some(wav_path), Some(model_path), Some(app)) =
            (wav_path, model_path, session.app.as_ref())
        {
            transcribe_recording_if_audible(wav_path, &session.cancelled, || {
                let _ = app.emit_to(
                    &session.window_label,
                    DICTATION_EVENT,
                    serde_json::json!({
                        "sessionId": session.id,
                        "state": "transcribing"
                    }),
                );
                let whisper_cli = crate::whisper::whisper_cli_path(app)?;
                model.transcribe_wav(
                    &whisper_cli,
                    wav_path,
                    model_path,
                    &session.locale,
                    Arc::clone(&session.cancelled),
                    session.whisper_children.clone(),
                )
            })
        } else {
            Err("Whisper kayıt oturumunda model yolu eksik".to_owned())
        };
        self.finish_whisper_session(session);
        match transcription {
            Ok(Some(text)) if !text.trim().is_empty() => result.finals = vec![text],
            Ok(_) => result.finals.clear(),
            Err(error) => return Err(error),
        }
        Ok(())
    }

    #[cfg(target_os = "macos")]
    fn finish_whisper_session(&self, session: &DictationSession) {
        remove_recording_file(session);
        match self.processing.lock() {
            Ok(mut processing) => {
                processing.remove(&session.id);
            }
            Err(error) => eprintln!("Whisper dikte kaydı temizlenemedi: {error}"),
        }
    }

    #[cfg(target_os = "macos")]
    fn take_matching_active(
        &self,
        session_id: &str,
    ) -> Result<Option<Arc<DictationSession>>, String> {
        let mut active = self
            .active
            .lock()
            .map_err(|_| "Dikte oturumu kilidi kullanılamıyor".to_owned())?;
        let session = take_matching_session(&mut active, session_id, |session| session.id.as_str());
        if let Some(session) = session.as_ref() {
            session.expected_exit.store(true, Ordering::Relaxed);
        }
        Ok(session)
    }

    #[cfg(target_os = "macos")]
    fn cancel_current(&self) -> Result<(), String> {
        let mut active = self
            .active
            .lock()
            .map_err(|_| "Dikte oturumu kilidi kullanılamıyor".to_owned())?;
        let mut first_error = None;
        let mut child_processes = Vec::new();
        {
            let processing = self
                .processing
                .lock()
                .map_err(|_| "Dikte işlemi kilidi kullanılamıyor".to_owned())?;
            for session in processing.values() {
                session.cancelled.store(true, Ordering::Relaxed);
                child_processes.push(session.whisper_children.clone());
            }
        }
        let session = active.take().map(|session| {
            session.cancelled.store(true, Ordering::Relaxed);
            session.expected_exit.store(true, Ordering::Relaxed);
            child_processes.push(session.whisper_children.clone());
            session
        });
        drop(active);
        if let Err(error) = terminate_whisper_processes(&child_processes) {
            first_error.get_or_insert(error);
        }
        if let Some(session) = session {
            remove_recording_file(&session);
            if let Err(error) = terminate_session(session) {
                first_error.get_or_insert(error);
            }
        }
        first_error.map_or(Ok(()), Err)
    }

    #[cfg(target_os = "macos")]
    fn cancel_for_window(&self, closing_label: &str) -> Result<(), String> {
        let mut active = self
            .active
            .lock()
            .map_err(|_| "Dikte oturumu kilidi kullanılamıyor".to_owned())?;
        let session = take_matching_window_session(&mut active, closing_label, |session| {
            session.window_label.as_str()
        });
        let mut first_error = None;
        let mut child_processes = Vec::new();
        if let Some(session) = session.as_ref() {
            session.cancelled.store(true, Ordering::Relaxed);
            session.expected_exit.store(true, Ordering::Relaxed);
            child_processes.push(session.whisper_children.clone());
        }
        let processing = self
            .processing
            .lock()
            .map_err(|_| "Dikte işlemi kilidi kullanılamıyor".to_owned())?;
        for session in processing.values() {
            if session.window_label == closing_label {
                session.cancelled.store(true, Ordering::Relaxed);
                child_processes.push(session.whisper_children.clone());
            }
        }
        drop(processing);
        drop(active);
        if let Err(error) = terminate_whisper_processes(&child_processes) {
            first_error.get_or_insert(error);
        }
        if let Some(session) = session {
            remove_recording_file(&session);
            if let Err(error) = terminate_session(session) {
                first_error.get_or_insert(error);
            }
        }
        first_error.map_or(Ok(()), Err)
    }

    pub fn shutdown_for_window(&self, closing_label: &str) {
        #[cfg(target_os = "macos")]
        if let Err(error) = self.cancel_for_window(closing_label) {
            eprintln!("Pencere diktesi kapatılamadı: {error}");
        }

        #[cfg(not(target_os = "macos"))]
        let _ = closing_label;
    }

    pub fn shutdown(&self) {
        #[cfg(target_os = "macos")]
        if let Err(error) = self.cancel_current() {
            eprintln!("Dikte süreci kapatılamadı: {error}");
        }
    }
}

#[cfg(target_os = "macos")]
fn select_engine(preference: &str, model_ready: bool) -> (DictationEngine, bool) {
    if preference == "whisper" && model_ready {
        (DictationEngine::Whisper, false)
    } else {
        (DictationEngine::Apple, preference == "whisper")
    }
}

#[cfg(target_os = "macos")]
fn transcribe_recording_if_audible<T>(
    wav_path: &Path,
    cancelled: &AtomicBool,
    transcribe: impl FnOnce() -> Result<Option<T>, String>,
) -> Result<Option<T>, String> {
    if cancelled.load(Ordering::Relaxed)
        || wav_max_window_rms_dbfs(wav_path)? < SILENCE_THRESHOLD_DBFS
    {
        return Ok(None);
    }
    transcribe()
}

#[cfg(target_os = "macos")]
fn transcribe_live_recording(
    cancelled: &AtomicBool,
    transcribe: impl FnOnce() -> Result<Option<String>, String>,
) -> Result<Option<String>, String> {
    if cancelled.load(Ordering::Relaxed) {
        return Ok(None);
    }
    transcribe()
}

#[cfg(target_os = "macos")]
fn wav_max_window_rms_dbfs(wav_path: &Path) -> Result<f64, String> {
    let wav = std::fs::read(wav_path).map_err(|error| format!("WAV açılamadı: {error}"))?;
    let (sample_rate, block_align, pcm) = pcm16_wav_audio(&wav)?;
    if pcm.len() % block_align != 0 {
        return Err("WAV ses verisi eksik örnek içeriyor".to_owned());
    }

    let window_frames = (f64::from(sample_rate) * RECORDING_RMS_WINDOW.as_secs_f64())
        .round()
        .max(1.0) as usize;
    let window_bytes = window_frames
        .checked_mul(block_align)
        .ok_or_else(|| "WAV RMS penceresi çok büyük".to_owned())?;
    let mut max_rms = 0.0_f64;
    for window in pcm.chunks(window_bytes) {
        let mut square_sum = 0.0_f64;
        let mut sample_count = 0_usize;
        for sample_bytes in window.chunks_exact(2) {
            let sample =
                f64::from(i16::from_le_bytes([sample_bytes[0], sample_bytes[1]])) / 32768.0;
            square_sum += sample * sample;
            sample_count += 1;
        }
        if sample_count > 0 {
            max_rms = max_rms.max((square_sum / sample_count as f64).sqrt());
        }
    }

    Ok(if max_rms == 0.0 {
        f64::NEG_INFINITY
    } else {
        20.0 * max_rms.log10()
    })
}

#[cfg(target_os = "macos")]
fn pcm16_wav_audio(wav: &[u8]) -> Result<(u32, usize, &[u8]), String> {
    const WAV_HEADER_SIZE: usize = 12;
    const PCM_FORMAT: u16 = 1;
    const PCM_BITS_PER_SAMPLE: u16 = 16;

    if wav.len() < WAV_HEADER_SIZE || &wav[..4] != b"RIFF" || &wav[8..12] != b"WAVE" {
        return Err("Dosya RIFF/WAVE değil".to_owned());
    }

    let mut offset = WAV_HEADER_SIZE;
    let mut format = None;
    let mut audio_range = None;
    while offset < wav.len() {
        let (chunk_id, chunk_range, next_offset) = wav_chunk(wav, offset)?;
        match chunk_id {
            b"fmt " => format = Some(pcm16_wav_format(&wav[chunk_range])?),
            b"data" if audio_range.is_none() => audio_range = Some(chunk_range),
            _ => {}
        }
        offset = next_offset;
    }

    let (format, channels, sample_rate, block_align, bits_per_sample) =
        format.ok_or_else(|| "WAV biçim parçası yok".to_owned())?;
    let audio_range = audio_range.ok_or_else(|| "WAV ses verisi yok".to_owned())?;
    if format != PCM_FORMAT || bits_per_sample != PCM_BITS_PER_SAMPLE {
        return Err("WAV 16-bit PCM değil".to_owned());
    }
    let expected_block_align = usize::from(channels) * 2;
    if channels == 0 || sample_rate == 0 || usize::from(block_align) != expected_block_align {
        return Err("WAV ses biçimi geçersiz".to_owned());
    }
    Ok((sample_rate, expected_block_align, &wav[audio_range]))
}

#[cfg(target_os = "macos")]
fn wav_chunk(wav: &[u8], offset: usize) -> Result<(&[u8], std::ops::Range<usize>, usize), String> {
    const WAV_CHUNK_HEADER_SIZE: usize = 8;

    let header_end = offset
        .checked_add(WAV_CHUNK_HEADER_SIZE)
        .filter(|end| *end <= wav.len())
        .ok_or_else(|| "WAV parça başlığı eksik".to_owned())?;
    let chunk_id = &wav[offset..offset + 4];
    let chunk_size = u32::from_le_bytes(wav[offset + 4..header_end].try_into().unwrap());
    let chunk_end = header_end
        .checked_add(chunk_size as usize)
        .filter(|end| *end <= wav.len())
        .ok_or_else(|| "WAV parçası eksik".to_owned())?;
    let next_offset = chunk_end
        .checked_add((chunk_size % 2) as usize)
        .filter(|end| *end <= wav.len())
        .ok_or_else(|| "WAV parça hizalaması eksik".to_owned())?;
    Ok((chunk_id, header_end..chunk_end, next_offset))
}

#[cfg(target_os = "macos")]
fn pcm16_wav_format(chunk: &[u8]) -> Result<(u16, u16, u32, u16, u16), String> {
    const PCM_FORMAT_SIZE: usize = 16;

    if chunk.len() < PCM_FORMAT_SIZE {
        return Err("WAV biçim parçası eksik".to_owned());
    }
    Ok((
        u16::from_le_bytes(chunk[0..2].try_into().unwrap()),
        u16::from_le_bytes(chunk[2..4].try_into().unwrap()),
        u32::from_le_bytes(chunk[4..8].try_into().unwrap()),
        u16::from_le_bytes(chunk[12..14].try_into().unwrap()),
        u16::from_le_bytes(chunk[14..16].try_into().unwrap()),
    ))
}

#[cfg(target_os = "macos")]
fn voice_helper_path(app: &AppHandle) -> Result<PathBuf, String> {
    let relative_path = PathBuf::from("AmadeusVoice.app/Contents/MacOS/AmadeusVoice");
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

    Err("Ses yardımcısı bulunamadı".to_owned())
}

#[cfg(target_os = "macos")]
fn next_session_id() -> String {
    let sequence = NEXT_SESSION_ID.fetch_add(1, Ordering::Relaxed);
    format!("{}-{sequence}", std::process::id())
}

#[cfg(target_os = "macos")]
fn recording_wav_path(app: &AppHandle, session_id: &str) -> Result<PathBuf, String> {
    let directory = app
        .path()
        .app_cache_dir()
        .map_err(|error| format!("Ses kayıt dizini bulunamadı: {error}"))?
        .join(RECORDING_DIRECTORY_NAME);
    std::fs::create_dir_all(&directory)
        .map_err(|error| format!("Ses kayıt dizini oluşturulamadı: {error}"))?;
    Ok(directory.join(format!("{session_id}.wav")))
}

#[cfg(target_os = "macos")]
fn remove_recording_file(session: &DictationSession) {
    if let Some(path) = session.record_path.as_ref() {
        if let Err(error) = std::fs::remove_file(path) {
            if error.kind() != std::io::ErrorKind::NotFound {
                eprintln!("Whisper WAV dosyası silinemedi: {error}");
            }
        }
    }
}

#[cfg(target_os = "macos")]
fn cleanup_recording_after_helper_exit(session: &DictationSession) {
    if session.engine == DictationEngine::Whisper
        && !session.transcription_claimed.load(Ordering::Acquire)
    {
        remove_recording_file(session);
    }
}

#[cfg(target_os = "macos")]
fn read_helper_events(
    app: AppHandle,
    session: Arc<DictationSession>,
    stdout: std::process::ChildStdout,
    active_sessions: Arc<Mutex<Option<Arc<DictationSession>>>>,
    recently_closed: Arc<Mutex<VecDeque<ClosedDictationSession>>>,
) {
    for line in BufReader::new(stdout).lines() {
        let line = match line {
            Ok(line) if !line.trim().is_empty() => line,
            Ok(_) => continue,
            Err(error) => {
                session.helper_reported_error.store(true, Ordering::Relaxed);
                let payload = serde_json::json!({
                    "sessionId": session.id.clone(),
                    "error": format!("Ses yardımcısının çıktısı okunamadı: {error}")
                });
                if app
                    .emit_to(&session.window_label, DICTATION_EVENT, payload)
                    .is_err()
                {
                    break;
                }
                break;
            }
        };

        let payload = match dictation_event_payload(&line, &session.id) {
            Ok(payload) => payload,
            Err(_) => serde_json::json!({
                "sessionId": session.id.clone(),
                "error": "Ses yardımcısından geçersiz veri alındı"
            }),
        };
        if !session_matches_event(&payload, &session.id) {
            continue;
        }
        if payload.get("error").is_some() {
            session.helper_reported_error.store(true, Ordering::Relaxed);
        }
        if let (Some(expected), Some(recorded)) = (
            session.record_path.as_ref(),
            payload.get("recorded").and_then(Value::as_str),
        ) {
            if expected.to_string_lossy() == recorded {
                session.recording_confirmed.store(true, Ordering::Relaxed);
            }
        }
        record_incomplete(&session, &payload);
        if payload.get("final").and_then(Value::as_bool) == Some(true) {
            record_final(&session, payload.get("text").and_then(Value::as_str));
        }
        if app
            .emit_to(&session.window_label, DICTATION_EVENT, payload)
            .is_err()
        {
            break;
        }
    }
    let unexpected_exit = unexpected_exit_payload(&session);
    mark_stdout_finished(&session);
    clear_active_session(&active_sessions, &recently_closed, &session);
    cleanup_recording_after_helper_exit(&session);
    if let Some(payload) = unexpected_exit {
        if let Err(error) = app.emit_to(&session.window_label, DICTATION_EVENT, payload) {
            eprintln!("Dikte kapanış hatası pencereye gönderilemedi: {error}");
        }
    }
    if let Err(error) = terminate_session(Arc::clone(&session)) {
        eprintln!("Dikte süreci kapanışta temizlenemedi: {error}");
    }
}

pub(crate) fn cleanup_stale_recordings(app: &AppHandle) -> Result<usize, String> {
    let cache_dir = app
        .path()
        .app_cache_dir()
        .map_err(|error| format!("Ses kayıt önbelleği bulunamadı: {error}"))?;
    cleanup_stale_recordings_at(&cache_dir.join(RECORDING_DIRECTORY_NAME), SystemTime::now())
}

fn cleanup_stale_recordings_at(directory: &Path, now: SystemTime) -> Result<usize, String> {
    let entries = match fs::read_dir(directory) {
        Ok(entries) => entries,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(0),
        Err(error) => {
            return Err(format!(
                "Ses kayıt önbelleği okunamadı ({}): {error}",
                directory.display()
            ));
        }
    };
    let mut removed = 0;
    for entry in entries {
        let entry = entry.map_err(|error| format!("Ses kayıt girdisi okunamadı: {error}"))?;
        let file_type = entry
            .file_type()
            .map_err(|error| format!("Ses kayıt türü okunamadı: {error}"))?;
        let name = entry.file_name();
        if file_type.is_dir() && is_live_recording_directory_name(&name.to_string_lossy()) {
            let modified = entry
                .metadata()
                .and_then(|metadata| metadata.modified())
                .map_err(|error| format!("Canlı ses kayıt zamanı okunamadı: {error}"))?;
            if now
                .duration_since(modified)
                .is_ok_and(|age| age > RECORDING_RETENTION)
            {
                fs::remove_dir_all(entry.path())
                    .map_err(|error| format!("Eski canlı ses WAV dosyaları silinemedi: {error}"))?;
                removed += 1;
            }
            continue;
        }
        if !file_type.is_file() || !is_recording_wav_name(&name.to_string_lossy()) {
            continue;
        }
        let modified = entry
            .metadata()
            .and_then(|metadata| metadata.modified())
            .map_err(|error| format!("Ses kayıt zamanı okunamadı: {error}"))?;
        if now
            .duration_since(modified)
            .is_ok_and(|age| age > RECORDING_RETENTION)
        {
            match fs::remove_file(entry.path()) {
                Ok(()) => removed += 1,
                Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
                Err(error) => {
                    return Err(format!("Eski Whisper WAV dosyası silinemedi: {error}"));
                }
            }
        }
    }
    Ok(removed)
}

fn is_recording_wav_name(name: &str) -> bool {
    let Some(stem) = name.strip_suffix(".wav") else {
        return false;
    };
    let Some((process_id, sequence)) = stem.split_once('-') else {
        return false;
    };
    !process_id.is_empty()
        && process_id.bytes().all(|byte| byte.is_ascii_digit())
        && !sequence.is_empty()
        && sequence.bytes().all(|byte| byte.is_ascii_digit())
}

fn is_live_recording_directory_name(name: &str) -> bool {
    let Some(identity) = name.strip_prefix("live-") else {
        return false;
    };
    let Some((process_id, sequence)) = identity.split_once('-') else {
        return false;
    };
    !process_id.is_empty()
        && process_id.bytes().all(|byte| byte.is_ascii_digit())
        && !sequence.is_empty()
        && sequence.bytes().all(|byte| byte.is_ascii_digit())
}

#[cfg(target_os = "macos")]
fn unexpected_exit_payload(session: &DictationSession) -> Option<Value> {
    if session.expected_exit.load(Ordering::Relaxed)
        || session.helper_reported_error.load(Ordering::Relaxed)
    {
        return None;
    }
    Some(serde_json::json!({
        "sessionId": session.id,
        "error": "Dikte süreci beklenmedik şekilde kapandı"
    }))
}

#[cfg(target_os = "macos")]
fn clear_active_session(
    active_sessions: &Mutex<Option<Arc<DictationSession>>>,
    recently_closed: &Mutex<VecDeque<ClosedDictationSession>>,
    session: &DictationSession,
) {
    match active_sessions.lock() {
        Ok(mut active) => {
            if active
                .as_ref()
                .is_some_and(|active_session| active_session.id == session.id)
            {
                if !session.expected_exit.load(Ordering::Relaxed) {
                    record_unexpectedly_closed_session(recently_closed, session);
                }
                active.take();
            }
        }
        Err(error) => eprintln!("Dikte oturumu kaydı temizlenemedi: {error}"),
    }
}

#[cfg(target_os = "macos")]
fn record_unexpectedly_closed_session(
    recently_closed: &Mutex<VecDeque<ClosedDictationSession>>,
    session: &DictationSession,
) {
    let finals = match session.finals.lock() {
        Ok(finals) => finals.clone(),
        Err(error) => {
            eprintln!("Dikte son metni kapanışta okunamadı: {error}");
            Vec::new()
        }
    };
    let closed = ClosedDictationSession {
        id: session.id.clone(),
        finals,
    };
    match recently_closed.lock() {
        Ok(mut sessions) => {
            sessions.retain(|previous| previous.id != closed.id);
            sessions.push_back(closed);
            while sessions.len() > CLOSED_SESSION_CACHE_LIMIT {
                sessions.pop_front();
            }
        }
        Err(error) => eprintln!("Dikte kapanış sonucu saklanamadı: {error}"),
    }
}

#[cfg(target_os = "macos")]
fn stop_session(session: Arc<DictationSession>) -> Result<DictationStopResult, String> {
    stop_session_with_timeout(session, STOP_TIMEOUT, POST_KILL_STDOUT_DRAIN_TIMEOUT)
}

#[cfg(target_os = "macos")]
fn stop_session_with_timeout(
    session: Arc<DictationSession>,
    stop_timeout: Duration,
    post_kill_stdout_drain_timeout: Duration,
) -> Result<DictationStopResult, String> {
    session.expected_exit.store(true, Ordering::Relaxed);
    let (write_result, stop_requested) = {
        let mut stdin = session
            .stdin
            .lock()
            .map_err(|_| "Ses yardımcısının komut girişi kullanılamıyor".to_owned())?;
        if let Some(mut stdin) = stdin.take() {
            let write_result = stdin.write_all(b"stop\n").and_then(|()| stdin.flush());
            let stop_requested = write_result.is_ok();
            (write_result, stop_requested)
        } else {
            (Ok(()), false)
        }
    };
    if let Err(error) = write_result {
        terminate_session(Arc::clone(&session))?;
        return Err(format!("Dikte durdurma komutu gönderilemedi: {error}"));
    }

    let deadline = Instant::now() + stop_timeout;
    let timed_out = reap_session_until(Arc::clone(&session), deadline)?;
    let mut stdout_finished = wait_for_stdout_until(Arc::clone(&session), deadline)?;
    if timed_out && !stdout_finished {
        stdout_finished = wait_for_stdout_until(
            Arc::clone(&session),
            Instant::now() + post_kill_stdout_drain_timeout,
        )?;
    }
    let finals = session
        .finals
        .lock()
        .map_err(|_| "Dikte sonucu kilidi kullanılamıyor".to_owned())?
        .clone();
    let helper_exit_succeeded = helper_exit_succeeded(&session)?;
    Ok(DictationStopResult {
        finals,
        incomplete: stop_result_is_incomplete(StopResultConditions {
            stop_requested,
            timed_out,
            helper_exit_succeeded,
            stdout_finished,
            helper_reported_error: session.helper_reported_error.load(Ordering::Relaxed),
            helper_reported_incomplete: session.helper_reported_incomplete.load(Ordering::Relaxed),
            recording_requested: session.engine == DictationEngine::Whisper,
            recording_confirmed: session.recording_confirmed.load(Ordering::Relaxed),
        }),
    })
}

#[cfg(target_os = "macos")]
fn stop_result_is_incomplete(conditions: StopResultConditions) -> bool {
    !(conditions.stop_requested
        && !conditions.timed_out
        && conditions.helper_exit_succeeded
        && conditions.stdout_finished
        && !conditions.helper_reported_error
        && !conditions.helper_reported_incomplete
        && (!conditions.recording_requested || conditions.recording_confirmed))
}

#[cfg(target_os = "macos")]
fn store_exit_status(session: &DictationSession, status: ExitStatus) -> Result<(), String> {
    *session
        .exit_status
        .lock()
        .map_err(|_| "Ses yardımcısının çıkış durumu kilidi kullanılamıyor".to_owned())? =
        Some(status);
    Ok(())
}

#[cfg(target_os = "macos")]
fn helper_exit_succeeded(session: &DictationSession) -> Result<bool, String> {
    let _child = session
        .child
        .lock()
        .map_err(|_| "Ses yardımcısı süreci kilidi kullanılamıyor".to_owned())?;
    let exit_status = session
        .exit_status
        .lock()
        .map_err(|_| "Ses yardımcısının çıkış durumu kilidi kullanılamıyor".to_owned())?;
    Ok(exit_status.as_ref().is_some_and(|status| status.success()))
}

#[cfg(target_os = "macos")]
fn record_incomplete(session: &DictationSession, payload: &Value) {
    if payload.get("incomplete").and_then(Value::as_bool) == Some(true) {
        session
            .helper_reported_incomplete
            .store(true, Ordering::Relaxed);
    }
}

#[cfg(target_os = "macos")]
fn record_final(session: &DictationSession, text: Option<&str>) {
    if let Some(text) = text {
        if let Ok(mut finals) = session.finals.lock() {
            finals.push(text.to_owned());
        }
    }
}

#[cfg(target_os = "macos")]
fn mark_stdout_finished(session: &DictationSession) {
    match session.stdout_finished.0.lock() {
        Ok(mut finished) => {
            *finished = true;
            session.stdout_finished.1.notify_all();
        }
        Err(error) => eprintln!("Dikte stdout kapanışı kaydedilemedi: {error}"),
    }
}

#[cfg(target_os = "macos")]
fn wait_for_stdout_until(
    session: Arc<DictationSession>,
    deadline: Instant,
) -> Result<bool, String> {
    let finished = session
        .stdout_finished
        .0
        .lock()
        .map_err(|_| "Dikte stdout kilidi kullanılamıyor".to_owned())?;
    if *finished {
        return Ok(true);
    }

    let wait = deadline.saturating_duration_since(Instant::now());
    let (finished, _) = session
        .stdout_finished
        .1
        .wait_timeout_while(finished, wait, |finished| !*finished)
        .map_err(|_| "Dikte stdout kilidi kullanılamıyor".to_owned())?;
    Ok(*finished)
}

#[cfg(target_os = "macos")]
fn terminate_session(session: Arc<DictationSession>) -> Result<(), String> {
    session.expected_exit.store(true, Ordering::Relaxed);
    session
        .stdin
        .lock()
        .map_err(|_| "Ses yardımcısının komut girişi kullanılamıyor".to_owned())?
        .take();
    let mut child = session
        .child
        .lock()
        .map_err(|_| "Ses yardımcısı süreci kilidi kullanılamıyor".to_owned())?;
    if let Some(mut child) = child.take() {
        if child
            .try_wait()
            .map_err(|error| format!("Ses yardımcısı durumu okunamadı: {error}"))?
            .is_none()
        {
            child
                .kill()
                .map_err(|error| format!("Ses yardımcısı sonlandırılamadı: {error}"))?;
        }
        let status = child
            .wait()
            .map_err(|error| format!("Ses yardımcısı tamamlanamadı: {error}"))?;
        store_exit_status(&session, status)?;
    }
    Ok(())
}

#[cfg(target_os = "macos")]
fn reap_session_until(session: Arc<DictationSession>, deadline: Instant) -> Result<bool, String> {
    let mut child = session
        .child
        .lock()
        .map_err(|_| "Ses yardımcısı süreci kilidi kullanılamıyor".to_owned())?;
    let Some(mut child) = child.take() else {
        return Ok(false);
    };

    loop {
        if let Some(status) = child
            .try_wait()
            .map_err(|error| format!("Ses yardımcısı durumu okunamadı: {error}"))?
        {
            store_exit_status(&session, status)?;
            return Ok(false);
        }
        if Instant::now() >= deadline {
            child
                .kill()
                .map_err(|error| format!("Ses yardımcısı zaman aşımında durdurulamadı: {error}"))?;
            let status = child
                .wait()
                .map_err(|error| format!("Ses yardımcısı tamamlanamadı: {error}"))?;
            store_exit_status(&session, status)?;
            return Ok(true);
        }
        thread::sleep(Duration::from_millis(25));
    }
}

fn dictation_event_payload(line: &str, session_id: &str) -> Result<Value, String> {
    let mut payload = serde_json::from_str::<Map<String, Value>>(line)
        .map_err(|error| format!("Dikte olayı JSON değil: {error}"))?;
    payload.insert("sessionId".to_owned(), Value::String(session_id.to_owned()));
    Ok(Value::Object(payload))
}

fn session_matches_event(payload: &Value, expected_session_id: &str) -> bool {
    payload.get("sessionId").and_then(Value::as_str) == Some(expected_session_id)
}

fn session_id_matches(active_session_id: Option<&str>, requested_session_id: &str) -> bool {
    active_session_id == Some(requested_session_id)
}

fn take_matching_session<T>(
    active: &mut Option<T>,
    requested_session_id: &str,
    session_id: impl for<'session> Fn(&'session T) -> &'session str,
) -> Option<T> {
    if !session_id_matches(active.as_ref().map(session_id), requested_session_id) {
        return None;
    }
    active.take()
}

fn take_matching_window_session<T>(
    active: &mut Option<T>,
    closing_label: &str,
    window_label: impl for<'session> Fn(&'session T) -> &'session str,
) -> Option<T> {
    if active.as_ref().map(window_label) != Some(closing_label) {
        return None;
    }
    active.take()
}

#[cfg(test)]
mod tests {
    use super::{
        cleanup_stale_recordings_at, dictation_event_payload, live_dropped_utterance_count,
        macos_version_supports_dictation, session_matches_event, take_matching_session,
        take_matching_window_session, LiveVoiceStopResult,
    };
    use serde_json::json;

    #[test]
    fn timed_out_live_transcription_is_reported_as_one_dropped_utterance() {
        assert_eq!(live_dropped_utterance_count(true, 0), 1);
        assert_eq!(live_dropped_utterance_count(true, 2), 3);
    }

    #[test]
    fn live_stop_result_uses_the_dropped_utterances_field() {
        assert_eq!(
            serde_json::to_value(LiveVoiceStopResult {
                dropped_utterances: 1
            })
            .unwrap(),
            json!({"dropped_utterances": 1}),
        );
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn live_voice_only_emits_utterances_with_letters_or_digits() {
        for text in ["...", " ,"] {
            assert!(!live_event_should_emit(&json!({"utterance_text": text})));
        }
        assert!(live_event_should_emit(&json!({"utterance_text": "Tamam."})));
        assert!(live_event_should_emit(&json!({"state": "ended"})));
    }

    #[cfg(target_os = "macos")]
    use super::{
        cleanup_recording_after_helper_exit, clear_active_session, live_event_payload,
        live_event_should_emit, live_utterance_path, mark_stdout_finished,
        process_live_utterance_queue, record_final, record_incomplete, remove_live_recording,
        select_engine, stop_result_is_incomplete, stop_session, stop_session_with_timeout,
        transcribe_live_recording, transcribe_recording_if_audible, unexpected_exit_payload,
        wav_max_window_rms_dbfs, DictationEngine, DictationSession, DictationState,
        LiveWhisperQueue, ProcessingDictationSession, StopResultConditions,
        LIVE_WHISPER_QUEUE_CAPACITY, RECORDING_RETENTION,
    };
    #[cfg(target_os = "macos")]
    use crate::whisper::{WhisperChildProcesses, WhisperManager};
    #[cfg(target_os = "macos")]
    use std::{
        collections::VecDeque,
        fs::{self, FileTimes},
        io::{BufRead, BufReader},
        path::PathBuf,
        process::{Child, Command, Stdio},
        sync::{
            atomic::{AtomicBool, AtomicU64, Ordering},
            mpsc, Arc, Condvar, Mutex,
        },
        thread,
        time::{Duration, Instant},
    };

    #[test]
    fn dictation_event_includes_session_identity() {
        let payload = dictation_event_payload(r#"{"text":"Merhaba","final":true}"#, "42-3")
            .expect("valid helper line");

        assert_eq!(
            payload,
            json!({"text":"Merhaba","final":true,"sessionId":"42-3"})
        );
    }

    #[test]
    fn malformed_helper_lines_are_rejected() {
        assert!(dictation_event_payload("not-json", "42-3").is_err());
        assert!(dictation_event_payload("[]", "42-3").is_err());
    }

    #[test]
    fn events_from_an_old_session_do_not_match_the_current_session() {
        let old = dictation_event_payload(r#"{"text":"eski"}"#, "42-2").unwrap();
        let current = dictation_event_payload(r#"{"text":"yeni"}"#, "42-3").unwrap();

        assert!(!session_matches_event(&old, "42-3"));
        assert!(session_matches_event(&current, "42-3"));
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn live_events_include_and_match_the_active_session_identity() {
        let payload = live_event_payload(r#"{"level":0.5,"source":"mic"}"#, "42-3")
            .expect("valid live helper line");
        assert_eq!(
            payload,
            json!({"level":0.5,"source":"mic","sessionId":"42-3"})
        );
        assert!(live_event_payload("[]", "42-3").is_err());
        assert!(!session_matches_event(&payload, "42-2"));
        assert!(session_matches_event(&payload, "42-3"));
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn live_utterance_paths_stay_inside_the_session_recording_directory() {
        let directory = std::path::Path::new("/tmp/live-42-3");
        assert_eq!(
            live_utterance_path(directory, "/tmp/live-42-3/utterance-1.wav"),
            Some(directory.join("utterance-1.wav")),
        );
        assert!(live_utterance_path(directory, "/tmp/elsewhere/utterance-1.wav").is_none());
        assert!(live_utterance_path(directory, "/tmp/live-42-3/utterance-1.mp3").is_none());
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn live_whisper_utterance_queue_preserves_the_user_speaking_order() {
        let utterances = LiveWhisperQueue::default();
        utterances
            .enqueue(PathBuf::from("first.wav"))
            .expect("first utterance queues");
        utterances
            .enqueue(PathBuf::from("second.wav"))
            .expect("second utterance queues");
        utterances.close();
        assert_eq!(
            std::iter::from_fn(|| utterances.receive()).collect::<Vec<_>>(),
            [PathBuf::from("first.wav"), PathBuf::from("second.wav")]
        );
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn live_whisper_queue_drops_oldest_wavs_when_three_pending_slots_fill() {
        let directory = TestDirectory::new();
        let paths = (1..=5)
            .map(|number| directory.path.join(format!("utterance-{number}.wav")))
            .collect::<Vec<_>>();
        for path in &paths {
            fs::write(path, b"test recording").expect("WAV placeholder is written");
        }

        let utterances = Arc::new(LiveWhisperQueue::default());
        let mut dropped_paths = Vec::new();
        let mut max_waiting = 0;
        for path in &paths {
            if let Some(dropped) = utterances.enqueue(path.clone()).expect("utterance queues") {
                remove_live_recording(&dropped);
                dropped_paths.push(dropped);
            }
            max_waiting = max_waiting.max(utterances.waiting_count());
        }
        assert_eq!(max_waiting, 3);
        assert_eq!(utterances.dropped_count(), 2);
        assert_eq!(dropped_paths, paths[..2]);
        assert!(dropped_paths.iter().all(|path| !path.exists()));

        let worker_queue = Arc::clone(&utterances);
        let (started_sender, started_receiver) = mpsc::channel();
        let (completed_sender, completed_receiver) = mpsc::channel();
        let (finish_sender, finish_receiver) = mpsc::channel();
        let first = AtomicBool::new(true);
        let worker = thread::spawn(move || {
            process_live_utterance_queue(
                &worker_queue,
                || false,
                |path| {
                    if first.swap(false, Ordering::AcqRel) {
                        started_sender
                            .send(path.to_owned())
                            .expect("slow fake Whisper starts");
                        finish_receiver
                            .recv()
                            .expect("slow fake Whisper is released");
                    }
                    completed_sender
                        .send(path.to_owned())
                        .expect("transcription completes");
                },
            )
        });
        assert_eq!(
            started_receiver
                .recv_timeout(Duration::from_secs(1))
                .expect("fake Whisper starts"),
            paths[2]
        );
        assert!(utterances.waiting_count() <= LIVE_WHISPER_QUEUE_CAPACITY);
        utterances.close();
        finish_sender.send(()).expect("fake Whisper is released");
        assert_eq!(worker.join().expect("transcription worker exits"), 2);
        assert_eq!(
            completed_receiver.try_iter().collect::<Vec<_>>(),
            paths[2..]
        );
        assert!(paths.iter().all(|path| !path.exists()));
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn stopping_live_transcription_finishes_current_wav_and_discards_queued_wavs() {
        let directory = TestDirectory::new();
        let paths = [
            "current.wav",
            "queued-1.wav",
            "queued-2.wav",
            "queued-3.wav",
        ]
        .map(|name| directory.path.join(name));
        for path in &paths {
            fs::write(path, b"test recording").expect("WAV placeholder is written");
        }
        let (completed, stop_duration, dropped_utterances) = exercise_live_queue_stop(&paths);

        assert_eq!(completed, [paths[0].clone()]);
        assert!(stop_duration < Duration::from_secs(1));
        assert_eq!(dropped_utterances, 3);
        assert!(paths.iter().all(|path| !path.exists()));
    }

    #[cfg(target_os = "macos")]
    fn exercise_live_queue_stop(paths: &[PathBuf]) -> (Vec<PathBuf>, Duration, usize) {
        let utterances = Arc::new(LiveWhisperQueue::default());
        utterances
            .enqueue(paths[0].clone())
            .expect("current utterance queues");
        let stop_requested = Arc::new(AtomicBool::new(false));
        let worker_stop_requested = Arc::clone(&stop_requested);
        let worker_utterances = Arc::clone(&utterances);
        let (started_sender, started_receiver) = mpsc::channel();
        let (complete_sender, complete_receiver) = mpsc::channel();
        let (finish_sender, finish_receiver) = mpsc::channel();
        let worker = thread::spawn(move || {
            process_live_utterance_queue(
                &worker_utterances,
                move || worker_stop_requested.load(Ordering::Acquire),
                move |path| {
                    started_sender
                        .send(path.to_owned())
                        .expect("current WAV starts");
                    finish_receiver
                        .recv()
                        .expect("current WAV is released to finish");
                    complete_sender
                        .send(path.to_owned())
                        .expect("completed WAV is retained");
                },
            )
        });

        assert_eq!(
            started_receiver
                .recv_timeout(Duration::from_secs(1))
                .expect("first WAV starts"),
            paths[0].clone()
        );
        for path in &paths[1..] {
            utterances
                .enqueue(path.clone())
                .expect("queued WAV is accepted");
        }
        stop_requested.store(true, Ordering::Release);
        let stop_started = Instant::now();
        utterances.close();
        finish_sender
            .send(())
            .expect("current transcription is allowed to finish");
        let dropped_utterances = worker.join().expect("transcription worker exits");

        (
            complete_receiver.try_iter().collect(),
            stop_started.elapsed(),
            dropped_utterances,
        )
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn dictation_and_live_handoffs_stop_the_other_mode_under_the_shared_start_lock() {
        let model = WhisperManager::default();
        let start_guard = model.lock_session_start().expect("session start lock");
        let worker_model = model.clone();
        let (attempt_sender, attempt_receiver) = std::sync::mpsc::channel();
        let (handoff_sender, handoff_receiver) = std::sync::mpsc::channel();
        let worker = thread::spawn(move || {
            attempt_sender.send(()).expect("signal lock attempt");
            super::with_exclusive_voice_session(
                &worker_model,
                || {
                    handoff_sender
                        .send("stopped other mode")
                        .expect("report stop");
                    Ok(())
                },
                || {
                    handoff_sender
                        .send("started requested mode")
                        .expect("report start");
                    Ok(())
                },
            )
        });

        attempt_receiver
            .recv_timeout(Duration::from_secs(2))
            .expect("worker attempts the shared lock");
        assert!(matches!(
            handoff_receiver.try_recv(),
            Err(std::sync::mpsc::TryRecvError::Empty)
        ));
        drop(start_guard);
        assert_eq!(
            handoff_receiver
                .recv_timeout(Duration::from_secs(2))
                .unwrap(),
            "stopped other mode"
        );
        assert_eq!(
            handoff_receiver
                .recv_timeout(Duration::from_secs(2))
                .unwrap(),
            "started requested mode"
        );
        worker
            .join()
            .expect("handoff worker joins")
            .expect("handoff succeeds");
    }

    #[test]
    fn macos_dictation_requires_version_26_or_newer() {
        assert!(!macos_version_supports_dictation("25.7.6"));
        assert!(macos_version_supports_dictation("26.0"));
        assert!(macos_version_supports_dictation("26.1.2"));
        assert!(!macos_version_supports_dictation("26.beta"));
        assert!(!macos_version_supports_dictation(""));
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn whisper_preference_falls_back_to_apple_until_model_is_verified() {
        assert_eq!(
            select_engine("whisper", false),
            (DictationEngine::Apple, true)
        );
        assert_eq!(
            select_engine("whisper", true),
            (DictationEngine::Whisper, false)
        );
        assert_eq!(
            select_engine("apple", true),
            (DictationEngine::Apple, false)
        );
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn minus_60_dbfs_recording_skips_whisper_transcription() {
        let directory = TestDirectory::new();
        let wav_path = directory.path.join("quiet.wav");
        fs::write(&wav_path, sine_wav(-60.0)).expect("quiet WAV is written");
        assert!(wav_max_window_rms_dbfs(&wav_path).expect("quiet WAV is measured") < -50.0);

        let cancelled = AtomicBool::new(false);
        let mut whisper_called = false;
        let result = transcribe_recording_if_audible(&wav_path, &cancelled, || {
            whisper_called = true;
            Ok(Some("unexpected transcription".to_owned()))
        })
        .expect("quiet recording is skipped");

        assert_eq!(result, None);
        assert!(!whisper_called);
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn minus_55_dbfs_live_speech_reaches_whisper_while_dictation_keeps_its_gate() {
        let directory = TestDirectory::new();
        let wav_path = directory.path.join("quiet-live-speech.wav");
        fs::write(&wav_path, sine_wav(-55.0)).expect("quiet live speech WAV is written");
        assert!(wav_max_window_rms_dbfs(&wav_path).expect("live speech WAV is measured") < -50.0);

        let cancelled = AtomicBool::new(false);
        let mut live_whisper_called = false;
        let live_result = transcribe_live_recording(&cancelled, || {
            live_whisper_called = true;
            Ok(Some("quiet live speech".to_owned()))
        })
        .expect("live speech reaches Whisper");
        assert_eq!(live_result.as_deref(), Some("quiet live speech"));
        assert!(live_whisper_called);

        let mut dictation_whisper_called = false;
        let dictation_result = transcribe_recording_if_audible(&wav_path, &cancelled, || {
            dictation_whisper_called = true;
            Ok(Some("below the dictation threshold".to_owned()))
        })
        .expect("quiet dictation recording is skipped");
        assert_eq!(dictation_result, None);
        assert!(!dictation_whisper_called);
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn live_whisper_passes_transcripts_to_the_shared_final_filter() {
        let cancelled = AtomicBool::new(false);
        for transcription in ["", " \n\t", "...?!—", " ,"] {
            let result =
                transcribe_live_recording(&cancelled, || Ok(Some(transcription.to_owned())))
                    .expect("live transcription is returned for the shared final filter");
            assert_eq!(result.as_deref(), Some(transcription));
        }
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn minus_40_dbfs_recording_reaches_the_fake_whisper_cli() {
        let directory = TestDirectory::new();
        let wav_path = directory.path.join("quiet-speech.wav");
        let cli_path = directory.path.join("whisper-cli");
        let model_path = directory.path.join("model.bin");
        fs::write(&wav_path, sine_wav(-40.0)).expect("speech WAV is written");
        fs::write(
            &cli_path,
            "#!/bin/sh\nprintf '%s\\n' 'low volume transcription'\n",
        )
        .expect("fake Whisper CLI is written");
        use std::os::unix::fs::PermissionsExt;
        fs::set_permissions(&cli_path, fs::Permissions::from_mode(0o755))
            .expect("fake Whisper CLI is executable");
        assert!(wav_max_window_rms_dbfs(&wav_path).expect("speech WAV is measured") >= -50.0);

        let cancelled = AtomicBool::new(false);
        let manager = WhisperManager::default();
        let result = transcribe_recording_if_audible(&wav_path, &cancelled, || {
            manager.transcribe_wav(
                &cli_path,
                &wav_path,
                &model_path,
                "tr-TR",
                Arc::new(AtomicBool::new(false)),
                WhisperChildProcesses::default(),
            )
        })
        .expect("audible recording reaches Whisper")
        .expect("fake Whisper CLI returns a transcript");

        assert_eq!(result, "low volume transcription");
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn shutdown_kills_and_reaps_a_running_whisper_cli() {
        const CLI_START_TIMEOUT: Duration = Duration::from_secs(3);
        const MAX_SHUTDOWN_TIME: Duration = Duration::from_secs(1);
        const DESCENDANT_EXIT_TIMEOUT: Duration = Duration::from_secs(1);
        let directory = TestDirectory::new();
        let cli_path = directory.path.join("whisper-cli");
        let pid_path = directory.path.join("whisper-cli.pid");
        fs::write(
            &cli_path,
            format!(
                "#!/bin/sh\n/bin/sleep 30 &\nprintf '%s %s' \"$$\" \"$!\" > '{}'\nwait\n",
                pid_path.display()
            ),
        )
        .expect("fake long-running Whisper CLI is written");
        use std::os::unix::fs::PermissionsExt;
        fs::set_permissions(&cli_path, fs::Permissions::from_mode(0o755))
            .expect("fake Whisper CLI is executable");

        let cancelled = Arc::new(AtomicBool::new(false));
        let whisper_children = WhisperChildProcesses::default();
        let state = DictationState::default();
        state
            .processing
            .lock()
            .expect("processing sessions lock is available")
            .insert(
                "shutdown-test".to_owned(),
                ProcessingDictationSession {
                    window_label: "main".to_owned(),
                    cancelled: Arc::clone(&cancelled),
                    whisper_children: whisper_children.clone(),
                },
            );

        let worker_children = whisper_children.clone();
        let worker_cancelled = Arc::clone(&cancelled);
        let worker_cli = cli_path.clone();
        let worker = thread::spawn(move || {
            WhisperManager::default().transcribe_wav(
                &worker_cli,
                PathBuf::from("unused.wav").as_path(),
                PathBuf::from("unused-model.bin").as_path(),
                "tr-TR",
                worker_cancelled,
                worker_children,
            )
        });

        let started = Instant::now();
        while !pid_path.exists() && started.elapsed() < CLI_START_TIMEOUT {
            thread::sleep(Duration::from_millis(10));
        }
        let pids = fs::read_to_string(&pid_path)
            .expect("fake Whisper CLI writes its PID")
            .split_whitespace()
            .map(|pid| pid.parse::<u32>().expect("fake Whisper CLI PID is numeric"))
            .collect::<Vec<_>>();
        assert_eq!(pids.len(), 2);
        let [cli_pid, descendant_pid] = pids.as_slice() else {
            unreachable!("fake Whisper CLI writes both PIDs");
        };

        let shutdown_started = Instant::now();
        state.shutdown();
        assert!(shutdown_started.elapsed() < MAX_SHUTDOWN_TIME);
        let descendant_stopped = wait_for_process_exit(*descendant_pid, DESCENDANT_EXIT_TIMEOUT);
        if process_is_alive(*cli_pid) {
            terminate_test_process(*cli_pid);
        }
        if !descendant_stopped {
            terminate_test_process(*descendant_pid);
        }
        assert_eq!(
            worker.join().expect("transcription worker joins").unwrap(),
            None
        );
        assert!(
            !process_is_alive(*cli_pid),
            "Whisper CLI PID {cli_pid} is still alive"
        );
        assert!(
            descendant_stopped,
            "Whisper CLI descendant PID {descendant_pid} is still alive"
        );
    }

    #[cfg(target_os = "macos")]
    fn process_is_alive(pid: u32) -> bool {
        extern "C" {
            fn kill(pid: i32, signal: i32) -> i32;
        }
        unsafe { kill(pid as i32, 0) == 0 }
    }

    #[cfg(target_os = "macos")]
    fn terminate_test_process(pid: u32) {
        const SIGKILL: i32 = 9;
        extern "C" {
            fn kill(pid: i32, signal: i32) -> i32;
        }
        unsafe {
            kill(pid as i32, SIGKILL);
        }
    }

    #[cfg(target_os = "macos")]
    fn wait_for_process_exit(pid: u32, timeout: Duration) -> bool {
        let started = Instant::now();
        while process_is_alive(pid) && started.elapsed() < timeout {
            thread::sleep(Duration::from_millis(10));
        }
        !process_is_alive(pid)
    }

    #[cfg(target_os = "macos")]
    static NEXT_TEST_DIRECTORY_ID: AtomicU64 = AtomicU64::new(1);

    #[cfg(target_os = "macos")]
    struct TestDirectory {
        path: PathBuf,
    }

    #[cfg(target_os = "macos")]
    impl TestDirectory {
        fn new() -> Self {
            let id = NEXT_TEST_DIRECTORY_ID.fetch_add(1, Ordering::Relaxed);
            let path = std::env::temp_dir()
                .join(format!("amadeus-voice-test-{}-{id}", std::process::id()));
            fs::create_dir_all(&path).expect("test directory is created");
            Self { path }
        }
    }

    #[cfg(target_os = "macos")]
    impl Drop for TestDirectory {
        fn drop(&mut self) {
            let _ = fs::remove_dir_all(&self.path);
        }
    }

    #[cfg(target_os = "macos")]
    fn sine_wav(dbfs: f64) -> Vec<u8> {
        const SAMPLE_RATE: u32 = 16_000;
        const CHANNELS: u16 = 1;
        const BITS_PER_SAMPLE: u16 = 16;
        const SINE_FREQUENCY_HZ: f64 = 1_000.0;
        const DURATION_SECONDS: f64 = 0.15;
        const PCM_FORMAT: u16 = 1;
        let sample_count = (f64::from(SAMPLE_RATE) * DURATION_SECONDS) as usize;
        let peak = 32767.0 * 10.0_f64.powf(dbfs / 20.0);
        let mut samples = Vec::with_capacity(sample_count * 2);
        for index in 0..sample_count {
            let phase =
                std::f64::consts::TAU * SINE_FREQUENCY_HZ * index as f64 / f64::from(SAMPLE_RATE);
            let sample = (peak * phase.sin()).round() as i16;
            samples.extend_from_slice(&sample.to_le_bytes());
        }

        let data_size = samples.len() as u32;
        let byte_rate = SAMPLE_RATE * u32::from(CHANNELS) * u32::from(BITS_PER_SAMPLE) / 8;
        let block_align = CHANNELS * BITS_PER_SAMPLE / 8;
        let mut wav = Vec::with_capacity(44 + samples.len());
        wav.extend_from_slice(b"RIFF");
        wav.extend_from_slice(&(36 + data_size).to_le_bytes());
        wav.extend_from_slice(b"WAVEfmt ");
        wav.extend_from_slice(&16_u32.to_le_bytes());
        wav.extend_from_slice(&PCM_FORMAT.to_le_bytes());
        wav.extend_from_slice(&CHANNELS.to_le_bytes());
        wav.extend_from_slice(&SAMPLE_RATE.to_le_bytes());
        wav.extend_from_slice(&byte_rate.to_le_bytes());
        wav.extend_from_slice(&block_align.to_le_bytes());
        wav.extend_from_slice(&BITS_PER_SAMPLE.to_le_bytes());
        wav.extend_from_slice(b"data");
        wav.extend_from_slice(&data_size.to_le_bytes());
        wav.extend_from_slice(&samples);
        wav
    }

    #[test]
    fn cancel_for_old_session_leaves_new_active_session() {
        struct TestSession {
            id: String,
        }

        let mut active_session = Some(TestSession {
            id: "new-session".to_owned(),
        });
        let cancelled = take_matching_session(&mut active_session, "old-session", |session| {
            session.id.as_str()
        });

        assert!(cancelled.is_none());
        assert_eq!(
            active_session.as_ref().map(|session| session.id.as_str()),
            Some("new-session")
        );
    }

    #[test]
    fn closing_a_different_window_leaves_dictation_session_active() {
        struct TestSession {
            window_label: String,
        }

        let mut active_session = Some(TestSession {
            window_label: "main".to_owned(),
        });
        let closed =
            take_matching_window_session(&mut active_session, "quick-chat", |session| {
                session.window_label.as_str()
            });

        assert!(closed.is_none());
        assert_eq!(
            active_session
                .as_ref()
                .map(|session| session.window_label.as_str()),
            Some("main")
        );
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn unexpected_exit_after_a_final_emits_the_closure_event() {
        let session = test_closure_session(false, false);

        assert_eq!(
            unexpected_exit_payload(&session),
            Some(json!({
                "sessionId": "test-session",
                "error": "Dikte süreci beklenmedik şekilde kapandı"
            }))
        );
        assert_eq!(
            *session
                .finals
                .lock()
                .expect("final transcript is available"),
            vec!["son parca"]
        );
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn expected_stop_does_not_emit_a_closure_event() {
        let session = test_closure_session(true, false);

        assert_eq!(unexpected_exit_payload(&session), None);
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn helper_error_and_exit_delete_unclaimed_whisper_recording() {
        let directory = TestDirectory::new();
        let recording_path = directory.path.join("123-4.wav");
        fs::write(&recording_path, b"partial recording").expect("partial WAV is written");
        let mut session = test_closure_session(false, true);
        session.engine = DictationEngine::Whisper;
        session.record_path = Some(recording_path.clone());

        assert_eq!(unexpected_exit_payload(&session), None);
        cleanup_recording_after_helper_exit(&session);

        assert!(!recording_path.exists());
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn helper_exit_keeps_recording_claimed_for_stop_transcription() {
        let directory = TestDirectory::new();
        let recording_path = directory.path.join("123-5.wav");
        fs::write(&recording_path, b"recording for transcription").expect("WAV is written");
        let mut session = test_closure_session(false, false);
        session.engine = DictationEngine::Whisper;
        session.record_path = Some(recording_path.clone());
        session.transcription_claimed.store(true, Ordering::Release);

        cleanup_recording_after_helper_exit(&session);

        assert!(recording_path.exists());
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn startup_cleanup_removes_only_old_files_with_recording_names() {
        let directory = TestDirectory::new();
        let stale_matching = directory.path.join("123-6.wav");
        let recent_matching = directory.path.join("123-7.wav");
        let stale_unmatched = directory.path.join("recording-123-8.wav");
        let stale_uppercase_extension = directory.path.join("123-9.WAV");
        let stale_extra_component = directory.path.join("123-10-extra.wav");
        for path in [
            &stale_matching,
            &recent_matching,
            &stale_unmatched,
            &stale_uppercase_extension,
            &stale_extra_component,
        ] {
            fs::write(path, b"recording").expect("test recording is written");
        }
        let now = std::time::SystemTime::now();
        let stale_time = now
            .checked_sub(RECORDING_RETENTION + Duration::from_secs(60))
            .expect("old timestamp is valid");
        let recent_time = now
            .checked_sub(Duration::from_secs(30))
            .expect("recent timestamp is valid");
        set_modified_time(&stale_matching, stale_time);
        set_modified_time(&recent_matching, recent_time);
        set_modified_time(&stale_unmatched, stale_time);
        set_modified_time(&stale_uppercase_extension, stale_time);
        set_modified_time(&stale_extra_component, stale_time);

        assert_eq!(
            cleanup_stale_recordings_at(&directory.path, now).expect("startup scan succeeds"),
            1
        );
        assert!(!stale_matching.exists());
        assert!(recent_matching.exists());
        assert!(stale_unmatched.exists());
        assert!(stale_uppercase_extension.exists());
        assert!(stale_extra_component.exists());
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn startup_cleanup_removes_stale_live_session_directories() {
        let directory = TestDirectory::new();
        let stale = directory.path.join("live-123-6");
        let recent = directory.path.join("live-123-7");
        let invalid = directory.path.join("live-session");
        for path in [&stale, &recent, &invalid] {
            fs::create_dir(path).expect("live test directory is created");
            fs::write(path.join("utterance.wav"), b"recording").expect("utterance is written");
        }
        let now = std::time::SystemTime::now();
        let stale_time = now
            .checked_sub(RECORDING_RETENTION + Duration::from_secs(60))
            .expect("old timestamp is valid");
        set_directory_modified_time(&stale, stale_time);

        assert_eq!(
            cleanup_stale_recordings_at(&directory.path, now).expect("cleanup succeeds"),
            1
        );
        assert!(!stale.exists());
        assert!(recent.exists());
        assert!(invalid.exists());
    }

    #[cfg(target_os = "macos")]
    fn set_modified_time(path: &std::path::Path, modified: std::time::SystemTime) {
        fs::File::options()
            .write(true)
            .open(path)
            .and_then(|file| file.set_times(FileTimes::new().set_modified(modified)))
            .expect("test modification time is set");
    }

    #[cfg(target_os = "macos")]
    fn set_directory_modified_time(path: &std::path::Path, modified: std::time::SystemTime) {
        fs::File::options()
            .read(true)
            .open(path)
            .and_then(|file| file.set_times(FileTimes::new().set_modified(modified)))
            .expect("directory modification time is set");
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn unexpected_eof_keeps_final_text_for_a_later_stop() {
        let session = Arc::new(test_closure_session(false, false));
        let state = DictationState {
            active: Arc::new(Mutex::new(Some(Arc::clone(&session)))),
            recently_closed: Arc::new(Mutex::new(VecDeque::new())),
            ..DictationState::default()
        };

        mark_stdout_finished(&session);
        clear_active_session(&state.active, &state.recently_closed, &session);
        let result = state
            .stop_active(&session.id, &WhisperManager::default())
            .expect("stop returns the unexpected EOF result");

        assert_eq!(result.finals, vec!["son parca"]);
        assert!(result.incomplete);
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn stop_after_eof_before_reader_cleanup_keeps_final_text() {
        let session = Arc::new(test_closure_session(false, false));
        let state = DictationState {
            active: Arc::new(Mutex::new(Some(Arc::clone(&session)))),
            recently_closed: Arc::new(Mutex::new(VecDeque::new())),
            ..DictationState::default()
        };

        mark_stdout_finished(&session);
        let result = state
            .stop_active(&session.id, &WhisperManager::default())
            .expect("stop observes stdout EOF before the reader retires it");

        assert_eq!(result.finals, vec!["son parca"]);
        assert!(result.incomplete);
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn stop_for_an_unknown_session_is_incomplete_and_empty() {
        let state = DictationState::default();

        let result = state
            .stop_active("unknown-session", &WhisperManager::default())
            .expect("unknown session returns a conservative stop result");

        assert!(result.finals.is_empty());
        assert!(result.incomplete);
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn helper_error_does_not_emit_a_second_closure_event() {
        let session = test_closure_session(false, true);

        assert_eq!(unexpected_exit_payload(&session), None);
    }

    #[cfg(target_os = "macos")]
    fn test_closure_session(expected_exit: bool, helper_reported_error: bool) -> DictationSession {
        DictationSession {
            id: "test-session".to_owned(),
            window_label: "main".to_owned(),
            app: None,
            engine: DictationEngine::Apple,
            locale: "tr-TR".to_owned(),
            model_path: None,
            record_path: None,
            child: Mutex::new(None),
            exit_status: Mutex::new(None),
            stdin: Mutex::new(None),
            stdout_finished: (Mutex::new(false), Condvar::new()),
            finals: Mutex::new(vec!["son parca".to_owned()]),
            expected_exit: std::sync::atomic::AtomicBool::new(expected_exit),
            helper_reported_error: std::sync::atomic::AtomicBool::new(helper_reported_error),
            helper_reported_incomplete: std::sync::atomic::AtomicBool::new(false),
            recording_confirmed: AtomicBool::new(false),
            transcription_claimed: AtomicBool::new(false),
            cancelled: Arc::new(AtomicBool::new(false)),
            whisper_children: WhisperChildProcesses::default(),
            _whisper_session: None,
        }
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn stop_collects_a_final_emitted_after_an_earlier_final() {
        let child = Command::new("/bin/sh")
            .args([
                "-c",
                "IFS= read -r command; if [ \"$command\" = stop ]; then printf '%s\\n' '{\"text\":\"son parca\",\"final\":true}'; fi",
            ])
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .spawn()
            .expect("fake dictate helper starts");
        let session = test_session(child, vec!["ilk parca".to_owned()]);

        let result = stop_session(session).expect("stop waits for helper output");

        assert_eq!(result.finals, vec!["ilk parca", "son parca"]);
        assert!(!result.incomplete);
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn stop_result_is_complete_only_when_every_condition_succeeds() {
        let successful_stop = StopResultConditions {
            stop_requested: true,
            helper_exit_succeeded: true,
            stdout_finished: true,
            ..StopResultConditions::default()
        };
        let cases = [
            ("successful stop", successful_stop, false),
            (
                "stop command not sent",
                StopResultConditions {
                    stop_requested: false,
                    ..successful_stop
                },
                true,
            ),
            (
                "timeout",
                StopResultConditions {
                    timed_out: true,
                    ..successful_stop
                },
                true,
            ),
            (
                "nonzero or unknown exit status",
                StopResultConditions {
                    helper_exit_succeeded: false,
                    ..successful_stop
                },
                true,
            ),
            (
                "stdout has not reached EOF",
                StopResultConditions {
                    stdout_finished: false,
                    ..successful_stop
                },
                true,
            ),
            (
                "helper reported an error",
                StopResultConditions {
                    helper_reported_error: true,
                    ..successful_stop
                },
                true,
            ),
            (
                "helper reported incomplete output",
                StopResultConditions {
                    helper_reported_incomplete: true,
                    ..successful_stop
                },
                true,
            ),
            (
                "recording file was not closed",
                StopResultConditions {
                    recording_requested: true,
                    ..successful_stop
                },
                true,
            ),
            (
                "recording file was closed",
                StopResultConditions {
                    recording_requested: true,
                    recording_confirmed: true,
                    ..successful_stop
                },
                false,
            ),
        ];

        for (case, conditions, expected_incomplete) in cases {
            assert_eq!(
                stop_result_is_incomplete(conditions),
                expected_incomplete,
                "{case}"
            );
        }
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn stop_marks_zero_exit_output_incomplete_after_helper_error() {
        let child = Command::new("/bin/sh")
            .args([
                "-c",
                "IFS= read -r command; if [ \"$command\" = stop ]; then printf '%s\\n' '{\"error\":\"helper failed\"}'; exit 0; fi",
            ])
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .spawn()
            .expect("fake dictate helper starts");
        let session = test_session(child, Vec::new());

        let result = stop_session(session).expect("stop waits for helper output");

        assert!(result.incomplete);
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn stop_marks_output_incomplete_after_nonzero_helper_exit() {
        let child = Command::new("/bin/sh")
            .args([
                "-c",
                "IFS= read -r command; if [ \"$command\" = stop ]; then printf '%s\\n' '{\"text\":\"son parca\",\"final\":true}'; exit 7; fi",
            ])
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .spawn()
            .expect("fake dictate helper starts");
        let session = test_session(child, Vec::new());

        let result = stop_session(session).expect("stop waits for helper output");

        assert_eq!(result.finals, vec!["son parca"]);
        assert!(result.incomplete);
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn stop_marks_helper_reported_incomplete_output_incomplete() {
        let child = Command::new("/bin/sh")
            .args([
                "-c",
                "IFS= read -r command; if [ \"$command\" = stop ]; then printf '%s\\n' '{\"incomplete\":true}'; fi",
            ])
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .spawn()
            .expect("fake dictate helper starts");
        let session = test_session(child, Vec::new());

        let result = stop_session(session).expect("stop waits for helper output");

        assert!(result.incomplete);
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn stop_marks_output_incomplete_after_timeout_kill_even_when_stdout_drains() {
        let child = Command::new("/bin/sh")
            .args(["-c", "IFS= read -r command; exec /bin/sleep 5"])
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .spawn()
            .expect("fake dictate helper starts");
        let session = test_session_with_reader_delay(child, Vec::new(), Duration::from_millis(50));
        let session_for_eof_assertion = Arc::clone(&session);

        let result =
            stop_session_with_timeout(session, Duration::from_millis(50), Duration::from_secs(1))
                .expect("timed-out helper returns collected output status");

        assert!(
            *session_for_eof_assertion
                .stdout_finished
                .0
                .lock()
                .expect("stdout completion lock is available"),
            "stdout reader should reach EOF after the helper is killed"
        );
        assert!(result.incomplete);
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn stop_returns_an_error_without_deadlocking_when_helper_has_exited() {
        let child = Command::new("/bin/sh")
            .args(["-c", "exit 0"])
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .spawn()
            .expect("fake dictate helper starts");
        let session = test_session(child, Vec::new());
        wait_for_child_exit(&session);

        let (sender, receiver) = mpsc::channel();
        thread::spawn(move || {
            let _ = sender.send(stop_session(session));
        });

        let result = receiver
            .recv_timeout(Duration::from_secs(2))
            .expect("stop should return after a broken pipe");
        assert!(
            result.is_err(),
            "closed helper stdin should return an error"
        );
    }

    #[cfg(target_os = "macos")]
    fn test_session(child: Child, initial_finals: Vec<String>) -> Arc<DictationSession> {
        test_session_with_reader_delay(child, initial_finals, Duration::ZERO)
    }

    #[cfg(target_os = "macos")]
    fn test_session_with_reader_delay(
        mut child: Child,
        initial_finals: Vec<String>,
        reader_eof_delay: Duration,
    ) -> Arc<DictationSession> {
        let stdout = child.stdout.take().expect("fake helper stdout is piped");
        let stdin = child.stdin.take().expect("fake helper stdin is piped");
        let session = Arc::new(DictationSession {
            id: "test-session".to_owned(),
            window_label: "main".to_owned(),
            app: None,
            engine: DictationEngine::Apple,
            locale: "tr-TR".to_owned(),
            model_path: None,
            record_path: None,
            child: Mutex::new(Some(child)),
            exit_status: Mutex::new(None),
            stdin: Mutex::new(Some(stdin)),
            stdout_finished: (Mutex::new(false), Condvar::new()),
            finals: Mutex::new(initial_finals),
            expected_exit: std::sync::atomic::AtomicBool::new(false),
            helper_reported_error: std::sync::atomic::AtomicBool::new(false),
            helper_reported_incomplete: std::sync::atomic::AtomicBool::new(false),
            recording_confirmed: AtomicBool::new(false),
            transcription_claimed: AtomicBool::new(false),
            cancelled: Arc::new(AtomicBool::new(false)),
            whisper_children: WhisperChildProcesses::default(),
            _whisper_session: None,
        });
        let reader_session = Arc::clone(&session);
        thread::spawn(move || {
            for line in BufReader::new(stdout).lines() {
                let Ok(line) = line else {
                    break;
                };
                if let Ok(payload) = dictation_event_payload(&line, &reader_session.id) {
                    record_incomplete(&reader_session, &payload);
                    if session_matches_event(&payload, &reader_session.id) {
                        if payload.get("error").is_some() {
                            reader_session
                                .helper_reported_error
                                .store(true, std::sync::atomic::Ordering::Relaxed);
                        }
                        if payload.get("final").and_then(serde_json::Value::as_bool) == Some(true) {
                            record_final(
                                &reader_session,
                                payload.get("text").and_then(serde_json::Value::as_str),
                            );
                        }
                    }
                }
            }
            thread::sleep(reader_eof_delay);
            mark_stdout_finished(&reader_session);
        });
        session
    }

    #[cfg(target_os = "macos")]
    fn wait_for_child_exit(session: &DictationSession) {
        let deadline = Instant::now() + Duration::from_secs(2);
        loop {
            let mut child = session.child.lock().expect("child lock is available");
            let exited = child
                .as_mut()
                .expect("fake helper remains attached")
                .try_wait()
                .expect("fake helper status is readable")
                .is_some();
            drop(child);
            if exited {
                return;
            }
            assert!(
                Instant::now() < deadline,
                "fake helper should exit promptly"
            );
            thread::sleep(Duration::from_millis(10));
        }
    }
}
