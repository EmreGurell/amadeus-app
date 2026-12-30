//! The browser part of signing in to a service a bot uses (Linear): a one-shot
//! address on this computer that the service sends the person back to. The
//! backend knows the service and keeps the tokens (mcp-oauth.service.ts); this
//! only opens the page and brings back the code.
use crate::google_auth::{b64url_encode, random_bytes, redirect_step, Redirect};
use serde::Serialize;
use std::net::TcpListener;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};
use tauri::State;
use tauri_plugin_opener::OpenerExt;

const FLOW_TIMEOUT: Duration = Duration::from_secs(5 * 60);

struct Pending {
    id: String,
    cancelled: Arc<AtomicBool>,
    // Gone once it is being waited on.
    listener: Option<TcpListener>,
}

/// One sign-in at a time; a new one ends the one before it.
#[derive(Default)]
pub(crate) struct ConnectionSignIn(Mutex<Option<Pending>>);

#[derive(Debug, Serialize)]
pub(crate) struct Listening {
    id: String,
    redirect_uri: String,
}

#[derive(Debug, PartialEq, Serialize)]
#[serde(tag = "status", rename_all = "snake_case")]
pub(crate) enum Outcome {
    Code { code: String },
    Denied,
    Expired,
    Cancelled,
}

impl ConnectionSignIn {
    fn listen(&self) -> Result<Listening, String> {
        let failed = |_| "Yerel giriş adresi açılamadı".to_owned();
        let listener = TcpListener::bind("127.0.0.1:0").map_err(failed)?;
        listener.set_nonblocking(true).map_err(failed)?;
        let port = listener.local_addr().map_err(failed)?.port();
        let id = b64url_encode(&random_bytes::<16>()?);
        let pending = Pending { id: id.clone(), cancelled: Arc::default(), listener: Some(listener) };
        if let Some(before) = self.0.lock().unwrap().replace(pending) {
            before.cancelled.store(true, Ordering::Relaxed);
        }
        Ok(Listening { id, redirect_uri: format!("http://127.0.0.1:{port}/callback") })
    }

    fn take(&self, id: &str) -> Option<(TcpListener, Arc<AtomicBool>)> {
        let mut pending = self.0.lock().unwrap();
        let pending = pending.as_mut().filter(|pending| pending.id == id)?;
        Some((pending.listener.take()?, pending.cancelled.clone()))
    }

    fn cancel(&self, id: &str) {
        let mut pending = self.0.lock().unwrap();
        if pending.as_ref().is_some_and(|pending| pending.id == id) {
            if let Some(ended) = pending.take() {
                ended.cancelled.store(true, Ordering::Relaxed);
            }
        }
    }
}

// The address comes from the service's own metadata: a web page and nothing
// else is handed to the system to open.
fn browser_page(url: &str) -> bool {
    url.parse::<tauri::Url>().is_ok_and(|url| {
        url.scheme() == "https" && url.host_str().is_some() && url.username().is_empty() && url.password().is_none()
    })
}

async fn wait(listener: TcpListener, cancelled: &AtomicBool, state: &str, timeout: Duration) -> Outcome {
    let deadline = Instant::now() + timeout;
    loop {
        if cancelled.load(Ordering::Relaxed) {
            return Outcome::Cancelled;
        }
        if Instant::now() >= deadline {
            return Outcome::Expired;
        }
        match redirect_step(&listener, state) {
            Some(Redirect::Code(code)) => return Outcome::Code { code },
            Some(_) => return Outcome::Denied,
            None => tokio::time::sleep(Duration::from_millis(100)).await,
        }
    }
}

#[tauri::command]
pub(crate) fn connection_sign_in_listen(sign_in: State<'_, ConnectionSignIn>) -> Result<Listening, String> {
    sign_in.listen()
}

#[tauri::command]
pub(crate) async fn connection_sign_in_wait(
    app: tauri::AppHandle,
    sign_in: State<'_, ConnectionSignIn>,
    id: String,
    url: String,
    state: String,
) -> Result<Outcome, String> {
    if state.len() < 16 || !browser_page(&url) {
        return Err("Geçersiz giriş isteği".into());
    }
    let Some((listener, cancelled)) = sign_in.take(&id) else { return Ok(Outcome::Cancelled) };
    app.opener().open_url(url, None::<String>).map_err(|_| "Tarayıcı açılamadı".to_owned())?;
    Ok(wait(listener, &cancelled, &state, FLOW_TIMEOUT).await)
}

#[tauri::command]
pub(crate) fn connection_sign_in_cancel(sign_in: State<'_, ConnectionSignIn>, id: String) {
    sign_in.cancel(&id);
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::{Read, Write};
    use std::net::TcpStream;

    fn run<T>(work: impl std::future::Future<Output = T>) -> T {
        tokio::runtime::Builder::new_current_thread().enable_all().build().unwrap().block_on(work)
    }

    fn visit(address: String) {
        let rest = address.strip_prefix("http://").unwrap();
        let (host, path) = rest.split_once('/').unwrap();
        let mut stream = TcpStream::connect(host).unwrap();
        write!(stream, "GET /{path} HTTP/1.1\r\nHost: {host}\r\n\r\n").unwrap();
        let _ = stream.read_to_string(&mut String::new());
    }

    #[test]
    fn the_code_comes_back_for_our_state_only() {
        let sign_in = ConnectionSignIn::default();
        let listening = sign_in.listen().unwrap();
        let (listener, cancelled) = sign_in.take(&listening.id).unwrap();
        let address = listening.redirect_uri;
        let browser = std::thread::spawn(move || {
            visit(format!("{address}?code=other&state=someone-else"));
            visit(format!("{address}?code=ours&state=expected&iss=https%3A%2F%2Fexample.com"));
        });
        let outcome = run(wait(listener, &cancelled, "expected", Duration::from_secs(10)));
        browser.join().unwrap();
        assert_eq!(outcome, Outcome::Code { code: "ours".into() });
        assert!(sign_in.take(&listening.id).is_none());
    }

    #[test]
    fn a_new_sign_in_or_a_cancel_ends_the_waiting_one() {
        let sign_in = ConnectionSignIn::default();
        let first = sign_in.listen().unwrap();
        let (listener, cancelled) = sign_in.take(&first.id).unwrap();
        let second = sign_in.listen().unwrap();
        assert_eq!(run(wait(listener, &cancelled, "s", Duration::from_secs(10))), Outcome::Cancelled);
        sign_in.cancel(&first.id);
        let (listener, cancelled) = sign_in.take(&second.id).unwrap();
        sign_in.cancel(&second.id);
        assert_eq!(run(wait(listener, &cancelled, "s", Duration::from_secs(10))), Outcome::Cancelled);
    }

    #[test]
    fn only_a_web_page_is_opened() {
        assert!(browser_page("https://mcp.linear.app/authorize?x=1"));
        for url in ["http://example.com/", "file:///etc/hosts", "https://user@example.com/", "ms-settings:x", ""] {
            assert!(!browser_page(url), "{url}");
        }
    }
}
