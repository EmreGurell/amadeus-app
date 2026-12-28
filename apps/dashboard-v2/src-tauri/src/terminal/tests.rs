use super::*;
use std::{ffi::OsString, path::Path};
use std::{
    sync::{mpsc, Arc},
    time::{Duration, Instant},
};

const TEST_TIMEOUT: Duration = Duration::from_secs(4);

#[test]
fn input_queue_full_waits_then_delivers_the_same_chunk() {
    let (sender, receiver) = mpsc::sync_channel(INPUT_QUEUE);
    for byte in 0..INPUT_QUEUE as u8 {
        sender.send(vec![byte]).unwrap();
    }
    let (done, result) = mpsc::channel();
    let worker = thread::spawn(move || {
        done.send(queue_input(&sender, vec![99], || false)).unwrap();
    });
    assert!(matches!(
        result.recv_timeout(Duration::from_millis(30)),
        Err(mpsc::RecvTimeoutError::Timeout)
    ));
    assert_eq!(receiver.recv_timeout(TEST_TIMEOUT).unwrap(), vec![0]);
    result.recv_timeout(TEST_TIMEOUT).unwrap().unwrap();
    for byte in 1..INPUT_QUEUE as u8 {
        assert_eq!(receiver.recv_timeout(TEST_TIMEOUT).unwrap(), vec![byte]);
    }
    assert_eq!(receiver.recv_timeout(TEST_TIMEOUT).unwrap(), vec![99]);
    worker.join().unwrap();
}

#[test]
fn input_queue_stalled_pty_is_bounded_and_disconnection_is_not_busy() {
    let (sender, receiver) = mpsc::sync_channel(INPUT_QUEUE);
    for _ in 0..INPUT_QUEUE {
        sender.send(vec![0]).unwrap();
    }
    let start = Instant::now();
    let error = queue_input(&sender, vec![99], || false).unwrap_err();
    assert_eq!(error, "terminal_input_busy");
    assert!(start.elapsed() >= Duration::from_millis(200));
    assert!(start.elapsed() < TEST_TIMEOUT);
    drop(receiver);
    assert_eq!(
        queue_input(&sender, vec![99], || false).unwrap_err(),
        "Terminal kapalı"
    );
    assert_eq!(
        queue_input(&sender, vec![99], || true).unwrap_err(),
        "Terminal kapalı"
    );
}

#[test]
fn cwd_accepts_only_existing_known_project_or_exact_home() {
    let cwd = std::env::current_dir().unwrap();
    assert_eq!(
        validate_cwd(&cwd, &[cwd.clone()], None).unwrap(),
        cwd.canonicalize().unwrap()
    );
    assert!(validate_cwd(&cwd, &[], None).is_err());
    assert_eq!(
        validate_cwd(&cwd, &[], Some(&cwd)).unwrap(),
        cwd.canonicalize().unwrap()
    );
    assert!(validate_cwd(&cwd.join("src"), &[], Some(&cwd)).is_err());
    assert!(validate_cwd(&cwd.join("Cargo.toml"), &[cwd.clone()], None).is_err());
    assert!(validate_cwd(&cwd.join("missing-terminal-fixture"), &[cwd], None).is_err());
    assert!(validate_cwd(Path::new("."), &[], None).is_err());
}

#[test]
fn a_folder_saved_with_the_home_shorthand_opens() {
    let home = Path::new(env!("CARGO_MANIFEST_DIR"));
    let body = br#"[{"repo":{"repo_path":"~/src"}},{"repo":{"repo_path":"~"}},{"repo":{"repo_path":"~other/src"}}]"#;
    let projects = project_paths(body, Some(home)).unwrap();
    assert_eq!(projects, vec![home.join("src"), home.to_path_buf()]);
    let requested = expand_home("~/src".into(), Some(home));
    assert_eq!(
        validate_cwd(&requested, &projects, None).unwrap(),
        home.join("src").canonicalize().unwrap()
    );
    assert_eq!(expand_home("~/src".into(), None), Path::new("~/src"));
}

#[cfg(unix)]
#[test]
fn shell_is_login_shell_with_fallback() {
    let command = shell_command(Path::new("/tmp"), Some(OsString::from("/bin/sh")), vec![]);
    assert_eq!(
        command.get_argv(),
        &[OsString::from("/bin/sh"), OsString::from("-l")]
    );
    assert_eq!(
        shell_command(Path::new("/tmp"), None, vec![]).get_argv()[0],
        "/bin/zsh"
    );
}

