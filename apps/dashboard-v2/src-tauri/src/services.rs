use crate::api::{ApiState, Service, DEFAULT_BACKEND_URL, DEFAULT_GATEWAY_URL};
use crate::bundled::{Runtime, Tokens};
use std::path::{Path, PathBuf};
const MANAGE_SERVICES_ENV: &str = "AMADEUS_V2_MANAGE_SERVICES";
const REPO_DIR_ENV: &str = "AMADEUS_REPO_DIR";
/// Tells the gateway which app is its own: bots may not reach its data or window.
const APP_ID_ENV: &str = "AMADEUS_APP_BUNDLE_ID";
const BACKEND_LAUNCHER: &str = "deploy/local/amadeus-backend-launcher.zsh";
const GATEWAY_LAUNCHER: &str = "deploy/local/amadeus-gateway-launcher.zsh";
const BACKEND_READY_PATH: &str = "/auth/status";
const GATEWAY_READY_PATH: &str = "/v1/agents";
const BACKEND_READY_EVENT: &str = "backend-ready";
const GATEWAY_READY_EVENT: &str = "gateway-ready";
use std::{
    process::{Child, Command, Stdio},
    sync::{Arc, Mutex, MutexGuard, OnceLock},
    thread,
    time::{Duration, Instant},
};
use tauri::{Emitter, Manager};
/// Reads of the credential store while nobody has signed in yet.
const DEVICE_POLL_INTERVAL: Duration = Duration::from_millis(500);
const REQUEST_TIMEOUT: Duration = Duration::from_secs(1);
/// A service on this computer accepts at once. Windows tries a closed port again
/// for two seconds before it says so, and every start asks closed ports first.
const CONNECT_TIMEOUT: Duration = Duration::from_millis(200);
const READY_POLL_INTERVAL: Duration = Duration::from_millis(100);
const SHUTDOWN_WAIT: Duration = Duration::from_secs(2);
const SHUTDOWN_POLL_INTERVAL: Duration = Duration::from_millis(50);

static APP_ID: OnceLock<String> = OnceLock::new();

/// Where this build's services come from.
#[derive(Clone)]
enum Source {
    /// The source checkout, through its launcher scripts (macOS).
    Checkout(PathBuf),
    /// The package itself.
    Package(Runtime),
}

impl Source {
    fn of(app: &tauri::AppHandle) -> Option<Self> {
        APP_ID.get_or_init(|| app.config().identifier.clone());
        if cfg!(feature = "standalone") {
            let resources = app.path().resource_dir().ok()?;
            let home = crate::terminal::home_dir()?;
            return Some(Self::Package(Runtime::new(&resources, &home)));
        }
        cfg!(target_os = "macos").then(|| Self::Checkout(configured_repo_root()))
    }

    fn command(&self, service: LocalService, tokens: Option<&Tokens>) -> Result<Command, String> {
        let mut command = self.plain_command(service, tokens)?;
        if let Some(id) = APP_ID.get() {
            command.env(APP_ID_ENV, id);
        }
        Ok(command)
    }

    fn plain_command(
        &self,
        service: LocalService,
        tokens: Option<&Tokens>,
    ) -> Result<Command, String> {
        match self {
            Self::Checkout(repo_root) => {
                let launcher = service.launcher(repo_root);
                if !launcher.is_file() {
                    return Err("başlatıcı bulunamadı".into());
                }
                let mut command = Command::new(launcher);
                command
                    .stdin(Stdio::null())
                    .stdout(Stdio::null())
                    .stderr(Stdio::null());
                Ok(command)
            }
            Self::Package(runtime) => {
                let tokens = tokens.ok_or("anahtar okunamadı")?;
                match service {
                    LocalService::Backend => runtime.backend(tokens),
                    LocalService::Gateway => runtime.gateway(tokens),
                }
                .map_err(|error| error.to_string())
            }
        }
    }

    fn log_hint(&self, service: LocalService) -> String {
        match self {
            Self::Checkout(_) => service.log_hint().into(),
            Self::Package(runtime) => runtime
                .log_file(&service.label().to_lowercase())
                .display()
                .to_string(),
        }
    }
}

