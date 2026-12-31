use std::{
    env,
    fs::{self, OpenOptions},
    io::Write,
    path::{Path, PathBuf},
};

use tauri::ipc::{InvokeBody, Request};

#[cfg(target_os = "macos")]
use std::process::{Command, Stdio};
#[cfg(any(target_os = "macos", test))]
use std::{
    collections::VecDeque,
    future::Future,
    sync::{Mutex, PoisonError},
};

const MAX_CLIPBOARD_BYTES: usize = 10 * 1024 * 1024;
const MAX_DOWNLOAD_BYTES: usize = 50 * 1024 * 1024;
const MAX_FILE_NAME_BYTES: usize = 200;
const MAX_FILE_EXTENSION_BYTES: usize = 20;
#[cfg(any(target_os = "macos", test))]
const MAX_NOTIFICATION_NAME_BYTES: usize = 256;

// The window shortens a notice before it sends it (agent-notice-alerts.ts);
// these only refuse what did not come through there.
#[cfg(any(target_os = "macos", test))]
const MAX_NOTICE_TITLE_BYTES: usize = 512;
#[cfg(any(target_os = "macos", test))]
const MAX_NOTICE_MESSAGE_BYTES: usize = 2048;
#[cfg(any(target_os = "macos", test))]
const MAX_NOTICE_ID_BYTES: usize = 128;
#[cfg(any(target_os = "macos", test))]
const REMEMBERED_NOTICE_IDS: usize = 500;

#[cfg(target_os = "macos")]
const NOTIFICATION_SCRIPT: &str =
    "on run argv\n display notification (item 1 of argv) with title (item 2 of argv)\nend run";

// The text and the title are argv data, never AppleScript source: quotes, slashes
// and newlines cannot introduce executable code, and after "--" a text that starts
// with a dash is not read as an osascript option.
#[cfg(target_os = "macos")]
fn notification_command(script: &str, message: &str, title: &str) -> Command {
    let mut command = Command::new("/usr/bin/osascript");
    command.args(["-e", script, "--", message, title]);
    command
}

#[cfg(target_os = "macos")]
async fn show_notification(message: String, title: String) -> Result<(), String> {
    tokio::task::spawn_blocking(move || {
        let status = notification_command(NOTIFICATION_SCRIPT, &message, &title)
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .status()
            .map_err(|error| format!("Bildirim başlatılamadı: {error}"))?;
        if !status.success() {
            return Err("Bildirim gösterilemedi".into());
        }
        Ok(())
    })
    .await
    .map_err(|_| "Bildirim görevi tamamlanamadı".to_owned())?
}

#[tauri::command]
pub async fn notify_subagent_approval(agent_name: String, tool_name: String) -> Result<(), String> {
    #[cfg(target_os = "macos")]
    {
        let message = approval_notification_message(&agent_name, &tool_name)?;
        show_notification(message, "Amadeus".into()).await
    }
    #[cfg(not(target_os = "macos"))]
    {
        let _ = (agent_name, tool_name);
        Ok(())
    }
}

// The notices this process has shown, by id. Every window runs in this process, so
// taking an id under the lock is what makes one notice one notification; the
// windows' own record in localStorage cannot (two can read it at the same time).
// It starts empty with the app: there the windows' record still holds.
#[cfg(any(target_os = "macos", test))]
struct NoticeClaims(Mutex<VecDeque<String>>);

#[cfg(any(target_os = "macos", test))]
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

#[cfg(target_os = "macos")]
static NOTICE_CLAIMS: NoticeClaims = NoticeClaims::new();

// False: the notice was already taken by another report of it. The id stays taken
// when showing fails, a notification is not tried twice.
#[cfg(any(target_os = "macos", test))]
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

// The model's short notice to the person (H7.3a, NotifyUser): the chat's name and the notice's own text. Both stay
// on this machine. Answers whether this call showed it.
#[tauri::command]
pub async fn notify_agent_notice(
    id: String,
    title: String,
    message: String,
) -> Result<bool, String> {
    #[cfg(target_os = "macos")]
    {
        check_notice_size(&title, &message)?;
        notify_once(&NOTICE_CLAIMS, &id, || show_notification(message, title)).await
    }
    #[cfg(not(target_os = "macos"))]
    {
        let _ = (id, title, message);
        Ok(false)
    }
}

