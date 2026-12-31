//! The services of a self-contained package (cargo feature `standalone`): the
//! released app carries its own Node, backend and gateway and needs no checkout,
//! Homebrew or launcher script. Its folders and its ports are its own, so it
//! never meets a copy that runs from the source.
//!
//! The gateway knows ~/.amadeus as closed to the bots' commands, and
//! ~/.amadeus/secrets to their file tools as well; the backend's state goes
//! there. What a bot has to reach (skills, attachments, its work folders) lives
//! in the gateway's own folder, where the gateway guards each path by its flag.
//!
//! The package's `runtime` folder is made by scripts/release/build-runtime.mjs.
use crate::api::{DEFAULT_BACKEND_URL, DEFAULT_GATEWAY_URL};
use std::ffi::OsString;
use std::fs;
use std::io;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};

// Under the home directory.
const DATA_DIR: &str = ".amadeus/app";
const SECRETS_DIR: &str = ".amadeus/secrets/app";
const GATEWAY_DIR: &str = ".amadeus-app";
pub(crate) const GATEWAY_TOKEN_SERVICE: &str = "local.amadeus.app.gateway";
pub(crate) const GATEWAY_TOKEN_ACCOUNT: &str = "gateway";
// Names of their own, so that a leftover is told from somebody else's Node.
const NODE: &str = "amadeus-node";
const GATEWAY: &str = "amadeus-gateway";
/// A log that has grown past this is set aside at the next start.
const LOG_LIMIT: u64 = 10 * 1024 * 1024;

#[derive(Clone, Debug)]
pub(crate) struct Runtime {
    /// The package's own files; read-only.
    files: PathBuf,
    home: PathBuf,
}

pub(crate) struct Tokens {
    pub(crate) gateway: String,
    /// The device token the gateway signs in to the backend with.
    pub(crate) backend: Option<String>,
}

impl Runtime {
    pub(crate) fn new(resources: &Path, home: &Path) -> Self {
        Self {
            files: plain_path(resources).join("runtime"),
            home: home.to_path_buf(),
        }
    }

    fn data(&self) -> PathBuf {
        self.home.join(DATA_DIR)
    }

    fn gateway_data(&self) -> PathBuf {
        self.home.join(GATEWAY_DIR)
    }

    fn program(&self, name: &str) -> PathBuf {
        self.files
            .join(format!("{name}{}", std::env::consts::EXE_SUFFIX))
    }

    pub(crate) fn gateway_program(&self) -> PathBuf {
        self.program(GATEWAY)
    }

    pub(crate) fn log_file(&self, name: &str) -> PathBuf {
        self.data().join("logs").join(format!("{name}.log"))
    }

    pub(crate) fn backend(&self, tokens: &Tokens) -> io::Result<Command> {
        let mut command = self.command(NODE, "backend")?;
        command
            .arg(self.files.join("backend/dist/main.js"))
            .envs(self.backend_env())
            .env("AMADEUS_GATEWAY_TOKEN", &tokens.gateway);
        Ok(command)
    }

    pub(crate) fn gateway(&self, tokens: &Tokens) -> io::Result<Command> {
        let mut command = self.command(GATEWAY, "gateway")?;
        private_dir(&self.gateway_data())?;
        for dir in self.own_work_dirs() {
            private_dir(&dir)?;
        }
        command
            .current_dir(self.gateway_data())
            .args(self.gateway_args())
            .envs(self.gateway_features())
            .env("GIT_TERMINAL_PROMPT", "0")
            .env("AMADEUS_WORKER_WORKTREE_DIR", self.gateway_data().join("workers"))
            // A fresh installation starts with the command cage on where there is
            // one; what the person chooses in the settings wins over this.
            .env("AMADEUS_BASH_SANDBOX", "auto")
            .env("AMADEUS_GATEWAY_TOKEN", &tokens.gateway)
            .env("AMADEUS_TASKS_TOKEN", tokens.backend.as_deref().unwrap_or(""));
        // What the next start runs may not be rewritten by a bot's command.
        #[cfg(unix)]
        command.env("AMADEUS_BASH_SANDBOX_PROTECT", &self.files);
        Ok(command)
    }

    fn pid_file(&self, name: &str) -> PathBuf {
        self.data().join(format!("{name}.pid"))
    }

    /// So that the next start can end this service if this app is gone by then.
    pub(crate) fn remember(&self, name: &str, pid: u32) {
        if let Err(error) = fs::write(self.pid_file(name), pid.to_string()) {
            eprintln!("Süreç numarası yazılamadı: {error}");
        }
    }

