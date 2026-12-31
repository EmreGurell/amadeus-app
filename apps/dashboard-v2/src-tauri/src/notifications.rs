//! The app's own system notifications. macOS shows them under the app's name and
//! icon once the person allowed it; Windows shows them for the installed app.
//! A click brings the app forward and opens the chat the notification is about.
use std::{
    collections::VecDeque,
    future::Future,
    sync::{Mutex, PoisonError},
};

use serde::Serialize;
use tauri::{AppHandle, Emitter};

/// Tells the main window to take the chat (App.tsx).
const OPEN_EVENT: &str = "notification-open-chat";

// The window shortens a text before it sends it (agent-notice-alerts.ts);
// these only refuse what did not come through there.
const MAX_TITLE_BYTES: usize = 512;
const MAX_MESSAGE_BYTES: usize = 2048;
const MAX_NOTICE_ID_BYTES: usize = 128;
const REMEMBERED_NOTICE_IDS: usize = 500;

#[derive(Clone, Copy, Debug, PartialEq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Access {
    Allowed,
    Denied,
    /// macOS has not asked the person yet.
    Unasked,
    /// Not an installed app (a development run), or a system without them.
    Unavailable,
}

struct Notification {
    title: String,
    message: String,
    chat: Option<i64>,
}

pub(crate) fn begin(app: &AppHandle) {
    system::begin(app);
}

fn opened(app: &AppHandle, chat: Option<i64>) {
    crate::launch::bring_forward(app);
    if chat.is_some() {
        *CLICKED.lock().unwrap_or_else(PoisonError::into_inner) = chat;
        let _ = app.emit_to("main", OPEN_EVENT, ());
    }
}

/// The chat of the last click, kept until the main window takes it: a click can
/// start the app, long before that window listens.
static CLICKED: Mutex<Option<i64>> = Mutex::new(None);

#[tauri::command]
pub fn notification_take_chat() -> Option<i64> {
    CLICKED
        .lock()
        .unwrap_or_else(PoisonError::into_inner)
        .take()
}

/// With the app gone nothing answers a click on Windows.
pub(crate) fn end(app: &AppHandle) {
    system::end(app);
}

/// Whether notifications are shown. With `ask`, macOS puts its question to the
/// person if it never did; the answer is waited for.
#[tauri::command]
pub async fn notification_access(app: AppHandle, ask: bool) -> Access {
    system::access(&app, ask).await
}

/// The system's own page for the app's notifications.
#[tauri::command]
pub fn notification_settings_open(app: AppHandle) -> Result<(), String> {
    let Some(page) = system::settings_page(&app.config().identifier) else {
        return Err("Bu sistemde bildirim ayarı yok".into());
    };
    tauri_plugin_opener::open_url(page, None::<&str>)
        .map_err(|_| "Bildirim ayarları açılamadı".to_owned())
}

// Only who asks and for which tool: a command or a path can be private.
#[tauri::command]
pub async fn notify_subagent_approval(
    app: AppHandle,
    message: String,
    chat: Option<i64>,
) -> Result<(), String> {
    show(&app, "Amadeus".into(), message, chat).await
}

// The model's short notice to the person (H7.3a, NotifyUser): the chat's name and the notice's own text. Both stay
// on this machine. Answers whether this call showed it.
#[tauri::command]
pub async fn notify_agent_notice(
    app: AppHandle,
    id: String,
    title: String,
    message: String,
    chat: Option<i64>,
) -> Result<bool, String> {
    check_size(&title, &message)?;
    notify_once(&NOTICE_CLAIMS, &id, || show(&app, title, message, chat)).await
}

async fn show(
    app: &AppHandle,
    title: String,
    message: String,
    chat: Option<i64>,
) -> Result<(), String> {
    check_size(&title, &message)?;
    system::show(
        app,
        Notification {
            title,
            message,
            chat,
        },
    )
    .await
}

fn check_size(title: &str, message: &str) -> Result<(), String> {
    if title.len() > MAX_TITLE_BYTES || message.len() > MAX_MESSAGE_BYTES {
        return Err("Bildirimin başlığı veya metni çok uzun".into());
    }
    Ok(())
}