#[cfg(any(target_os = "macos", test))]
fn check_notice_size(title: &str, message: &str) -> Result<(), String> {
    if title.len() > MAX_NOTICE_TITLE_BYTES || message.len() > MAX_NOTICE_MESSAGE_BYTES {
        return Err("Bildirimin başlığı veya metni çok uzun".into());
    }
    Ok(())
}

#[cfg(any(target_os = "macos", test))]
fn approval_notification_message(agent_name: &str, tool_name: &str) -> Result<String, String> {
    if agent_name.len() > MAX_NOTIFICATION_NAME_BYTES
        || tool_name.len() > MAX_NOTIFICATION_NAME_BYTES
    {
        return Err("Bildirimdeki ajan veya araç adı çok uzun".into());
    }
    Ok(format!("{agent_name} izin bekliyor: {tool_name}"))
}

#[tauri::command]
pub fn set_subagent_approval_badge(window: tauri::Window, count: u32) -> Result<(), String> {
    #[cfg(target_os = "macos")]
    {
        window
            .set_badge_count((count > 0).then_some(i64::from(count)))
            .map_err(|_| "Bekleyen izin rozeti güncellenemedi".to_owned())
    }
    #[cfg(not(target_os = "macos"))]
    {
        let _ = (window, count);
        Ok(())
    }
}

#[tauri::command]
pub fn desktop_home_dir() -> Result<String, String> {
    let path = env::var_os("HOME")
        .map(PathBuf::from)
        .filter(|path| path.is_absolute())
        .or_else(|| {
            env::var_os("USERPROFILE")
                .map(PathBuf::from)
                .filter(|path| path.is_absolute())
        })
        .ok_or_else(|| "Mutlak kullanıcı dizini bulunamadı".to_owned())?;
    Ok(path.to_string_lossy().into_owned())
}

#[tauri::command]
pub fn clipboard_write_text(text: String) -> Result<(), String> {
    if text.len() > MAX_CLIPBOARD_BYTES {
        return Err("Pano metni 10 MB sınırını aşıyor".into());
    }

    #[cfg(target_os = "macos")]
    {
        let mut child = Command::new("/usr/bin/pbcopy")
            .env("LANG", "en_US.UTF-8")
            .stdin(Stdio::piped())
            .spawn()
            .map_err(|error| format!("Pano komutu başlatılamadı: {error}"))?;
        child
            .stdin
            .as_mut()
            .ok_or_else(|| "Pano komutunun stdin akışı açılamadı".to_owned())?
            .write_all(text.as_bytes())
            .map_err(|error| format!("Pano metni yazılamadı: {error}"))?;
        drop(child.stdin.take());

        let status = child
            .wait()
            .map_err(|error| format!("Pano komutu tamamlanamadı: {error}"))?;
        if !status.success() {
            return Err(format!(
                "Pano komutu başarısız oldu (çıkış kodu: {})",
                status
                    .code()
                    .map_or_else(|| "bilinmiyor".to_owned(), |code| code.to_string())
            ));
        }
        return Ok(());
    }

    #[cfg(not(target_os = "macos"))]
    {
        let _ = text;
        Err("Pano yazma bu platformda desteklenmiyor".into())
    }
}

