//! "Uyanık tut": while it is on, the computer does not fall asleep by itself, so
//! long work goes on with nobody there. The screen may still turn off, and
//! closing a laptop's lid still puts it to sleep. It ends with the app and is
//! off again at the next start.
use serde::Serialize;
use std::sync::Mutex;

#[derive(Serialize, Debug, PartialEq, Eq)]
pub(crate) struct KeepAwakeStatus {
    supported: bool,
    enabled: bool,
}

#[derive(Default)]
pub(crate) struct KeepAwake(Mutex<Option<platform::Hold>>);

impl KeepAwake {
    fn status(&self) -> KeepAwakeStatus {
        let mut held = self.0.lock().unwrap_or_else(|error| error.into_inner());
        // One that ended on its own is not shown as on.
        if held.as_mut().is_some_and(|hold| !hold.alive()) {
            *held = None;
        }
        KeepAwakeStatus {
            supported: platform::SUPPORTED,
            enabled: held.is_some(),
        }
    }

    fn set(&self, enabled: bool) -> Result<KeepAwakeStatus, String> {
        if self.status().enabled != enabled {
            let mut held = self.0.lock().unwrap_or_else(|error| error.into_inner());
            *held = if enabled {
                Some(platform::Hold::start().map_err(|_| "Bilgisayar uyanık tutulamadı".to_owned())?)
            } else {
                None
            };
        }
        Ok(self.status())
    }
}

#[tauri::command]
pub(crate) fn keep_awake_get(state: tauri::State<'_, KeepAwake>) -> KeepAwakeStatus {
    state.status()
}

#[tauri::command]
pub(crate) fn keep_awake_set(
    state: tauri::State<'_, KeepAwake>,
    enabled: bool,
) -> Result<KeepAwakeStatus, String> {
    state.set(enabled)
}

#[cfg(target_os = "macos")]
mod platform {
    use std::io;
    use std::process::{Child, Command, Stdio};

    pub(super) const SUPPORTED: bool = true;

    /// `caffeinate -i` stops idle sleep; `-w <pid>` ends it with this app even if the app crashes.
    pub(super) struct Hold(Child);

    impl Hold {
        pub(super) fn start() -> io::Result<Self> {
            Command::new("/usr/bin/caffeinate")
                .args(["-i", "-w", &std::process::id().to_string()])
                .stdin(Stdio::null())
                .stdout(Stdio::null())
                .stderr(Stdio::null())
                .spawn()
                .map(Self)
        }

        pub(super) fn alive(&mut self) -> bool {
            matches!(self.0.try_wait(), Ok(None))
        }

        #[cfg(test)]
        pub(super) fn pid(&self) -> u32 {
            self.0.id()
        }
    }

    impl Drop for Hold {
        fn drop(&mut self) {
            let _ = self.0.kill();
            let _ = self.0.wait();
        }
    }
}

#[cfg(windows)]
mod platform {
    use std::io;
    use std::sync::mpsc::{channel, Sender};
    use std::thread::JoinHandle;

    pub(super) const SUPPORTED: bool = true;
    const ES_CONTINUOUS: u32 = 0x8000_0000;
    const ES_SYSTEM_REQUIRED: u32 = 0x0000_0001;

    #[link(name = "kernel32")]
    extern "system" {
        fn SetThreadExecutionState(flags: u32) -> u32;
    }

    /// The request belongs to the thread that made it, so one thread holds it until it is dropped.
    pub(super) struct Hold(Option<Sender<()>>, Option<JoinHandle<()>>);

    impl Hold {
        pub(super) fn start() -> io::Result<Self> {
            let (release, released) = channel::<()>();
            let (ready, answer) = channel::<bool>();
            let thread = std::thread::Builder::new().name("keep-awake".into()).spawn(move || {
                let taken = unsafe { SetThreadExecutionState(ES_CONTINUOUS | ES_SYSTEM_REQUIRED) } != 0;
                let _ = ready.send(taken);
                if taken {
                    // Ends when the sender is dropped.
                    let _ = released.recv();
                    unsafe { SetThreadExecutionState(ES_CONTINUOUS) };
                }
            })?;
            if answer.recv().unwrap_or(false) {
                Ok(Self(Some(release), Some(thread)))
            } else {
                Err(io::Error::other("SetThreadExecutionState"))
            }
        }

        pub(super) fn alive(&mut self) -> bool {
            self.1.as_ref().is_some_and(|thread| !thread.is_finished())
        }
    }

    impl Drop for Hold {
        fn drop(&mut self) {
            self.0.take();
            if let Some(thread) = self.1.take() {
                let _ = thread.join();
            }
        }
    }
}

#[cfg(not(any(target_os = "macos", windows)))]
mod platform {
    use std::io;

    pub(super) const SUPPORTED: bool = false;
    pub(super) struct Hold;

    impl Hold {
        pub(super) fn start() -> io::Result<Self> {
            Err(io::Error::from(io::ErrorKind::Unsupported))
        }

        pub(super) fn alive(&mut self) -> bool {
            false
        }
    }
}

#[cfg(all(test, any(target_os = "macos", windows)))]
mod tests {
    use super::*;

    #[test]
    fn turns_on_and_off_and_repeats_without_harm() {
        let awake = KeepAwake::default();
        let is = |enabled| KeepAwakeStatus { supported: true, enabled };
        assert_eq!(awake.status(), is(false));
        assert_eq!(awake.set(true), Ok(is(true)));
        assert_eq!(awake.set(true), Ok(is(true)));
        assert_eq!(awake.set(false), Ok(is(false)));
        assert_eq!(awake.set(false), Ok(is(false)));
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn one_that_ended_on_its_own_is_shown_as_off() {
        let awake = KeepAwake::default();
        awake.set(true).unwrap();
        let pid = awake.0.lock().unwrap().as_ref().map(|hold| hold.pid()).unwrap();
        std::process::Command::new("/bin/kill").arg(pid.to_string()).status().unwrap();
        std::thread::sleep(std::time::Duration::from_millis(300));
        assert!(!awake.status().enabled);
    }
}