// The notices this process has shown, by id. Every window runs in this process, so
// taking an id under the lock is what makes one notice one notification; the
// windows' own record in localStorage cannot (two can read it at the same time).
// It starts empty with the app: there the windows' record still holds.
struct NoticeClaims(Mutex<VecDeque<String>>);

impl NoticeClaims {
    const fn new() -> Self {
        Self(Mutex::new(VecDeque::new()))
    }

    // True for the first caller with this id.
    fn claim(&self, id: &str) -> bool {
        let mut ids = self.0.lock().unwrap_or_else(PoisonError::into_inner);
        if ids.iter().any(|taken| taken == id) {
            return false;
        }
        if ids.len() == REMEMBERED_NOTICE_IDS {
            ids.pop_front();
        }
        ids.push_back(id.to_owned());
        true
    }
}

static NOTICE_CLAIMS: NoticeClaims = NoticeClaims::new();

// False: the notice was already taken by another report of it. The id stays taken
// when showing fails, a notification is not tried twice.
async fn notify_once<F, S>(claims: &NoticeClaims, id: &str, show: F) -> Result<bool, String>
where
    F: FnOnce() -> S,
    S: Future<Output = Result<(), String>>,
{
    if id.is_empty() || id.len() > MAX_NOTICE_ID_BYTES {
        return Err("Bildirimin kimliği geçersiz".into());
    }
    if !claims.claim(id) {
        return Ok(false);
    }
    show().await.map(|()| true)
}

#[cfg(target_os = "macos")]
mod system {
    use block2::{DynBlock, RcBlock};
    use objc2::rc::Retained;
    use objc2::runtime::{Bool, NSObject, NSObjectProtocol, ProtocolObject};
    use objc2::{define_class, msg_send, AnyThread, DefinedClass};
    use objc2_foundation::{NSBundle, NSError, NSString};
    use objc2_user_notifications::{
        UNAuthorizationOptions, UNAuthorizationStatus, UNMutableNotificationContent,
        UNNotification, UNNotificationPresentationOptions, UNNotificationRequest,
        UNNotificationResponse, UNNotificationSettings, UNNotificationSound,
        UNUserNotificationCenter, UNUserNotificationCenterDelegate,
    };
    use std::ptr::NonNull;
    use std::sync::atomic::{AtomicU64, Ordering};
    use std::time::{SystemTime, UNIX_EPOCH};
    use tauri::AppHandle;
    use tokio::sync::mpsc::{unbounded_channel, UnboundedReceiver};

    use super::{Access, Notification};

    /// Outside an app bundle (a development run, tests) the system ends the
    /// program that asks for it.
    fn center() -> Option<Retained<UNUserNotificationCenter>> {
        let bundle = NSBundle::mainBundle();
        bundle.bundleIdentifier()?;
        bundle
            .bundlePath()
            .to_string()
            .ends_with(".app")
            .then(UNUserNotificationCenter::currentNotificationCenter)
    }

    define_class!(
        #[unsafe(super(NSObject))]
        #[name = "AmadeusNotificationDelegate"]
        #[ivars = AppHandle]
        struct Delegate;

        unsafe impl NSObjectProtocol for Delegate {}

        unsafe impl UNUserNotificationCenterDelegate for Delegate {
            // The windows decide whether the person is looking; what they send
            // is shown even while the app is in front.
            #[unsafe(method(userNotificationCenter:willPresentNotification:withCompletionHandler:))]
            fn will_present(
                &self,
                _center: &UNUserNotificationCenter,
                _notification: &UNNotification,
                done: &DynBlock<dyn Fn(UNNotificationPresentationOptions)>,
            ) {
                done.call((UNNotificationPresentationOptions::Banner
                    | UNNotificationPresentationOptions::List
                    | UNNotificationPresentationOptions::Sound,));
            }

            #[unsafe(method(userNotificationCenter:didReceiveNotificationResponse:withCompletionHandler:))]
            fn did_receive(
                &self,
                _center: &UNUserNotificationCenter,
                response: &UNNotificationResponse,
                done: &DynBlock<dyn Fn()>,
            ) {
                let id = response.notification().request().identifier().to_string();
                super::opened(self.ivars(), chat_of(&id));
                done.call(());
            }
        }
    );