    /// Ends the services of an earlier run that did not end with its app (it
    /// crashed, or was killed). They hold the ports, and after an update they
    /// would be the old version's. Only a process that is this package's own
    /// program is touched: the number may belong to another one by now.
    pub(crate) fn end_leftovers(&self) {
        for (name, program) in [("gateway", GATEWAY), ("backend", NODE)] {
            let file = self.pid_file(name);
            let pid = fs::read_to_string(&file).ok().and_then(|text| text.trim().parse().ok());
            if let Some(pid) = pid {
                end_process(pid, &self.program(program));
            }
            let _ = fs::remove_file(file);
        }
    }

    fn command(&self, program: &str, log: &str) -> io::Result<Command> {
        let data = self.data();
        private_dir(&data)?;
        private_dir(&data.join("logs"))?;
        let log = open_log(&self.log_file(log))?;
        let mut command = Command::new(self.program(program));
        command
            .current_dir(&data)
            .env("HOME", &self.home)
            .env("PATH", self.search_path(std::env::var_os("PATH")))
            // Of a parent this app was started from; the values here decide.
            .env_remove("AMADEUS_TASKS_TOKEN")
            .env_remove("AMADEUS_TASKS_VPS_URL")
            .env_remove("NODE_OPTIONS")
            .stdin(Stdio::null())
            .stdout(log.try_clone()?)
            .stderr(log);
        #[cfg(windows)]
        {
            use std::os::windows::process::CommandExt;
            const CREATE_NO_WINDOW: u32 = 0x0800_0000;
            command.creation_flags(CREATE_NO_WINDOW);
        }
        Ok(command)
    }

    /// An app opened from the Dock or the Start menu gets a short PATH; the
    /// claude, codex and git commands usually live in these folders.
    fn search_path(&self, inherited: Option<OsString>) -> OsString {
        let mut dirs: Vec<PathBuf> = if cfg!(windows) {
            vec![
                self.home.join(".local\\bin"),
                self.home.join("AppData\\Roaming\\npm"),
            ]
        } else {
            [".local/bin", ".npm-global/bin", ".bun/bin"]
                .iter()
                .map(|dir| self.home.join(dir))
                .chain(["/opt/homebrew/bin", "/usr/local/bin"].map(PathBuf::from))
                .collect()
        };
        let inherited = inherited.unwrap_or_default();
        for dir in std::env::split_paths(&inherited) {
            if !dir.as_os_str().is_empty() && !dirs.contains(&dir) {
                dirs.push(dir);
            }
        }
        if cfg!(unix) {
            for dir in ["/usr/bin", "/bin", "/usr/sbin", "/sbin"].map(PathBuf::from) {
                if !dirs.contains(&dir) {
                    dirs.push(dir);
                }
            }
        }
        std::env::join_paths(dirs).unwrap_or(inherited)
    }

    /// The paths of a copy that runs from the source are the defaults of the
    /// backend, so each one is named here.
    fn backend_env(&self) -> Vec<(&'static str, OsString)> {
        let data = self.data();
        let secrets = self.home.join(SECRETS_DIR);
        vec![
            ("NODE_ENV", "production".into()),
            ("PORT", port(DEFAULT_BACKEND_URL).into()),
            ("AMADEUS_BIND_HOST", "127.0.0.1".into()),
            ("AMADEUS_GATEWAY_URL", DEFAULT_GATEWAY_URL.into()),
            ("AMADEUS_DATA_DIR", data.clone().into()),
            ("AMADEUS_DASHBOARD_DB_PATH", data.join("dashboard.db").into()),
            ("AMADEUS_PROJECT_SOURCES_DIR", data.join("project-sources").into()),
            ("AMADEUS_LOCAL_OWNER_KEY_PATH", owner_key_path(&self.home).into()),
            ("AMADEUS_GMAIL_CLIENT_PATH", secrets.join("gmail-oauth-client.json").into()),
            ("AMADEUS_GMAIL_TOKEN_PATH", data.join("gmail-token.json").into()),
            ("AMADEUS_DISCORD_TOKEN_PATH", secrets.join("discord-bot-token").into()),
            ("AMADEUS_SECRETS_DIR", secrets.into()),
        ]
    }

    /// Where the bots work inside the gateway's own folder: tasks, invited
    /// agents and chats without a folder.
    fn own_work_dirs(&self) -> [PathBuf; 3] {
        ["work", "workers", "harness/chat-stream/workspaces"].map(|dir| self.gateway_data().join(dir))
    }