#[test]
fn shell_environment_removes_app_values_and_node_options() {
    let env = [
        "PATH",
        "NODE_OPTIONS",
        "AMADEUS_GATEWAY_TOKEN",
        "AMADEUS_NEW_SECRET",
        "TERM",
    ]
    .map(|key| (OsString::from(key), OsString::from("fixture")))
    .to_vec();
    let cmd = shell_command(Path::new("/tmp"), None, env);
    assert_eq!(cmd.get_env("PATH"), Some(std::ffi::OsStr::new("fixture")));
    assert_eq!(
        cmd.get_env("TERM"),
        Some(std::ffi::OsStr::new("xterm-256color"))
    );
    for key in [
        "NODE_OPTIONS",
        "AMADEUS_GATEWAY_TOKEN",
        "AMADEUS_NEW_SECRET",
    ] {
        assert!(cmd.get_env(key).is_none());
    }
}

#[cfg(unix)] // its paths are only absolute there
#[test]
fn project_paths_use_backend_repo_paths_and_reject_invalid_shapes() {
    let body = br#"[{"repo":{"repo_path":"/tmp/terminal-project-fixture"}},{"repo":null},{"repo":{"repo_path":"relative-fixture"}}]"#;
    assert_eq!(
        project_paths(body, None).unwrap(),
        vec![std::path::PathBuf::from("/tmp/terminal-project-fixture")]
    );
    assert!(project_paths(br#"{"repo_path":"/tmp/terminal-project-fixture"}"#, None).is_err());
    assert!(
        project_paths(br#"[{"repo":{"wrong_field":"/tmp/terminal-project-fixture"}}]"#, None).is_err()
    );
}

#[cfg(unix)]
#[test]
fn dropping_manager_closes_and_reaps_the_shell() {
    let manager = TerminalManager::default();
    let (ch, _rx) = channel();
    let id = manager
        .open("main", command("sleep 60"), 80, 24, ch)
        .unwrap();
    let pid = manager.session("main", &id).unwrap().pid.unwrap() as i32;
    drop(manager);
    wait_until(|| !process_exists(pid));
}

#[cfg(unix)]
fn command(script: &str) -> CommandBuilder {
    let mut cmd = CommandBuilder::new("/bin/sh");
    cmd.args(["-c", script]);
    cmd.env_clear();
    cmd.env("PATH", "/usr/bin:/bin");
    cmd.env("TERM", "xterm-256color");
    cmd.cwd(std::env::current_dir().unwrap());
    cmd
}

fn channel() -> (
    tauri::ipc::Channel<TerminalEvent>,
    mpsc::Receiver<TerminalEvent>,
) {
    let (tx, rx) = mpsc::channel();
    let channel = tauri::ipc::Channel::new(move |body| {
        let tauri::ipc::InvokeResponseBody::Json(body) = body else {
            panic!("expected JSON bytes event")
        };
        tx.send(serde_json::from_str(&body).unwrap()).map_err(|_| {
            tauri::Error::Io(std::io::Error::new(
                std::io::ErrorKind::BrokenPipe,
                "test channel closed",
            ))
        })
    });
    (channel, rx)
}

fn output_until(
    manager: &TerminalManager,
    id: &str,
    rx: &mpsc::Receiver<TerminalEvent>,
    needle: &str,
) -> Vec<u8> {
    let deadline = Instant::now() + TEST_TIMEOUT;
    let mut bytes = Vec::new();
    while !String::from_utf8_lossy(&bytes).contains(needle) {
        match rx
            .recv_timeout(deadline.saturating_duration_since(Instant::now()))
            .expect("terminal output deadline")
        {
            TerminalEvent::Data {
                seq, bytes: chunk, ..
            } => {
                bytes.extend(chunk);
                manager.write("main", id, Vec::new(), Some(seq)).unwrap();
            }
            TerminalEvent::Exit { .. } => panic!("terminal exited before expected output"),
        }
    }
    bytes
}

#[cfg(unix)]
#[test]
fn pty_open_write_read_resize_and_exit_in_order() {
    let manager = TerminalManager::default();
    let (ch, rx) = channel();
    let id = manager.open("main", command("stty -echo; printf 'ready\\n'; read line; stty size; printf 'received:%s\\n' \"$line\"; exit 7"), 80, 24, ch).unwrap();
    output_until(&manager, &id, &rx, "ready");
    manager.resize("main", &id, 101, 37).unwrap();
    manager
        .write("main", &id, b"hello\n".to_vec(), None)
        .unwrap();
    let bytes = output_until(&manager, &id, &rx, "received:hello");
    assert!(String::from_utf8_lossy(&bytes).contains("37 101"));
    let deadline = Instant::now() + TEST_TIMEOUT;
    loop {
        match rx
            .recv_timeout(deadline.saturating_duration_since(Instant::now()))
            .unwrap()
        {
            TerminalEvent::Exit { code, signal, .. } => {
                assert_eq!(code, Some(7));
                assert!(signal.is_none());
                break;
            }
            TerminalEvent::Data { seq, .. } => {
                manager.write("main", &id, vec![], Some(seq)).unwrap()
            }
        }
    }
    wait_until(|| manager.active_count() == 0);
    assert!(manager.write("main", &id, vec![1], None).is_err());
    manager.close("main", &id).unwrap(); // idempotent after natural exit
}

fn wait_until(mut condition: impl FnMut() -> bool) {
    let deadline = Instant::now() + TEST_TIMEOUT;
    while !condition() {
        assert!(Instant::now() < deadline, "terminal lifecycle deadline");
        std::thread::sleep(Duration::from_millis(10));
    }
}

#[cfg(unix)]
#[test]
fn close_kills_shell_and_background_process_group_and_reaps() {
    let manager = TerminalManager::default();
    let (ch, rx) = channel();
    let id = manager
        .open(
            "main",
            command("set -m; sleep 60 & printf 'child:%s\\n' \"$!\"; wait"),
            80,
            24,
            ch,
        )
        .unwrap();
    let session = manager.session("main", &id).unwrap();
    let shell_pid = session.pid.unwrap() as i32;
    let bytes = output_until(&manager, &id, &rx, "child:");
    let mut text = String::from_utf8_lossy(&bytes).into_owned();
    while !text.contains('\n') {
        text.push_str(&String::from_utf8_lossy(&output_until(
            &manager, &id, &rx, "\n",
        )));
    }
    let child_pid: i32 = text.split("child:").nth(1).unwrap().trim().parse().unwrap();
    manager.close("main", &id).unwrap();
    wait_until(|| !process_exists(shell_pid) && !process_exists(child_pid));
    assert_eq!(manager.active_count(), 0);
}

#[cfg(unix)]
#[test]
fn terminal_limit_is_atomic_and_failed_spawn_does_not_use_slot() {
    let manager = Arc::new(TerminalManager::default());
    let (ch, _rx) = channel();
    assert!(manager
        .open(
            "main",
            CommandBuilder::new("/missing-terminal-fixture"),
            80,
            24,
            ch
        )
        .is_err());
    let threads: Vec<_> = (0..MAX_TERMINALS + 4)
        .map(|_| {
            let manager = Arc::clone(&manager);
            std::thread::spawn(move || {
                let (ch, _rx) = channel();
                manager.open("main", command("sleep 60"), 80, 24, ch)
            })
        })
        .collect();
    let ids: Vec<_> = threads
        .into_iter()
        .filter_map(|t| t.join().unwrap().ok())
        .collect();
    assert_eq!(ids.len(), MAX_TERMINALS);
    manager.shutdown();
    assert_eq!(manager.active_count(), 0);
    let (ch, _rx) = channel();
    assert!(manager
        .open("main", command("sleep 60"), 80, 24, ch)
        .is_err());
}

#[cfg(unix)]
#[test]
fn owner_window_and_shutdown_prevent_access_and_late_open() {
    let manager = TerminalManager::default();
    let (ch, _rx) = channel();
    let id = manager
        .open("main", command("sleep 60"), 80, 24, ch)
        .unwrap();
    assert!(manager.write("other", &id, vec![1], None).is_err());
    assert!(manager.resize("other", &id, 90, 30).is_err());
    assert!(manager.close("other", &id).is_err());
    assert!(manager.resize("main", &id, 0, 24).is_err());
    assert!(manager
        .write("main", &id, vec![0; MAX_INPUT_BYTES + 1], None)
        .is_err());
    manager.shutdown_for_window("other");
    assert_eq!(manager.active_count(), 1);
    manager.shutdown_for_window("main");
    assert_eq!(manager.active_count(), 0);
    let (ch, _rx) = channel();
    assert!(manager
        .open("main", command("sleep 60"), 80, 24, ch)
        .is_err());
}

#[cfg(unix)]
#[test]
fn output_credit_bounds_ipc_and_close_interrupts_backpressure() {
    let manager = TerminalManager::default();
    let (ch, rx) = channel();
    let id = manager
        .open("main", command("exec yes fixture"), 80, 24, ch)
        .unwrap();
    let mut last_seq = 0;
    for _ in 0..OUTPUT_WINDOW {
        match rx.recv_timeout(TEST_TIMEOUT).unwrap() {
            TerminalEvent::Data { seq, bytes, .. } => {
                assert!(bytes.len() <= OUTPUT_CHUNK);
                last_seq = seq;
            }
            _ => panic!("expected output"),
        }
    }
    assert!(rx.recv_timeout(Duration::from_millis(100)).is_err());
    assert!(manager
        .write("main", &id, vec![], Some(last_seq + 1))
        .is_err());
    manager.write("main", &id, vec![], Some(last_seq)).unwrap();
    assert!(matches!(
        rx.recv_timeout(TEST_TIMEOUT).unwrap_or_else(|error| {
            let session = manager.session("main", &id).unwrap();
            let flow = lock(&session.flow);
            eprintln!(
                "credit diagnostic: sent={}, ack={}, cancelled={}",
                flow.sent, flow.ack, flow.cancelled
            );
            panic!("output after credit deadline: {error}");
        }),
        TerminalEvent::Data { .. }
    ));
    manager.close("main", &id).unwrap();
    assert_eq!(manager.active_count(), 0);
}

#[test]
fn terminal_acl_is_main_window_only() {
    let main: serde_json::Value =
        serde_json::from_str(include_str!("../../capabilities/default.json")).unwrap();
    let quick: serde_json::Value =
        serde_json::from_str(include_str!("../../capabilities/quick-chat.json")).unwrap();
    for permission in [
        "allow-terminal-open",
        "allow-terminal-write",
        "allow-terminal-resize",
        "allow-terminal-close",
    ] {
        assert!(main["permissions"]
            .as_array()
            .unwrap()
            .iter()
            .any(|p| p == permission));
        assert!(!quick["permissions"]
            .as_array()
            .unwrap()
            .iter()
            .any(|p| p == permission));
    }
    assert!(main["windows"].is_null());
    assert_eq!(main["webviews"], serde_json::json!(["main"]));
}

/// The real shell in a real console: it answers, resizes, ends by itself and
/// ends when it is closed.
#[cfg(windows)]
#[test]
fn windows_shell_answers_exits_and_closes() {
    let manager = TerminalManager::default();
    let home = std::env::temp_dir().canonicalize().unwrap();
    let start = || {
        let (channel, events) = channel();
        let command = shell_command(&home, None, std::env::vars_os().collect());
        let id = manager.open("main", command, 80, 24, channel).unwrap();
        // The console asks where the cursor is and waits for the answer.
        manager.write("main", &id, b"\x1b[1;1R".to_vec(), None).unwrap();
        (id, events)
    };
    let (id, events) = start();
    manager.resize("main", &id, 100, 30).unwrap();
    manager.write("main", &id, b"echo (\"he\" + \"llo\"); (Get-Location).Path\r".to_vec(), None).unwrap();
    let mut text = String::new();
    let deadline = Instant::now() + Duration::from_secs(60);
    let mut asked = false;
    loop {
        assert!(Instant::now() < deadline, "no exit; so far: {text}");
        match events.recv_timeout(Duration::from_secs(1)) {
            Ok(TerminalEvent::Data { seq, bytes, .. }) => {
                text.push_str(&String::from_utf8_lossy(&bytes));
                let _ = manager.write("main", &id, Vec::new(), Some(seq));
                if !asked && text.contains("hello") {
                    asked = true;
                    manager.write("main", &id, b"exit 3\r".to_vec(), None).unwrap();
                }
            }
            Ok(TerminalEvent::Exit { code, .. }) => {
                assert_eq!(code, Some(3));
                break;
            }
            Err(_) => {}
        }
    }
    assert!(!text.contains(r"\\?\"), "{text}");
    let (id, _events) = start();
    thread::sleep(Duration::from_secs(2));
    manager.close("main", &id).unwrap();
    assert_eq!(manager.active_count(), 0);
}