    /// The request's name carries the chat: "chat:<id>:<unique>", or "app:<unique>".
    pub(super) fn request_id(chat: Option<i64>, unique: &str) -> String {
        match chat {
            Some(chat) => format!("chat:{chat}:{unique}"),
            None => format!("app:{unique}"),
        }
    }

    pub(super) fn chat_of(id: &str) -> Option<i64> {
        id.strip_prefix("chat:")?.split(':').next()?.parse().ok()
    }

    // Two requests with one name would replace each other, also across restarts.
    fn unique() -> String {
        static COUNT: AtomicU64 = AtomicU64::new(0);
        let now = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map_or(0, |time| time.as_millis());
        format!("{now}-{}", COUNT.fetch_add(1, Ordering::Relaxed))
    }

    pub(super) fn begin(app: &AppHandle) {
        let Some(center) = center() else { return };
        let delegate = Delegate::alloc().set_ivars(app.clone());
        let delegate: Retained<Delegate> = unsafe { msg_send![super(delegate), init] };
        center.setDelegate(Some(ProtocolObject::from_ref(&*delegate)));
        // The center does not hold it; it is needed as long as the app runs.
        std::mem::forget(delegate);
    }

    /// Here a click starts the app again.
    pub(super) fn end(_app: &AppHandle) {}

    fn status(center: &UNUserNotificationCenter) -> UnboundedReceiver<Access> {
        let (send, receive) = unbounded_channel();
        let answer = RcBlock::new(move |settings: NonNull<UNNotificationSettings>| {
            // SAFETY: the system hands over a live object for the call.
            let status = unsafe { settings.as_ref() }.authorizationStatus();
            let _ = send.send(match status {
                UNAuthorizationStatus::NotDetermined => Access::Unasked,
                UNAuthorizationStatus::Denied => Access::Denied,
                _ => Access::Allowed,
            });
        });
        center.getNotificationSettingsWithCompletionHandler(&answer);
        receive
    }

    // Puts the question only if it was never answered.
    fn ask(center: &UNUserNotificationCenter) -> UnboundedReceiver<bool> {
        let (send, receive) = unbounded_channel();
        let answer = RcBlock::new(move |granted: Bool, _error: *mut NSError| {
            let _ = send.send(granted.as_bool());
        });
        center.requestAuthorizationWithOptions_completionHandler(
            UNAuthorizationOptions::Alert | UNAuthorizationOptions::Sound,
            &answer,
        );
        receive
    }

    fn add(
        center: &UNUserNotificationCenter,
        notification: &Notification,
    ) -> UnboundedReceiver<bool> {
        let content = UNMutableNotificationContent::new();
        content.setTitle(&NSString::from_str(&notification.title));
        content.setBody(&NSString::from_str(&notification.message));
        content.setSound(Some(&UNNotificationSound::defaultSound()));
        let request = UNNotificationRequest::requestWithIdentifier_content_trigger(
            &NSString::from_str(&request_id(notification.chat, &unique())),
            &content,
            None,
        );
        let (send, receive) = unbounded_channel();
        let answer = RcBlock::new(move |error: *mut NSError| {
            let _ = send.send(error.is_null());
        });
        center.addNotificationRequest_withCompletionHandler(&request, Some(&answer));
        receive
    }

    pub(super) async fn access(_app: &AppHandle, may_ask: bool) -> Access {
        if may_ask {
            let Some(mut answer) = center().map(|center| ask(&center)) else {
                return Access::Unavailable;
            };
            let _ = answer.recv().await;
        }
        let Some(mut answer) = center().map(|center| status(&center)) else {
            return Access::Unavailable;
        };
        answer.recv().await.unwrap_or(Access::Unavailable)
    }