    /// The folders a session may be opened in. Home holds the others, so the
    /// gateway keeps home itself, its hidden folders and the system's closed
    /// (tools.ClosedInWideRoot); the bots' own folders are hidden ones and are
    /// named for that. The first is where a task without a folder works;
    /// Windows may have moved Documents away.
    fn workdir_roots(&self) -> OsString {
        let documents = Some(self.home.join("Documents")).filter(|dir| dir.is_dir());
        let mut roots = OsString::new();
        for dir in documents.into_iter().chain(self.own_work_dirs()) {
            roots.push(dir);
            roots.push(",");
        }
        roots.push(&self.home);
        // Projects live anywhere on the drives there (winpath.EveryDrive).
        if cfg!(windows) {
            roots.push(r",*:\");
        }
        roots
    }

    fn gateway_args(&self) -> Vec<OsString> {
        let data = self.gateway_data();
        let mut args: Vec<OsString> = Vec::new();
        let mut flag = |name: &str, value: OsString| {
            args.push(name.into());
            args.push(value);
        };
        flag(
            "-addr",
            DEFAULT_GATEWAY_URL.trim_start_matches("http://").into(),
        );
        for name in ["-tasks-source", "-accounts-source", "-agents-source", "-skills-source"] {
            flag(name, DEFAULT_BACKEND_URL.into());
        }
        for (name, path) in [
            ("-accounts-cache", "accounts.cache.yaml"),
            ("-agents-cache", "agents.cache.yaml"),
            ("-skills-cache", "skills.cache.yaml"),
            ("-accounts", "accounts.yaml"),
            ("-agents", "agents.yaml"),
            ("-roles", "roles.yaml"),
            ("-user-profile", "user-profile.json"),
            ("-receipt-dir", "receipts"),
            ("-vault-config", "vault-config.json"),
            ("-vault-clone", "vault-clone"),
            ("-vault-index", "vault-index"),
            ("-approval-log", "approvals.jsonl"),
            ("-worktree-base-dir", "work"),
            ("-skills-dir", "skills"),
            ("-accounts-config-base-dir", "accounts"),
            ("-harness-dir", "harness"),
            ("-attachments-dir", "attachments"),
            ("-secrets-dir", ".secrets"),
        ] {
            flag(name, data.join(path).into());
        }
        flag("-tasks-runner-kind", "desktop".into());
        flag("-allowed-workdir-roots", self.workdir_roots());
        flag("-allowed-origins", "none".into());
        flag("-mcp-mediation-canary-agents", "*".into());
        args.push("-chat-journal".into());
        args
    }

    /// The same switches as deploy/local/amadeus-gateway-launcher.zsh. A tool
    /// that needs a separate download is offered only once that is there.
    fn gateway_features(&self) -> Vec<(&'static str, &'static str)> {
        let mut names = vec![
            "AMADEUS_WORKER_WORKTREES",
            "AMADEUS_SHARED_TASKS",
            "AMADEUS_EXPLORE",
            "AMADEUS_EXPLORE_WEB",
            "AMADEUS_WORKFLOW",
            "AMADEUS_PLUGIN_REQUEST",
            "AMADEUS_MCP_RESOURCES",
            "AMADEUS_CLAUDE_IMPORT",
        ];
        let installed = |path: &str| self.home.join(".amadeus").join(path).exists();
        if installed("lsp/manifest.json") {
            names.extend(["AMADEUS_LSP", "AMADEUS_LSP_AFTER_EDIT"]);
        }
        if installed("browser/manifest.json") {
            names.push("AMADEUS_BROWSER");
        }
        if installed("drivers/CuaDriver.app") {
            names.push("AMADEUS_COMPUTER");
        }
        names.into_iter().map(|name| (name, "1")).collect()
    }
}

#[cfg(unix)]
fn end_process(pid: u32, program: &Path) {
    let pid = pid.to_string();
    let is_ours = || {
        Command::new("/bin/ps")
            .args(["-o", "comm=", "-p", &pid])
            .output()
            .is_ok_and(|out| Path::new(String::from_utf8_lossy(&out.stdout).trim()) == program)
    };
    for signal in ["-TERM", "-KILL"] {
        if !is_ours() {
            return;
        }
        let _ = Command::new("/bin/kill").args([signal, &pid]).stderr(Stdio::null()).status();
        for _ in 0..40 {
            if !is_ours() {
                return;
            }
            std::thread::sleep(std::time::Duration::from_millis(50));
        }
    }
}

#[cfg(windows)]
fn end_process(pid: u32, program: &Path) {
    let name = program.file_name().unwrap_or_default().to_string_lossy();
    let filter = format!("IMAGENAME eq {name}");
    let _ = crate::services::taskkill(&["/PID", &pid.to_string(), "/T", "/F", "/FI", &filter]);
}

pub(crate) fn owner_key_path(home: &Path) -> PathBuf {
    home.join(SECRETS_DIR).join("local-owner.key")
}

fn port(url: &str) -> &str {
    url.rsplit(':').next().unwrap_or_default()
}

/// Windows names the resource folder `\\?\C:\…`; Node cannot load a script
/// from a path in that form.
pub(crate) fn plain_path(path: &Path) -> PathBuf {
    match path.to_str().and_then(|text| text.strip_prefix(r"\\?\")) {
        Some(rest) if !rest.starts_with("UNC\\") => PathBuf::from(rest),
        _ => path.to_path_buf(),
    }
}

fn private_dir(path: &Path) -> io::Result<()> {
    let mut builder = fs::DirBuilder::new();
    builder.recursive(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::DirBuilderExt;
        builder.mode(0o700);
    }
    builder.create(path)
}

fn open_log(path: &Path) -> io::Result<fs::File> {
    if fs::metadata(path).is_ok_and(|info| info.len() > LOG_LIMIT) {
        let _ = fs::rename(path, path.with_extension("old.log"));
    }
    let mut options = fs::OpenOptions::new();
    options.create(true).append(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        options.mode(0o600);
    }
    options.open(path)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn runtime() -> Runtime {
        Runtime::new(Path::new("/App/Resources"), Path::new("/home/someone"))
    }

    #[test]
    fn every_path_handed_to_the_services_is_inside_the_apps_own_folder() {
        let closed = Path::new("/home/someone/.amadeus");
        let gateway = Path::new("/home/someone/.amadeus-app");
        let paths: Vec<_> = runtime()
            .backend_env()
            .into_iter()
            .filter(|(name, _)| name.ends_with("_PATH") || name.ends_with("_DIR"))
            .collect();
        assert!(paths.len() >= 7);
        for (name, value) in paths {
            assert!(Path::new(&value).starts_with(closed), "{name}");
        }
        let args = runtime().gateway_args();
        for pair in args.windows(2) {
            let value = Path::new(&pair[1]);
            if value.is_absolute() && pair[0] != "-allowed-workdir-roots" {
                assert!(value.starts_with(gateway), "{:?}", pair[0]);
            }
        }
    }

    #[test]
    fn home_is_never_the_only_folder_sessions_may_open_in() {
        let roots = runtime().workdir_roots().into_string().unwrap();
        let roots: Vec<_> = roots.split(',').map(Path::new).collect();
        assert_eq!(roots.len(), if cfg!(windows) { 5 } else { 4 }, "{roots:?}");
        assert_eq!(roots[3], Path::new("/home/someone"));
        for dir in &roots[..3] {
            assert!(dir.starts_with("/home/someone/.amadeus-app"), "{dir:?}");
        }
    }

    #[test]
    fn no_token_is_an_argument_of_the_gateway() {
        for arg in runtime().gateway_args() {
            assert!(!arg.to_string_lossy().contains("token"), "{arg:?}");
        }
    }

    #[cfg(unix)]
    #[test]
    fn a_short_path_is_completed_and_nothing_is_listed_twice() {
        let path = runtime().search_path(Some("/usr/bin:/custom/bin:/usr/local/bin".into()));
        let dirs: Vec<_> = std::env::split_paths(&path).collect();
        assert_eq!(dirs[0], Path::new("/home/someone/.local/bin"));
        for dir in ["/opt/homebrew/bin", "/custom/bin", "/usr/bin", "/usr/local/bin", "/bin"] {
            assert_eq!(dirs.iter().filter(|d| *d == Path::new(dir)).count(), 1, "{dir}");
        }
    }

    #[test]
    fn the_verbatim_prefix_of_windows_is_dropped() {
        assert_eq!(plain_path(Path::new(r"\\?\C:\Amadeus")), Path::new(r"C:\Amadeus"));
        assert_eq!(plain_path(Path::new("/Applications")), Path::new("/Applications"));
    }

    #[cfg(unix)]
    #[test]
    fn a_long_log_is_set_aside_and_the_files_are_private() {
        use std::os::unix::fs::PermissionsExt;
        let dir = std::env::temp_dir().join(format!("amadeus-bundled-{}", std::process::id()));
        private_dir(&dir).unwrap();
        let log = dir.join("gateway.log");
        let file = open_log(&log).unwrap();
        assert_eq!(file.metadata().unwrap().permissions().mode() & 0o777, 0o600);
        file.set_len(LOG_LIMIT + 1).unwrap();
        assert_eq!(open_log(&log).unwrap().metadata().unwrap().len(), 0);
        assert!(dir.join("gateway.old.log").is_file());
        fs::remove_dir_all(dir).unwrap();
    }

    /// The real services of dist-release/runtime (scripts/release/build-runtime.mjs)
    /// in an empty home: what somebody meets at the first start.
    /// cargo test --features standalone packaged_services -- --ignored
    #[cfg(all(unix, feature = "standalone"))]
    #[test]
    #[ignore = "Needs dist-release/runtime"]
    fn packaged_services_start_in_an_empty_home() {
        use std::process::Child;
        use std::time::{Duration, Instant};
        struct Stop(Vec<Child>);
        impl Drop for Stop {
            fn drop(&mut self) {
                for child in &mut self.0 {
                    let _ = child.kill();
                    let _ = child.wait();
                }
            }
        }
        let home = std::env::temp_dir().join(format!("amadeus-home-{}", std::process::id()));
        fs::create_dir_all(&home).unwrap();
        let home = home.canonicalize().unwrap();
        let resources = Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../dist-release");
        let runtime = Runtime::new(&resources.canonicalize().unwrap(), &home);
        let mut tokens = Tokens { gateway: "g".repeat(43), backend: None };
        let mut running = Stop(vec![runtime.backend(&tokens).unwrap().spawn().unwrap()]);
        tokio::runtime::Builder::new_current_thread().enable_all().build().unwrap().block_on(async {
            let http = reqwest::Client::new();
            let answers = |url: String, token: String, limit: u64| {
                let http = http.clone();
                async move {
                    let end = Instant::now() + Duration::from_secs(limit);
                    loop {
                        let reply = http.get(&url).bearer_auth(&token).send().await;
                        if let Ok(reply) = reply {
                            return reply.status().as_u16();
                        }
                        assert!(Instant::now() < end, "{url} did not answer");
                        tokio::time::sleep(Duration::from_millis(100)).await;
                    }
                }
            };
            let post = |path: &str, bearer: Option<String>, body: serde_json::Value| {
                let mut request = http.post(format!("{DEFAULT_BACKEND_URL}{path}")).json(&body);
                if let Some(bearer) = bearer {
                    request = request.bearer_auth(bearer);
                }
                async move {
                    let reply = request.send().await.unwrap();
                    assert!(reply.status().is_success(), "{}", reply.status());
                    reply.json::<serde_json::Value>().await.unwrap()
                }
            };
            assert_eq!(answers(format!("{DEFAULT_BACKEND_URL}/auth/status"), String::new(), 30).await, 200);
            let key = fs::read_to_string(owner_key_path(&home)).unwrap();
            let session = post("/auth/local/session", None, serde_json::json!({"key": key.trim(), "label": "test"})).await;
            let session = session["token"].as_str().unwrap().to_owned();
            let code = post("/devices/enrollments", Some(session), serde_json::json!({})).await;
            let device = post("/devices/enroll", None, serde_json::json!({"code": code["code"], "name": "test", "platform": "other"})).await;
            tokens.backend = Some(device["token"].as_str().unwrap().to_owned());
            running.0.push(runtime.gateway(&tokens).unwrap().spawn().unwrap());
            let agents = format!("{DEFAULT_GATEWAY_URL}/v1/agents");
            assert_eq!(answers(agents.clone(), tokens.gateway.clone(), 30).await, 200);
            assert_eq!(answers(agents, "wrong".into(), 1).await, 401);
        });
        // A run whose app is gone: the next start ends its services, and nothing else.
        let mut stranger = Command::new("/bin/sleep").arg("60").spawn().unwrap();
        runtime.remember("backend", stranger.id());
        runtime.end_leftovers();
        assert!(stranger.try_wait().unwrap().is_none());
        stranger.kill().unwrap();
        stranger.wait().unwrap();
        runtime.remember("backend", running.0[0].id());
        runtime.remember("gateway", running.0[1].id());
        let reaped = std::thread::spawn(move || running.0.iter_mut().all(|child| child.wait().is_ok()));
        runtime.end_leftovers();
        assert!(reaped.join().unwrap());
        // Nothing beside the app's own folders; `run` is the hand-over of the secrets.
        let made: Vec<_> = fs::read_dir(home.join(".amadeus")).unwrap()
            .map(|entry| entry.unwrap().file_name().into_string().unwrap())
            .filter(|name| !["app", "run", "secrets"].contains(&name.as_str()))
            .collect();
        assert!(made.is_empty(), "{made:?}");
        if std::env::var_os("KEEP_HOME").is_some() {
            eprintln!("{}", home.display());
        } else {
            fs::remove_dir_all(home).unwrap();
        }
    }
}