#[tauri::command]
pub fn save_download(request: Request<'_>) -> Result<String, String> {
    let bytes = match request.body() {
        InvokeBody::Raw(bytes) => bytes.as_slice(),
        InvokeBody::Json(_) => {
            return Err(
                "İndirme isteği ham ikili gövde içermelidir; JSON gövdesi desteklenmiyor".into(),
            );
        }
    };

    if bytes.len() > MAX_DOWNLOAD_BYTES {
        return Err("İndirilen dosya 50 MB sınırını aşıyor".into());
    }

    let encoded_file_name = request
        .headers()
        .get("x-amadeus-file-name")
        .ok_or_else(|| "İndirme dosya adı başlığı eksik".to_owned())?
        .to_str()
        .map_err(|_| "İndirme dosya adı başlığı geçersiz".to_owned())?;
    let file_name = percent_decode_utf8(encoded_file_name)?;

    let home = env::var_os("HOME").ok_or_else(|| "HOME ortam değişkeni bulunamadı".to_owned())?;
    if home.is_empty() {
        return Err("HOME ortam değişkeni boş".into());
    }
    let downloads_directory = PathBuf::from(home).join("Downloads");
    fs::create_dir_all(&downloads_directory)
        .map_err(|error| format!("İndirme klasörü oluşturulamadı: {error}"))?;

    let path = write_download(&downloads_directory, &file_name, bytes)?;
    Ok(path.to_string_lossy().into_owned())
}

fn sanitize_file_name(file_name: &str) -> Result<String, String> {
    let last_component = file_name.rsplit(['/', '\\']).next().unwrap_or_default();
    let mut sanitized: String = last_component
        .chars()
        .filter(|character| {
            *character != '/' && *character != '\\' && *character != '\0' && !character.is_control()
        })
        .collect();

    if cfg!(windows) {
        sanitized = windows_file_name(sanitized);
    }
    if sanitized.is_empty() {
        sanitized = "download".into();
    }
    if sanitized == "." || sanitized == ".." {
        return Err("Dosya adı '.' veya '..' olamaz".into());
    }
    if sanitized.len() > MAX_FILE_NAME_BYTES {
        sanitized = truncate_file_name(&sanitized);
    }
    Ok(sanitized)
}

#[cfg_attr(not(windows), allow(dead_code))]
fn windows_file_name(name: String) -> String {
    // Windows takes none of these; "a: b.md" would even write into a hidden part of a file "a".
    let name = name.replace(['<', '>', ':', '"', '|', '?', '*'], "-");
    let name = name.trim_end_matches([' ', '.']);
    // The names of devices, with any extension.
    let stem = name.split('.').next().unwrap_or_default().trim_end().to_ascii_uppercase();
    let numbered = |prefix| {
        stem.strip_prefix(prefix)
            .is_some_and(|rest: &str| rest.len() == 1 && matches!(rest.as_bytes()[0], b'1'..=b'9'))
    };
    if matches!(stem.as_str(), "CON" | "PRN" | "AUX" | "NUL") || numbered("COM") || numbered("LPT") {
        format!("_{name}")
    } else {
        name.to_owned()
    }
}

fn truncate_file_name(file_name: &str) -> String {
    let extension_start = file_name
        .rfind('.')
        .filter(|&dot_index| dot_index > 0 && dot_index < file_name.len() - 1);

    if let Some(dot_index) = extension_start {
        let extension = &file_name[dot_index..];
        if extension.len() <= MAX_FILE_EXTENSION_BYTES {
            let stem = truncate_at_char_boundary(
                &file_name[..dot_index],
                MAX_FILE_NAME_BYTES - extension.len(),
            );
            return format!("{stem}{extension}");
        }
    }

    truncate_at_char_boundary(file_name, MAX_FILE_NAME_BYTES).to_owned()
}

fn truncate_at_char_boundary(value: &str, max_bytes: usize) -> &str {
    let mut end = 0;
    for (index, character) in value.char_indices() {
        let next_end = index + character.len_utf8();
        if next_end > max_bytes {
            break;
        }
        end = next_end;
    }
    &value[..end]
}