#[derive(Clone, Default)]
pub(crate) struct ServiceManager {
    children: Arc<Mutex<ManagedChildren>>,
}
#[derive(Default)]
struct ManagedChildren {
    backend: Option<Child>,
    gateway: Option<Child>,
    shutting_down: bool,
}
#[derive(Clone, Copy)]
enum LocalService {
    Backend,
    Gateway,
}
impl LocalService {
    fn label(self) -> &'static str {
        match self {
            Self::Backend => "Backend",
            Self::Gateway => "Gateway",
        }
    }
    fn launcher(self, repo_root: &Path) -> PathBuf {
        match self {
            Self::Backend => repo_root.join(BACKEND_LAUNCHER),
            Self::Gateway => repo_root.join(GATEWAY_LAUNCHER),
        }
    }

    fn log_hint(self) -> &'static str {
        match self {
            Self::Backend => "~/Library/Application Support/@amadeus/backend/stderr.log",
            Self::Gateway => "~/Library/Application Support/@amadeus/gateway/stderr.log",
        }
    }

    fn early_exit_message(self, status: impl std::fmt::Display, log: &str) -> String {
        format!(
            "{} başlatıcısı erken sonlandı (çıkış durumu: {status}); günlük için: {log}",
            self.label()
        )
    }
}

impl ServiceManager {
    // A running child snapshots its backend credential at startup. Replace only
    // a gateway owned by this app after a revoked device has been re-enrolled.
    pub(crate) async fn gateway_credential_changed(
        &self,
        app: &tauri::AppHandle,
        gateway_url: &str,
    ) {
        {
            // First, so that a child taken out below is always stopped and replaced.
            let Some(source) = Source::of(app) else {
                return;
            };
            let child = {
                let mut children = self.lock_children();
                if children.shutting_down {
                    return;
                }
                children.gateway.take()
            };
            if child.is_some() {
                crate::own_services::set_open(gateway_url, false);
            }
            restart_owned_gateway(
                child,
                |child| async move {
                    let _ = tokio::task::spawn_blocking(move || stop_child(child, "Gateway")).await;
                },
                || async {
                    let client = match readiness_client() {
                        Ok(client) => client,
                        Err(error) => {
                            eprintln!("Servis denetleyicisi kurulamadı: {error}");
                            return;
                        }
                    };
                    self.launch_gateway_and_wait(
                        app,
                        &client,
                        gateway_url,
                        &source,
                    )
                    .await;
                },
            )
            .await;
        }
    }
    pub(crate) async fn ensure_running(
        &self,
        app: tauri::AppHandle,
        backend_url: String,
        gateway_url: String,
    ) {
        self.start_local(app, backend_url, gateway_url).await;
    }