    pub(super) async fn show(_app: &AppHandle, notification: Notification) -> Result<(), String> {
        let Some(mut allowed) = center().map(|center| ask(&center)) else {
            return Err("Bildirimler yalnız kurulu uygulamada gösterilir".into());
        };
        if allowed.recv().await != Some(true) {
            return Err("Bildirimlere izin verilmedi".into());
        }
        let Some(mut added) = center().map(|center| add(&center, &notification)) else {
            return Err("Bildirim gösterilemedi".into());
        };
        match added.recv().await {
            Some(true) => Ok(()),
            _ => Err("Bildirim gösterilemedi".into()),
        }
    }

    pub(super) fn settings_page(identifier: &str) -> Option<String> {
        Some(format!(
            "x-apple.systempreferences:com.apple.Notifications-Settings.extension?id={identifier}"
        ))
    }
}

#[cfg(windows)]
mod system {
    use std::collections::VecDeque;
    use std::sync::{Mutex, PoisonError};

    use tauri::AppHandle;
    use windows::core::{Interface, HSTRING, PCWSTR};
    use windows::Data::Xml::Dom::XmlDocument;
    use windows::Foundation::TypedEventHandler;
    use windows::Win32::System::Registry::{RegSetKeyValueW, HKEY_CURRENT_USER, REG_SZ};
    use windows::UI::Notifications::{
        NotificationSetting, ToastNotification, ToastNotificationManager, ToastNotifier,
        ToastTemplateType,
    };

    use super::{Access, Notification};

    /// A notification that is let go no longer reports its click.
    static SHOWN: Mutex<VecDeque<ToastNotification>> = Mutex::new(VecDeque::new());
    const KEPT: usize = 500;

    pub(super) fn begin(_app: &AppHandle) {}

    pub(super) fn end(app: &AppHandle) {
        let _ = ToastNotificationManager::History().and_then(|history| {
            history.ClearWithId(&HSTRING::from(app.config().identifier.as_str()))
        });
    }

    /// Windows shows notifications only of an app it knows: by the shortcut the
    /// installer made, or by this entry. Its answer about an app that never showed
    /// one is an error, which must not keep the first one back.
    pub(super) fn notifier(
        identifier: &str,
    ) -> windows::core::Result<(ToastNotifier, Option<NotificationSetting>)> {
        let notifier =
            ToastNotificationManager::CreateToastNotifierWithId(&HSTRING::from(identifier))?;
        let setting = notifier.Setting().ok();
        if setting.is_none() {
            introduce(identifier)?;
        }
        Ok((notifier, setting))
    }

    fn introduce(identifier: &str) -> windows::core::Result<()> {
        let key = format!("Software\\Classes\\AppUserModelId\\{identifier}");
        write_text(&key, "DisplayName", "Amadeus")?;
        // The icon can only be a file of its own.
        let Some(folder) = std::env::var_os("LOCALAPPDATA") else {
            return Ok(());
        };
        let folder = std::path::PathBuf::from(folder).join(identifier);
        let icon = folder.join("notification.png");
        let written = std::fs::create_dir_all(&folder)
            .and_then(|()| std::fs::write(&icon, include_bytes!("../icons/128x128.png")));
        match (written, icon.to_str()) {
            (Ok(()), Some(icon)) => write_text(&key, "IconUri", icon),
            _ => Ok(()),
        }
    }

    fn write_text(key: &str, name: &str, value: &str) -> windows::core::Result<()> {
        let (key, name) = (HSTRING::from(key), HSTRING::from(name));
        let value: Vec<u16> = value.encode_utf16().chain([0]).collect();
        // SAFETY: the strings end with a zero and outlive the call; the size is in bytes.
        unsafe {
            RegSetKeyValueW(
                HKEY_CURRENT_USER,
                PCWSTR(key.as_ptr()),
                PCWSTR(name.as_ptr()),
                REG_SZ.0,
                Some(value.as_ptr().cast()),
                (value.len() * 2) as u32,
            )
        }
        .ok()
    }