fn percent_decode_utf8(value: &str) -> Result<String, String> {
    let encoded = value.as_bytes();
    let mut decoded = Vec::with_capacity(encoded.len());
    let mut index = 0;

    while index < encoded.len() {
        if encoded[index] == b'%' {
            if index + 2 >= encoded.len() {
                return Err("İndirme dosya adı başlığındaki yüzde kodlaması eksik".into());
            }
            let high = hex_value(encoded[index + 1]).ok_or_else(|| {
                "İndirme dosya adı başlığındaki yüzde kodlaması geçersiz".to_owned()
            })?;
            let low = hex_value(encoded[index + 2]).ok_or_else(|| {
                "İndirme dosya adı başlığındaki yüzde kodlaması geçersiz".to_owned()
            })?;
            decoded.push((high << 4) | low);
            index += 3;
        } else {
            decoded.push(encoded[index]);
            index += 1;
        }
    }

    String::from_utf8(decoded)
        .map_err(|_| "İndirme dosya adı başlığı geçerli UTF-8 içermiyor".into())
}

fn hex_value(value: u8) -> Option<u8> {
    match value {
        b'0'..=b'9' => Some(value - b'0'),
        b'a'..=b'f' => Some(value - b'a' + 10),
        b'A'..=b'F' => Some(value - b'A' + 10),
        _ => None,
    }
}

fn numbered_file_name(file_name: &str, number: u64) -> String {
    match file_name.rfind('.') {
        Some(dot_index) if dot_index > 0 && dot_index < file_name.len() - 1 => {
            format!(
                "{} ({number}){}",
                &file_name[..dot_index],
                &file_name[dot_index..]
            )
        }
        _ => format!("{file_name} ({number})"),
    }
}