    pub(crate) fn shutdown(&self) {
        {
            let (gateway, backend) = {
                let mut children = self.lock_children();
                children.shutting_down = true;
                (children.gateway.take(), children.backend.take())
            };

            if let Some(child) = gateway {
                stop_child(child, LocalService::Gateway.label());
            }
            if let Some(child) = backend {
                stop_child(child, LocalService::Backend.label());
            }
        }
    }
    async fn start_local(
        &self,
        app: tauri::AppHandle,
        backend_url: String,
        gateway_url: String,
    ) {
        if services_are_disabled() {
            return;
        }

        let client = match readiness_client() {
            Ok(client) => client,
            Err(error) => {
                eprintln!("Servis denetleyicisi kurulamadı: {error}");
                return;
            }
        };
        let Some(source) = Source::of(&app) else {
            // A development build away from macOS: start the services by hand.
            return;
        };

        let should_start_backend = should_auto_start(Service::Backend, &backend_url);
        if !should_start_backend {
            eprintln!(
                "AMADEUS_BACKEND_URL varsayılandan farklı; backend ve gateway otomatik başlatma atlandı"
            );
        }

        let should_start_gateway = should_auto_start_gateway(&backend_url, &gateway_url);
        if should_start_backend && !should_auto_start(Service::Gateway, &gateway_url) {
            eprintln!(
                "AMADEUS_GATEWAY_URL varsayılandan farklı; gateway otomatik başlatma atlandı"
            );
        }

        if let (Source::Package(runtime), true) = (&source, should_start_gateway) {
            let runtime = runtime.clone();
            let _ = tokio::task::spawn_blocking(move || runtime.end_leftovers()).await;
            // Whatever answers now is not this app's: it must not pass for it.
            for (service, url) in [("Backend", &backend_url), ("Gateway", &gateway_url)] {
                if response_status(&client, url, "/").await.is_some() {
                    eprintln!("{service} başlatılmadı: {url} adresini başka bir program kullanıyor");
                    return;
                }
            }
        }

        let (backend_ready, backend_wait) = self.start_backend_readiness(
            &app,
            &client,
            &backend_url,
            should_start_backend,
            &source,
        );
        let gateway_wait = self.start_gateway_readiness(
            &app,
            &client,
            &gateway_url,
            should_start_gateway,
            &source,
            backend_ready,
        );

        futures_util::future::join(
            await_readiness_watch(backend_wait, "Backend"),
            await_readiness_watch(gateway_wait, "Gateway"),
        )
        .await;
    }
    fn start_backend_readiness(
        &self,
        app: &tauri::AppHandle,
        client: &reqwest::Client,
        backend_url: &str,
        should_start: bool,
        source: &Source,
    ) -> (
        tokio::sync::watch::Receiver<bool>,
        tokio::task::JoinHandle<()>,
    ) {
        let (ready_tx, ready_rx) = tokio::sync::watch::channel(false);
        let services = self.clone();
        let app = app.clone();
        let client = client.clone();
        let backend_url = backend_url.to_owned();
        let source = source.clone();
        let wait = tokio::spawn(async move {
            if backend_is_ready(&client, &backend_url).await {
                services.service_ready(&app, LocalService::Backend, &backend_url);
                ready_tx.send_replace(true);
                return;
            }
            if !should_start {
                return;
            }
            let tokens = services.tokens(&app, &source, LocalService::Backend).await;
            if !services.launch(LocalService::Backend, &source, tokens.as_ref()) {
                return;
            }

            if services.wait_for_backend(&client, &backend_url, &source).await {
                services.service_ready(&app, LocalService::Backend, &backend_url);
                ready_tx.send_replace(true);
            }
        });
        (ready_rx, wait)
    }
    fn start_gateway_readiness(
        &self,
        app: &tauri::AppHandle,
        client: &reqwest::Client,
        gateway_url: &str,
        should_start: bool,
        source: &Source,
        backend_ready: tokio::sync::watch::Receiver<bool>,
    ) -> tokio::task::JoinHandle<()> {
        let services = self.clone();
        let app = app.clone();
        let client = client.clone();
        let gateway_url = gateway_url.to_owned();
        let source = source.clone();
        tokio::spawn(async move {
            let gateway_alive = gateway_is_alive(&client, &gateway_url).await;
            match gateway_start_decision(gateway_alive, false, should_start) {
                GatewayStartDecision::EmitReady => {
                    services.service_ready(&app, LocalService::Gateway, &gateway_url);
                    return;
                }
                GatewayStartDecision::Skip => return,
                GatewayStartDecision::WaitForBackend => {}
                GatewayStartDecision::Launch => unreachable!("backend readiness is not known yet"),
            }

            if !services.wait_for_backend_ready(backend_ready).await {
                return;
            }

            let gateway_alive = gateway_is_alive(&client, &gateway_url).await;
            match gateway_start_decision(gateway_alive, true, should_start) {
                GatewayStartDecision::EmitReady => {
                    services.service_ready(&app, LocalService::Gateway, &gateway_url);
                    return;
                }
                GatewayStartDecision::Launch => {}
                GatewayStartDecision::Skip | GatewayStartDecision::WaitForBackend => {
                    return;
                }
            }

            services
                .launch_gateway_and_wait(&app, &client, &gateway_url, &source)
                .await;
        })
    }
    /// The launcher scripts read the Keychain themselves; a package's services
    /// get their tokens from here. The gateway reads its bots only at its start,
    /// so it waits until the first sign-in has made its device token.
    async fn tokens(
        &self,
        app: &tauri::AppHandle,
        source: &Source,
        service: LocalService,
    ) -> Option<Tokens> {
        if matches!(source, Source::Checkout(_)) {
            return None;
        }
        let api = app.state::<ApiState>();
        let gateway = api.token().await?.to_owned();
        let mut backend = None;
        while matches!(service, LocalService::Gateway) && backend.is_none() {
            if self.is_shutting_down() {
                return None;
            }
            match api.auth.gateway_device_token().await {
                Ok(Some(token)) => backend = Some(token),
                Ok(None) => tokio::time::sleep(DEVICE_POLL_INTERVAL).await,
                Err(error) => {
                    eprintln!("Gateway kimlik bilgisi okunamadı: {error}");
                    return None;
                }
            }
        }
        Some(Tokens { gateway, backend })
    }
    async fn launch_gateway_and_wait(
        &self,
        app: &tauri::AppHandle,
        client: &reqwest::Client,
        gateway_url: &str,
        source: &Source,
    ) {
        let tokens = self.tokens(app, source, LocalService::Gateway).await;
        launch_and_notify_ready(
            || self.launch(LocalService::Gateway, source, tokens.as_ref()),
            self.wait_for_gateway(client, gateway_url, source),
            || self.service_ready(app, LocalService::Gateway, gateway_url),
        )
        .await;
    }
    async fn wait_for_backend_ready(
        &self,
        mut backend_ready: tokio::sync::watch::Receiver<bool>,
    ) -> bool {
        loop {
            if *backend_ready.borrow() {
                return !self.is_shutting_down();
            }
            if self.is_shutting_down() || backend_ready.changed().await.is_err() {
                return false;
            }
        }
    }
    async fn wait_for_backend(
        &self,
        client: &reqwest::Client,
        backend_url: &str,
        source: &Source,
    ) -> bool {
        let log = source.log_hint(LocalService::Backend);
        loop {
            if self.is_shutting_down() {
                return false;
            }
            if !self.launched_child_is_running(LocalService::Backend, &log) {
                return false;
            }
            if backend_is_ready(client, backend_url).await {
                return self.launched_child_is_running(LocalService::Backend, &log);
            }
            tokio::time::sleep(READY_POLL_INTERVAL).await;
        }
    }
    async fn wait_for_gateway(
        &self,
        client: &reqwest::Client,
        gateway_url: &str,
        source: &Source,
    ) -> bool {
        let log = source.log_hint(LocalService::Gateway);
        loop {
            if self.is_shutting_down() {
                return false;
            }
            if !self.launched_child_is_running(LocalService::Gateway, &log) {
                return false;
            }
            if gateway_is_alive(client, gateway_url).await {
                return self.launched_child_is_running(LocalService::Gateway, &log);
            }
            tokio::time::sleep(READY_POLL_INTERVAL).await;
        }
    }
    fn launch(&self, service: LocalService, source: &Source, tokens: Option<&Tokens>) -> bool {
        let mut children = self.lock_children();
        if children.shutting_down {
            return false;
        }
        if match service {
            LocalService::Backend => children.backend.is_some(),
            LocalService::Gateway => children.gateway.is_some(),
        } {
            return true;
        }

        let spawned = source
            .command(service, tokens)
            .and_then(|mut command| command.spawn().map_err(|error| error.to_string()));
        let child = match spawned {
            Ok(child) => child,
            Err(error) => {
                eprintln!("{} başlatılamadı: {error}", service.label());
                return false;
            }
        };

        if let Source::Package(runtime) = source {
            runtime.remember(&service.label().to_lowercase(), child.id());
        }
        match service {
            LocalService::Backend => children.backend = Some(child),
            LocalService::Gateway => children.gateway = Some(child),
        }
        true
    }
    fn launched_child_is_running(&self, service: LocalService, log: &str) -> bool {
        let mut children = self.lock_children();
        let status = match service {
            LocalService::Backend => children.backend.as_mut().map(|child| child.try_wait()),
            LocalService::Gateway => children.gateway.as_mut().map(|child| child.try_wait()),
        };

        match status {
            None | Some(Ok(None)) => true,
            Some(Ok(Some(status))) => {
                match service {
                    LocalService::Backend => children.backend = None,
                    LocalService::Gateway => children.gateway = None,
                }
                eprintln!("{}", service.early_exit_message(status, log));
                false
            }
            Some(Err(error)) => {
                eprintln!("{} süreci denetlenemedi: {error}", service.label());
                false
            }
        }
    }
    fn is_shutting_down(&self) -> bool {
        self.lock_children().shutting_down
    }
    /// Opens the service's address to the app's tokens, if the process behind it
    /// is ours, and watches that process: a port it leaves may be taken.
    fn service_ready(&self, app: &tauri::AppHandle, service: LocalService, url: &str) {
        if let Some(pid) = self.child_id(service) {
            crate::own_services::set_open(url, true);
            let services = self.clone();
            let url = url.to_owned();
            tokio::spawn(async move {
                while services.child_is_alive(service, pid) {
                    tokio::time::sleep(READY_POLL_INTERVAL).await;
                }
                // A replacement opens the address itself, once it answers.
                if services.child_id(service).is_none_or(|now| now == pid) {
                    crate::own_services::set_open(&url, false);
                }
            });
        }
        let event = match service {
            LocalService::Backend => BACKEND_READY_EVENT,
            LocalService::Gateway => GATEWAY_READY_EVENT,
        };
        self.emit_ready(app, event);
    }
    fn child_id(&self, service: LocalService) -> Option<u32> {
        let children = self.lock_children();
        match service {
            LocalService::Backend => children.backend.as_ref(),
            LocalService::Gateway => children.gateway.as_ref(),
        }
        .map(Child::id)
    }
    fn child_is_alive(&self, service: LocalService, pid: u32) -> bool {
        let mut children = self.lock_children();
        match service {
            LocalService::Backend => children.backend.as_mut(),
            LocalService::Gateway => children.gateway.as_mut(),
        }
        .is_some_and(|child| child.id() == pid && matches!(child.try_wait(), Ok(None)))
    }
    fn emit_ready(&self, app: &tauri::AppHandle, event: &'static str) {
        if self.is_shutting_down() {
            return;
        }
        if let Err(error) = app.emit(event, ()) {
            eprintln!("Servis hazır olayı yayınlanamadı ({event}): {error}");
        }
    }
    fn lock_children(&self) -> MutexGuard<'_, ManagedChildren> {
        self.children
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }
}
async fn launch_and_notify_ready(
    launch: impl FnOnce() -> bool,
    readiness: impl std::future::Future<Output = bool>,
    notify: impl FnOnce(),
) {
    if launch() && readiness.await {
        notify();
    }
}
async fn restart_owned_gateway<T, Stop, Stopped, Restart, Ready>(
    child: Option<T>,
    stop: Stop,
    restart_and_wait: Restart,
) where
    Stop: FnOnce(T) -> Stopped,
    Stopped: std::future::Future<Output = ()>,
    Restart: FnOnce() -> Ready,
    Ready: std::future::Future<Output = ()>,
{
    if let Some(child) = child {
        stop(child).await;
        restart_and_wait().await;
    }
}
fn services_are_disabled() -> bool {
    std::env::var(MANAGE_SERVICES_ENV)
        .map(|value| value.eq_ignore_ascii_case("false"))
        .unwrap_or(false)
}
fn readiness_client() -> Result<reqwest::Client, reqwest::Error> {
    reqwest::Client::builder()
        .timeout(REQUEST_TIMEOUT)
        .connect_timeout(CONNECT_TIMEOUT)
        .redirect(reqwest::redirect::Policy::none())
        .build()
}
fn configured_repo_root() -> PathBuf {
    let repo_override = std::env::var_os(REPO_DIR_ENV);
    resolve_repo_root(
        Path::new(env!("CARGO_MANIFEST_DIR")),
        repo_override.as_deref().map(Path::new),
    )
}
async fn await_readiness_watch(wait: tokio::task::JoinHandle<()>, service: &'static str) {
    if let Err(error) = wait.await {
        eprintln!("{service} hazır bekleyicisi başarısız oldu: {error}");
    }
}
async fn backend_is_ready(client: &reqwest::Client, base_url: &str) -> bool {
    let status = response_status(client, base_url, BACKEND_READY_PATH).await;
    backend_probe_is_ready(status)
}
async fn gateway_is_alive(client: &reqwest::Client, base_url: &str) -> bool {
    let status = response_status(client, base_url, GATEWAY_READY_PATH).await;
    gateway_probe_is_alive(status)
}
async fn response_status(client: &reqwest::Client, base_url: &str, path: &str) -> Option<u16> {
    let url = format!("{}{path}", base_url.trim_end_matches('/'));
    client
        .get(url)
        .send()
        .await
        .ok()
        .map(|response| response.status().as_u16())
}

