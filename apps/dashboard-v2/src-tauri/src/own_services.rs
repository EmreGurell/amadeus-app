//! A package's services listen on fixed ports of this computer. Another program
//! may hold such a port, and the app's tokens must not go to it: an address
//! opens only while the process this app started is the one behind it.

use crate::api::{DEFAULT_BACKEND_URL, DEFAULT_GATEWAY_URL};
use std::sync::Mutex;

#[derive(Default)]
struct Gate {
    open: Vec<u16>,
}

/// The port of an address on this computer, however the address is written.
fn local_port(url: &str) -> Option<u16> {
    let url = reqwest::Url::parse(url).ok()?;
    let host = url.host_str()?.trim_matches(['[', ']']);
    let loopback = host == "localhost"
        || host
            .parse::<std::net::IpAddr>()
            .is_ok_and(|ip| ip.is_loopback() || ip.is_unspecified());
    loopback.then(|| url.port_or_known_default()).flatten()
}

impl Gate {
    fn set(&mut self, url: &str, open: bool) {
        let Some(port) = local_port(url) else {
            return;
        };
        self.open.retain(|one| *one != port);
        if open {
            self.open.push(port);
        }
    }

    fn allows(&self, url: &str) -> bool {
        let Some(port) = local_port(url) else {
            return true;
        };
        let own = [DEFAULT_BACKEND_URL, DEFAULT_GATEWAY_URL]
            .iter()
            .any(|url| local_port(url) == Some(port));
        !own || self.open.contains(&port)
    }
}

static GATE: Mutex<Gate> = Mutex::new(Gate { open: Vec::new() });

fn gate() -> std::sync::MutexGuard<'static, Gate> {
    GATE.lock().unwrap_or_else(std::sync::PoisonError::into_inner)
}

pub(crate) fn set_open(url: &str, open: bool) {
    gate().set(url, open);
}

/// A checkout's services may be started by hand, so there is nothing to hold back.
pub(crate) fn reachable(url: &str) -> bool {
    !cfg!(all(feature = "standalone", not(test))) || gate().allows(url)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn an_own_address_opens_only_while_the_own_service_runs() {
        let mut gate = Gate::default();
        assert!(!gate.allows(DEFAULT_BACKEND_URL));
        assert!(gate.allows("https://amadeus.example.com"));
        assert!(gate.allows("http://127.0.0.1:1"));
        let port = local_port(DEFAULT_BACKEND_URL).unwrap();
        for other in ["localhost", "[::1]", "127.0.0.2", "0.0.0.0", "user@127.0.0.1"] {
            assert!(!gate.allows(&format!("http://{other}:{port}/x?y#z")), "{other}");
        }
        gate.set(&format!("{DEFAULT_BACKEND_URL}/"), true);
        assert!(gate.allows(DEFAULT_BACKEND_URL));
        assert!(!gate.allows(DEFAULT_GATEWAY_URL));
        gate.set(DEFAULT_BACKEND_URL, false);
        assert!(!gate.allows(DEFAULT_BACKEND_URL));
    }
}