pub(crate) fn write_download(
    directory: &Path,
    file_name: &str,
    bytes: &[u8],
) -> Result<PathBuf, String> {
    let file_name = sanitize_file_name(file_name)?;
    let mut number = 0_u64;

    loop {
        let candidate_name = if number == 0 {
            file_name.clone()
        } else {
            numbered_file_name(&file_name, number)
        };
        let path = directory.join(candidate_name);
        match OpenOptions::new().write(true).create_new(true).open(&path) {
            Ok(mut file) => {
                if let Err(error) = file.write_all(bytes) {
                    drop(file);
                    fs::remove_file(&path).map_err(|cleanup_error| {
                        format!(
                            "Dosya yazılamadı: {error}; kısmi dosya silinemedi: {cleanup_error}"
                        )
                    })?;
                    return Err(format!("Dosya yazılamadı: {error}"));
                }
                return Ok(path);
            }
            Err(error) if error.kind() == std::io::ErrorKind::AlreadyExists => {
                number = number
                    .checked_add(1)
                    .ok_or_else(|| "Boş bir dosya adı bulunamadı".to_owned())?;
            }
            Err(error) => return Err(format!("İndirme dosyası oluşturulamadı: {error}")),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::{percent_decode_utf8, sanitize_file_name, windows_file_name, write_download};
    use std::{
        fs,
        path::PathBuf,
        time::{SystemTime, UNIX_EPOCH},
    };

    #[test]
    fn a_name_windows_refuses_is_made_one_it_takes() {
        for (name, wanted) in [
            ("Plan: ne? <a|b>*.md", "Plan- ne- -a-b--.md"),
            ("not. ", "not"),
            ("con.txt", "_con.txt"),
            ("COM1", "_COM1"),
            ("COM12.md", "COM12.md"),
            ("Konu.md", "Konu.md"),
        ] {
            assert_eq!(windows_file_name(name.into()), wanted);
        }
    }

    #[test]
    fn notification_contains_only_agent_and_tool_names_as_data() {
        let agent = "Coder\"\\\n do shell script \"ignored\"";
        let message = super::approval_notification_message(agent, "bash").unwrap();
        assert_eq!(message, format!("{agent} izin bekliyor: bash"));
        assert!(super::approval_notification_message(&"a".repeat(257), "bash").is_err());
        #[cfg(target_os = "macos")]
        {
            assert!(super::NOTIFICATION_SCRIPT.contains("on run argv"));
            assert!(!super::NOTIFICATION_SCRIPT.contains(agent));
        }
    }

    #[test]
    fn notice_size_is_bounded() {
        assert!(super::check_notice_size("Sohbet", "Testler geçti").is_ok());
        assert!(super::check_notice_size(&"a".repeat(513), "x").is_err());
        assert!(super::check_notice_size("x", &"a".repeat(2049)).is_err());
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

    // The same command line as a notification, with a script that only returns its
    // arguments: nothing is shown, and a hostile text must come back unchanged.
    #[cfg(target_os = "macos")]
    #[test]
    fn notification_text_and_title_reach_the_script_as_plain_data() {
        let echo = "on run argv\n return (item 1 of argv) & \"|\" & (item 2 of argv) & \"|\" & (count of argv)\nend run";
        for (message, title) in [
            ("Testler geçti: ğüşıöç İ", "Paketleme"),
            (
                "x\" & (do shell script \"echo pwned\") & \"",
                "\" with title \"sahte",
            ),
            ("-e", "--"),
            (
                "-l JavaScript \\\" \\n",
                "satır\nend run\ndo shell script \"echo pwned\"",
            ),
        ] {
            let output = super::notification_command(echo, message, title)
                .env_clear()
                .output()
                .unwrap();
            assert!(output.status.success());
            assert_eq!(
                String::from_utf8(output.stdout).unwrap(),
                format!("{message}|{title}|2\n")
            );
        }
    }

    struct TemporaryDirectory(PathBuf);

    impl TemporaryDirectory {
        fn new() -> Self {
            let nonce = SystemTime::now()
                .duration_since(UNIX_EPOCH)
                .unwrap()
                .as_nanos();
            let path = std::env::temp_dir().join(format!("amadeus-download-{nonce}"));
            fs::create_dir(&path).unwrap();
            Self(path)
        }
    }

    impl Drop for TemporaryDirectory {
        fn drop(&mut self) {
            fs::remove_dir_all(&self.0).unwrap();
        }
    }

    #[test]
    fn sanitizes_download_names() {
        assert_eq!(
            sanitize_file_name("C:\\private/ab\0c\n.txt").unwrap(),
            "abc.txt"
        );
        assert_eq!(sanitize_file_name("folder/").unwrap(), "download");
        assert!(sanitize_file_name(".").is_err());
        assert!(sanitize_file_name("..").is_err());
        assert_eq!(sanitize_file_name(&"a".repeat(201)).unwrap().len(), 200);
    }

    #[test]
    fn truncates_multibyte_download_names_by_utf8_bytes() {
        let original_name = "界".repeat(86);
        let sanitized = sanitize_file_name(&original_name).unwrap();

        assert_eq!(sanitized, "界".repeat(66));
        assert!(sanitized.len() <= 200);

        let directory = TemporaryDirectory::new();
        let path = write_download(&directory.0, &original_name, b"data").unwrap();
        assert_eq!(path.file_name().unwrap().to_str().unwrap(), sanitized);
    }

    #[test]
    fn preserves_short_extension_when_truncating_long_download_name() {
        let sanitized = sanitize_file_name(&format!("{}.txt", "a".repeat(250))).unwrap();

        assert_eq!(sanitized, format!("{}.txt", "a".repeat(196)));
        assert_eq!(sanitized.len(), 200);
    }

    #[test]
    fn percent_decodes_download_name_header_as_utf8() {
        assert_eq!(
            percent_decode_utf8("report%20%C3%A7%C4%B1kt%C4%B1.txt").unwrap(),
            "report çıktı.txt"
        );
        assert_eq!(percent_decode_utf8("a+b").unwrap(), "a+b");
        assert!(percent_decode_utf8("bad%2").is_err());
        assert!(percent_decode_utf8("bad%GG").is_err());
        assert!(percent_decode_utf8("bad%FF").is_err());
    }

    #[test]
    fn writes_to_the_first_available_numbered_name() {
        let directory = TemporaryDirectory::new();
        fs::write(directory.0.join("report.txt"), b"old").unwrap();
        fs::write(directory.0.join("report (1).txt"), b"old").unwrap();

        let path = write_download(&directory.0, "report.txt", b"new").unwrap();

        assert_eq!(path.file_name().unwrap(), "report (2).txt");
        assert_eq!(fs::read(path).unwrap(), b"new");
    }
}