    /// The title and the text are put in as text, never as XML source.
    pub(super) fn document(title: &str, message: &str) -> windows::core::Result<XmlDocument> {
        let document =
            ToastNotificationManager::GetTemplateContent(ToastTemplateType::ToastText02)?;
        let lines = document.GetElementsByTagName(&HSTRING::from("text"))?;
        for (index, text) in [title, message].into_iter().enumerate() {
            // XML has no place for control characters; Windows refuses the whole text.
            let text: String = text
                .chars()
                .map(|c| if c.is_control() { ' ' } else { c })
                .collect();
            let node = document.CreateTextNode(&HSTRING::from(text))?;
            lines
                .Item(index as u32)?
                .AppendChild(&node.cast::<windows::Data::Xml::Dom::IXmlNode>()?)?;
        }
        Ok(document)
    }

    pub(super) fn post(
        identifier: &str,
        notification: &Notification,
        clicked: impl Fn() + Send + 'static,
    ) -> windows::core::Result<()> {
        let (notifier, _) = notifier(identifier)?;
        let toast = ToastNotification::CreateToastNotification(&document(
            &notification.title,
            &notification.message,
        )?)?;
        toast.Activated(&TypedEventHandler::new(move |_, _| {
            clicked();
            Ok(())
        }))?;
        notifier.Show(&toast)?;
        let mut shown = SHOWN.lock().unwrap_or_else(PoisonError::into_inner);
        if shown.len() == KEPT {
            shown.pop_front();
        }
        shown.push_back(toast);
        Ok(())
    }

    pub(super) async fn access(app: &AppHandle, _may_ask: bool) -> Access {
        let identifier = app.config().identifier.clone();
        tokio::task::spawn_blocking(move || match notifier(&identifier) {
            Ok((_, None | Some(NotificationSetting::Enabled))) => Access::Allowed,
            Ok(_) => Access::Denied,
            Err(_) => Access::Unavailable,
        })
        .await
        .unwrap_or(Access::Unavailable)
    }

    pub(super) async fn show(app: &AppHandle, notification: Notification) -> Result<(), String> {
        let app = app.clone();
        tokio::task::spawn_blocking(move || {
            let (handle, chat) = (app.clone(), notification.chat);
            post(&app.config().identifier, &notification, move || {
                super::opened(&handle, chat)
            })
            .map_err(|error| format!("Bildirim gösterilemedi: {}", error.code()))
        })
        .await
        .map_err(|_| "Bildirim görevi tamamlanamadı".to_owned())?
    }

    pub(super) fn settings_page(_identifier: &str) -> Option<String> {
        Some("ms-settings:notifications".into())
    }
}

#[cfg(not(any(target_os = "macos", windows)))]
mod system {
    use super::{Access, Notification};
    use tauri::AppHandle;

    pub(super) fn begin(_app: &AppHandle) {}

    pub(super) fn end(_app: &AppHandle) {}

    pub(super) async fn access(_app: &AppHandle, _may_ask: bool) -> Access {
        Access::Unavailable
    }

    pub(super) async fn show(_app: &AppHandle, notification: Notification) -> Result<(), String> {
        let _ = (notification.title, notification.message, notification.chat);
        Err("Bu sistemde bildirim yok".into())
    }

    pub(super) fn settings_page(_identifier: &str) -> Option<String> {
        None
    }
}

#[cfg(test)]
mod tests {
    #[test]
    fn notice_size_is_bounded() {
        assert!(super::check_size("Sohbet", "Testler geçti").is_ok());
        assert!(super::check_size(&"a".repeat(513), "x").is_err());
        assert!(super::check_size("x", &"a".repeat(2049)).is_err());
    }

    // Several windows follow one turn and each reports its notice: the first
    // report shows it, the others are told it was shown. Nothing is displayed
    // here, `show` only counts.
    #[test]
    fn one_notice_id_is_shown_once_however_many_windows_report_it() {
        let runtime = tokio::runtime::Builder::new_current_thread()
            .build()
            .unwrap();
        let claims = super::NoticeClaims::new();
        let shown = std::cell::Cell::new(0);
        let report = |id: &str| {
            runtime.block_on(super::notify_once(&claims, id, || async {
                shown.set(shown.get() + 1);
                Ok(())
            }))
        };
        assert_eq!(report("ntc_1"), Ok(true));
        assert_eq!(report("ntc_1"), Ok(false));
        assert_eq!(report("ntc_2"), Ok(true));
        assert_eq!(shown.get(), 2);
        assert!(report("").is_err());
        assert!(report(&"a".repeat(super::MAX_NOTICE_ID_BYTES + 1)).is_err());
        assert_eq!(shown.get(), 2);
    }