fn backend_probe_is_ready(status: Option<u16>) -> bool {
    status.is_some_and(|status| (200..300).contains(&status))
}

fn gateway_probe_is_alive(status: Option<u16>) -> bool {
    status.is_some()
}

fn should_auto_start(service: Service, configured_url: &str) -> bool {
    let default_url = match service {
        Service::Backend => DEFAULT_BACKEND_URL,
        Service::Gateway => DEFAULT_GATEWAY_URL,
    };
    configured_url.trim_end_matches('/') == default_url
}

fn should_auto_start_gateway(backend_url: &str, gateway_url: &str) -> bool {
    should_auto_start(Service::Backend, backend_url)
        && should_auto_start(Service::Gateway, gateway_url)
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum GatewayStartDecision {
    EmitReady,
    Launch,
    WaitForBackend,
    Skip,
}

fn gateway_start_decision(
    gateway_alive: bool,
    backend_ready: bool,
    should_start: bool,
) -> GatewayStartDecision {
    if gateway_alive {
        GatewayStartDecision::EmitReady
    } else if !should_start {
        GatewayStartDecision::Skip
    } else if backend_ready {
        GatewayStartDecision::Launch
    } else {
        GatewayStartDecision::WaitForBackend
    }
}

fn resolve_repo_root(manifest_dir: &Path, repo_override: Option<&Path>) -> PathBuf {
    repo_override
        .filter(|path| !path.as_os_str().is_empty())
        .map(Path::to_path_buf)
        .unwrap_or_else(|| manifest_dir.join("../../.."))
}
/// A service gets to finish what it is writing.
#[cfg(unix)]
fn ask_to_stop(pid: u32) -> std::io::Result<std::process::ExitStatus> {
    let pid = pid.to_string();
    Command::new("/bin/kill")
        .args(["-TERM", pid.as_str()])
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .status()
}

/// Windows has no such signal for a process without a window: the service is
/// ended together with the commands it started.
#[cfg(windows)]
fn ask_to_stop(pid: u32) -> std::io::Result<std::process::ExitStatus> {
    taskkill(&["/PID", &pid.to_string(), "/T", "/F"])
}

#[cfg(windows)]
pub(crate) fn taskkill(args: &[&str]) -> std::io::Result<std::process::ExitStatus> {
    use std::os::windows::process::CommandExt;
    const CREATE_NO_WINDOW: u32 = 0x0800_0000;
    let system = std::env::var_os("SystemRoot").unwrap_or_else(|| "C:\\Windows".into());
    Command::new(Path::new(&system).join("System32\\taskkill.exe"))
        .args(args)
        .creation_flags(CREATE_NO_WINDOW)
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .status()
}

fn stop_child(mut child: Child, label: &str) {
    match child.try_wait() {
        Ok(Some(_)) => return,
        Ok(None) => {}
        Err(error) => {
            eprintln!("{label} süreci denetlenemedi: {error}");
            return;
        }
    }

    let signal = ask_to_stop(child.id());
    match signal {
        Ok(status) if status.success() => {}
        Ok(_) => {
            if child.try_wait().ok().flatten().is_some() {
                return;
            }
            eprintln!("{label} sürecine SIGTERM gönderilemedi");
            return;
        }
        Err(error) => {
            eprintln!("{label} sürecine SIGTERM gönderilemedi: {error}");
            return;
        }
    }

    let deadline = Instant::now() + SHUTDOWN_WAIT;
    while Instant::now() < deadline {
        match child.try_wait() {
            Ok(Some(_)) => return,
            Ok(None) => thread::sleep(SHUTDOWN_POLL_INTERVAL),
            Err(error) => {
                eprintln!("{label} süreci beklenemedi: {error}");
                return;
            }
        }
    }

    match child.try_wait() {
        Ok(Some(_)) => return,
        Ok(None) => {}
        Err(error) => eprintln!("{label} süreci denetlenemedi; zorla durdurulacak: {error}"),
    }

    if let Err(error) = child.kill() {
        eprintln!("{label} süreci SIGKILL ile durdurulamadı: {error}");
    }
    if let Err(error) = child.wait() {
        eprintln!("{label} süreci beklenemedi: {error}");
    }
}

#[cfg(test)]
mod tests {
    use super::{
        backend_probe_is_ready, gateway_probe_is_alive, gateway_start_decision, resolve_repo_root,
        should_auto_start, should_auto_start_gateway, GatewayStartDecision, LocalService,
    };
    use crate::api::{Service, DEFAULT_BACKEND_URL, DEFAULT_GATEWAY_URL};
    use std::path::{Path, PathBuf};

    #[test]
    fn backend_probe_requires_a_success_status() {
        assert_eq!(super::BACKEND_READY_PATH, "/auth/status");
        assert!(backend_probe_is_ready(Some(200)));
        assert!(backend_probe_is_ready(Some(299)));
        assert!(!backend_probe_is_ready(Some(199)));
        assert!(!backend_probe_is_ready(Some(300)));
        assert!(!backend_probe_is_ready(None));
    }

    #[test]
    fn credential_restart_waits_until_gateway_ready_and_notifies_again() {
        use std::{cell::RefCell, rc::Rc};
        let events = Rc::new(RefCell::new(vec!["gateway-ready"]));
        let runtime = tokio::runtime::Builder::new_current_thread()
            .build()
            .unwrap();
        runtime.block_on(async {
            let (ready_tx, mut ready_rx) = tokio::sync::watch::channel(false);
            let stopped_events = events.clone();
            let restarted_events = events.clone();
            let restart = super::restart_owned_gateway(
                Some("owned gateway"),
                |child| async move {
                    assert_eq!(child, "owned gateway");
                    stopped_events.borrow_mut().push("stopped");
                },
                || {
                    super::launch_and_notify_ready(
                        || {
                            restarted_events.borrow_mut().push("launched");
                            true
                        },
                        async {
                            ready_rx.changed().await.unwrap();
                            *ready_rx.borrow()
                        },
                        || restarted_events.borrow_mut().push("gateway-ready"),
                    )
                },
            );
            futures_util::pin_mut!(restart);
            assert!(futures_util::poll!(restart.as_mut()).is_pending());
            assert_eq!(*events.borrow(), ["gateway-ready", "stopped", "launched"]);
            ready_tx.send(true).unwrap();
            restart.await;
            assert_eq!(
                *events.borrow(),
                ["gateway-ready", "stopped", "launched", "gateway-ready"]
            );
        });
    }

    #[test]
    fn credential_change_does_not_restart_an_unmanaged_gateway() {
        tokio::runtime::Builder::new_current_thread()
            .build()
            .unwrap()
            .block_on(super::restart_owned_gateway(
                None::<()>,
                |_| async { panic!("must not stop an external gateway") },
                || async { panic!("must not launch or notify for an external gateway") },
            ));
    }

    #[test]
    fn gateway_ready_is_not_emitted_after_a_failed_launch_or_readiness_check() {
        let runtime = tokio::runtime::Builder::new_current_thread()
            .build()
            .unwrap();
        for (launched, ready) in [(false, true), (true, false)] {
            runtime.block_on(super::launch_and_notify_ready(
                || launched,
                async { ready },
                || panic!("gateway is not ready"),
            ));
        }
    }

    #[test]
    fn gateway_probe_accepts_http_responses_including_unauthorized() {
        assert!(gateway_probe_is_alive(Some(401)));
        assert!(gateway_probe_is_alive(Some(500)));
        assert!(!gateway_probe_is_alive(None));
    }

    #[test]
    fn auto_start_only_uses_the_launcher_for_default_urls() {
        assert!(should_auto_start(Service::Backend, DEFAULT_BACKEND_URL));
        assert!(should_auto_start(
            Service::Gateway,
            &format!("{DEFAULT_GATEWAY_URL}/")
        ));
        assert!(!should_auto_start(
            Service::Backend,
            "http://localhost:3100"
        ));
        assert!(!should_auto_start(
            Service::Gateway,
            "https://gateway.example"
        ));
    }

    #[test]
    fn gateway_auto_start_requires_default_backend_and_gateway_urls() {
        assert!(should_auto_start_gateway(
            DEFAULT_BACKEND_URL,
            DEFAULT_GATEWAY_URL
        ));
        assert!(!should_auto_start_gateway(
            "http://localhost:3100",
            DEFAULT_GATEWAY_URL
        ));
        assert!(!should_auto_start_gateway(
            DEFAULT_BACKEND_URL,
            "https://gateway.example"
        ));
    }

    #[test]
    fn gateway_start_waits_for_backend_unless_gateway_is_already_alive() {
        assert_eq!(
            gateway_start_decision(false, false, true),
            GatewayStartDecision::WaitForBackend
        );
        assert_eq!(
            gateway_start_decision(false, true, true),
            GatewayStartDecision::Launch
        );
        assert_eq!(
            gateway_start_decision(true, false, false),
            GatewayStartDecision::EmitReady
        );
        assert_eq!(
            gateway_start_decision(false, false, false),
            GatewayStartDecision::Skip
        );
    }

    #[test]
    fn launcher_exit_log_hints_point_to_each_service_log() {
        assert_eq!(
            LocalService::Backend.log_hint(),
            "~/Library/Application Support/@amadeus/backend/stderr.log"
        );
        assert_eq!(
            LocalService::Gateway.log_hint(),
            "~/Library/Application Support/@amadeus/gateway/stderr.log"
        );
    }

    #[test]
    fn launcher_exit_message_includes_status_and_log_hint() {
        assert_eq!(
            LocalService::Backend.early_exit_message("exit status: 7", LocalService::Backend.log_hint()),
            "Backend başlatıcısı erken sonlandı (çıkış durumu: exit status: 7); günlük için: ~/Library/Application Support/@amadeus/backend/stderr.log"
        );
    }

    #[test]
    fn repo_root_uses_manifest_ancestors_by_default() {
        let manifest_dir = Path::new("/repo/apps/dashboard-v2/src-tauri");
        assert_eq!(
            resolve_repo_root(manifest_dir, None),
            PathBuf::from("/repo/apps/dashboard-v2/src-tauri/../../..")
        );
    }

    #[test]
    fn repo_root_uses_a_nonempty_override() {
        let manifest_dir = Path::new("/repo/apps/dashboard-v2/src-tauri");
        let override_dir = Path::new("/custom/amadeus");
        assert_eq!(
            resolve_repo_root(manifest_dir, Some(override_dir)),
            override_dir
        );
        assert_eq!(
            resolve_repo_root(manifest_dir, Some(Path::new(""))),
            PathBuf::from("/repo/apps/dashboard-v2/src-tauri/../../..")
        );
    }
}
