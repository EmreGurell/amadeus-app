use std::{
    env,
    fs::{self, OpenOptions},
    io::Write,
    path::{Path, PathBuf},
};

use tauri::ipc::{InvokeBody, Request};

#[cfg(target_os = "macos")]
use std::process::{Command, Stdio};

const MAX_CLIPBOARD_BYTES: usize = 10 * 1024 * 1024;
const MAX_DOWNLOAD_BYTES: usize = 50 * 1024 * 1024;
const MAX_FILE_NAME_BYTES: usize = 200;
const MAX_FILE_EXTENSION_BYTES: usize = 20;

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