    #[test]
    fn a_notice_that_could_not_be_shown_is_not_tried_again() {
        let runtime = tokio::runtime::Builder::new_current_thread()
            .build()
            .unwrap();
        let claims = super::NoticeClaims::new();
        let failed = runtime.block_on(super::notify_once(&claims, "ntc_1", || async {
            Err("gösterilemedi".to_owned())
        }));
        assert!(failed.is_err());
        let again = runtime.block_on(super::notify_once(&claims, "ntc_1", || async { Ok(()) }));
        assert_eq!(again, Ok(false));
    }

    #[test]
    fn simultaneous_claims_of_one_id_have_one_winner() {
        let claims = super::NoticeClaims::new();
        let start = std::sync::Barrier::new(8);
        let winners = std::thread::scope(|scope| {
            let threads: Vec<_> = (0..8)
                .map(|_| {
                    scope.spawn(|| {
                        start.wait();
                        (0..200)
                            .filter(|id| claims.claim(&format!("ntc_{id}")))
                            .count()
                    })
                })
                .collect();
            threads
                .into_iter()
                .map(|thread| thread.join().unwrap())
                .sum::<usize>()
        });
        assert_eq!(winners, 200);
    }

    #[test]
    fn remembered_notice_ids_are_bounded_oldest_out_first() {
        let claims = super::NoticeClaims::new();
        for id in 0..=super::REMEMBERED_NOTICE_IDS {
            assert!(claims.claim(&format!("ntc_{id}")));
        }
        assert!(!claims.claim("ntc_1"));
        assert!(!claims.claim(&format!("ntc_{}", super::REMEMBERED_NOTICE_IDS)));
        assert!(claims.claim("ntc_0"));
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn a_click_finds_its_chat_again() {
        use super::system::{chat_of, request_id};
        assert_eq!(chat_of(&request_id(Some(42), "1-0")), Some(42));
        assert_eq!(chat_of(&request_id(Some(-7), "1-0")), Some(-7));
        assert_eq!(chat_of(&request_id(None, "1-0")), None);
        assert_eq!(chat_of("chat:x:1"), None);
    }

    // The same call the app makes. What is on the screen cannot be read here;
    // Windows took it when it is in its own list.
    #[cfg(windows)]
    #[test]
    fn notifications_on_windows_are_taken_with_their_text_unchanged() {
        use super::{system, Notification};
        use windows::core::HSTRING;
        let (title, message) = ("Bütçe <b> & \"x\"", "Bot izin bekliyor: ]]> 'Bash'\u{1}");
        let xml = system::document(title, message).unwrap();
        assert_eq!(
            xml.DocumentElement()
                .unwrap()
                .InnerText()
                .unwrap()
                .to_string(),
            format!("{title}{}", message.replace('\u{1}', " "))
        );
        const ID: &str = "app.amadeus.test";
        println!("setting: {:?}", system::notifier(ID).unwrap().1);
        let notification = Notification {
            title: title.into(),
            message: message.into(),
            chat: Some(1),
        };
        system::post(ID, &notification, || {}).unwrap();
        std::thread::sleep(std::time::Duration::from_secs(2));
        println!("setting after: {:?}", system::notifier(ID).unwrap().1);
        let history = windows::UI::Notifications::ToastNotificationManager::History().unwrap();
        let listed = history
            .GetHistoryWithId(&HSTRING::from(ID))
            .and_then(|list| list.Size());
        println!("listed: {listed:?}");
        let _ = history.ClearWithId(&HSTRING::from(ID));
        assert_eq!(listed, Ok(1));
    }
}
