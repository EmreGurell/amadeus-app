use serde::Serialize;
use serde_json::Value;
use std::{
    collections::BTreeMap,
    fs::{self, OpenOptions},
    io::{Read, Write},
    path::{Path, PathBuf},
    sync::atomic::{AtomicU64, Ordering},
};

const MAX_AVATAR_FILE_BYTES: u64 = 5 * 1024 * 1024;
const AVATAR_SUFFIXES: [&str; 5] = ["png", "jpg", "jpeg", "webp", "avatar.json"];
const BASE64URL_ALPHABET: &[u8; 64] =
    b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";
const BASE64_ALPHABET: &[u8; 64] =
    b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
static TEMP_FILE_COUNTER: AtomicU64 = AtomicU64::new(0);

#[derive(Serialize)]
#[serde(tag = "kind", rename_all = "kebab-case")]
pub enum StoredAvatar {
    Image {
        #[serde(rename = "dataUrl")]
        data_url: String,
    },
    Character {
        definition: Value,
    },
}

#[derive(Serialize)]
pub struct AvatarLibraryEntry {
    id: String,
    name: String,
    definition: Value,
}

#[tauri::command]
pub fn agent_avatar(agent_id: String) -> Result<Option<StoredAvatar>, String> {
    let encoded_id = encoded_agent_id(&agent_id)?;
    #[cfg(target_os = "windows")]
    {
        let _ = encoded_id;
        Ok(None)
    }
    #[cfg(not(target_os = "windows"))]
    {
        load_avatar(&encoded_id)
    }
}

#[tauri::command]
pub fn avatar_storage_available() -> bool {
    writable_avatar_directory().is_ok()
}

#[tauri::command]
pub fn agent_avatar_save_definition(agent_id: String, definition: Value) -> Result<(), String> {
    let encoded_id = encoded_agent_id(&agent_id)?;
    let bytes = serde_json::to_vec(&definition).map_err(|error| error.to_string())?;
    let definition = parse_avatar_definition(&bytes)?;
    let directory = writable_avatar_directory()?;
    save_agent_definition(&directory, &encoded_id, &definition)
}

#[tauri::command]
pub fn agent_avatar_save_image(
    agent_id: String,
    mime: String,
    base64: String,
) -> Result<(), String> {
    let encoded_id = encoded_agent_id(&agent_id)?;
    let (suffix, bytes) = decode_avatar_image(&mime, &base64)?;
    let directory = writable_avatar_directory()?;
    save_agent_image(&directory, &encoded_id, suffix, &bytes)
}

#[tauri::command]
pub fn agent_avatar_remove(agent_id: String) -> Result<(), String> {
    let encoded_id = encoded_agent_id(&agent_id)?;
    let directory = writable_avatar_directory()?;
    remove_agent_avatar(&directory, &encoded_id)
}

#[tauri::command]
pub fn avatar_library_list() -> Result<Vec<AvatarLibraryEntry>, String> {
    let Some(agent_directory) = avatar_directory() else {
        return Ok(Vec::new());
    };
    let library_directory = library_directory(&agent_directory)?;
    list_library_entries(&library_directory, &agent_directory)
}

#[tauri::command]
pub fn avatar_library_save(definition: Value) -> Result<String, String> {
    let bytes = serde_json::to_vec(&definition).map_err(|error| error.to_string())?;
    let definition = parse_avatar_definition(&bytes)?;
    let Some(agent_directory) = avatar_directory() else {
        return Err("Bu platformda avatar saklama kullanılamıyor".into());
    };
    let directory = library_directory(&agent_directory)?;
    save_library_definition(&directory, &definition)
}

#[tauri::command]
pub fn avatar_library_remove(id: String) -> Result<(), String> {
    if !is_library_id(&id) {
        return Err("Avatar kitaplığı kimliği geçersiz".into());
    }
    let Some(agent_directory) = avatar_directory() else {
        return Ok(());
    };
    let directory = library_directory(&agent_directory)?;
    remove_library_definition(&directory, &id)
}

fn encoded_agent_id(agent_id: &str) -> Result<String, String> {
    let length = agent_id.chars().count();
    if !(1..=128).contains(&length) {
        return Err("Ajan kimliği 1-128 karakter arasında olmalı".into());
    }
    Ok(encode_base64(
        agent_id.as_bytes(),
        BASE64URL_ALPHABET,
        false,
    ))
}

fn avatar_directory() -> Option<PathBuf> {
    if let Some(path) = std::env::var_os("AMADEUS_AVATAR_DIR") {
        return Some(PathBuf::from(path));
    }
    #[cfg(target_os = "macos")]
    {
        let home = std::env::var_os("HOME")?;
        // Legacy Electron userData dir, kept so existing avatars keep loading.
        return Some(
            PathBuf::from(home)
                .join("Library/Application Support/@amadeus/dashboard/agent-avatars"),
        );
    }
    #[cfg(not(target_os = "macos"))]
    None
}

fn writable_avatar_directory() -> Result<PathBuf, String> {
    #[cfg(target_os = "windows")]
    {
        return Err("Bu platformda avatar saklama kullanılamıyor".into());
    }
    #[cfg(not(target_os = "windows"))]
    {
        avatar_directory().ok_or_else(|| "Avatar saklama dizini kullanılamıyor".into())
    }
}

fn library_directory(agent_directory: &Path) -> Result<PathBuf, String> {
    let dashboard_directory = agent_directory
        .parent()
        .ok_or("Avatar kitaplığı dizini çözümlenemedi")?;
    Ok(dashboard_directory.join("avatar-library"))
}

fn avatar_path(directory: &Path, encoded_id: &str, suffix: &str) -> Result<PathBuf, String> {
    let path = directory.join(format!("{encoded_id}.{suffix}"));
    if path.parent() != Some(directory) {
        return Err("Avatar dosya yolu avatar dizininin dışında".into());
    }
    Ok(path)
}

fn load_avatar(encoded_id: &str) -> Result<Option<StoredAvatar>, String> {
    let Some(directory) = avatar_directory() else {
        return Ok(None);
    };
    if !directory.exists() {
        return Ok(None);
    }
    let canonical_directory = fs::canonicalize(&directory).map_err(|error| error.to_string())?;
    for suffix in AVATAR_SUFFIXES {
        let path = avatar_path(&directory, encoded_id, suffix)?;
        if !path.exists() {
            continue;
        }
        let canonical_path = fs::canonicalize(path).map_err(|error| error.to_string())?;
        if canonical_path.parent() != Some(canonical_directory.as_path()) {
            return Err("Avatar dosyası avatar dizininin dışında".into());
        }
        return read_avatar_file(&canonical_path, suffix).map(Some);
    }
    Ok(None)
}

fn read_avatar_file(path: &Path, suffix: &str) -> Result<StoredAvatar, String> {
    let file = fs::File::open(path).map_err(|error| error.to_string())?;
    if file.metadata().map_err(|error| error.to_string())?.len() > MAX_AVATAR_FILE_BYTES {
        return Err("Avatar dosyası 5 MB sınırını aşıyor".into());
    }
    let mut bytes = Vec::new();
    file.take(MAX_AVATAR_FILE_BYTES + 1)
        .read_to_end(&mut bytes)
        .map_err(|error| error.to_string())?;
    if bytes.len() as u64 > MAX_AVATAR_FILE_BYTES {
        return Err("Avatar dosyası 5 MB sınırını aşıyor".into());
    }
    if suffix == "avatar.json" {
        return parse_avatar_definition(&bytes)
            .map(|definition| StoredAvatar::Character { definition });
    }
    let mime = mime_for_suffix(suffix).ok_or("Avatar dosya türü desteklenmiyor")?;
    Ok(StoredAvatar::Image {
        data_url: format!(
            "data:{mime};base64,{}",
            encode_base64(&bytes, BASE64_ALPHABET, true)
        ),
    })
}

fn parse_avatar_definition(bytes: &[u8]) -> Result<Value, String> {
    if bytes.len() as u64 > MAX_AVATAR_FILE_BYTES {
        return Err("Avatar dosyası 5 MB sınırını aşıyor".into());
    }
    let definition: Value = serde_json::from_slice(bytes).map_err(|error| error.to_string())?;
    // The second schema is the old studio's: characters made there stay readable, and the app converts them.
    let valid = matches!(
        definition.get("schema").and_then(Value::as_str),
        Some("amadeus/avatar" | "bible-strong/avatar-definition")
    ) && definition.get("schemaVersion").and_then(Value::as_u64) == Some(1);
    if !valid {
        return Err("Geçerli bir .avatar.json dosyası seçin".into());
    }
    Ok(definition)
}

fn save_agent_definition(
    directory: &Path,
    encoded_id: &str,
    definition: &Value,
) -> Result<(), String> {
    let bytes = serde_json::to_vec(definition).map_err(|error| error.to_string())?;
    if bytes.len() as u64 > MAX_AVATAR_FILE_BYTES {
        return Err("Avatar dosyası 5 MB sınırını aşıyor".into());
    }
    parse_avatar_definition(&bytes)?;
    let path = avatar_path(directory, encoded_id, "avatar.json")?;
    write_atomic(directory, &path, &bytes)?;
    remove_other_agent_files(directory, encoded_id, Some("avatar.json"))
}

fn save_agent_image(
    directory: &Path,
    encoded_id: &str,
    suffix: &str,
    bytes: &[u8],
) -> Result<(), String> {
    if bytes.len() as u64 > MAX_AVATAR_FILE_BYTES {
        return Err("Avatar dosyası 5 MB sınırını aşıyor".into());
    }
    validate_image_signature(suffix, bytes)?;
    let path = avatar_path(directory, encoded_id, suffix)?;
    write_atomic(directory, &path, bytes)?;
    remove_other_agent_files(directory, encoded_id, Some(suffix))
}

fn remove_agent_avatar(directory: &Path, encoded_id: &str) -> Result<(), String> {
    remove_other_agent_files(directory, encoded_id, None)
}

fn remove_other_agent_files(
    directory: &Path,
    encoded_id: &str,
    keep_suffix: Option<&str>,
) -> Result<(), String> {
    for suffix in AVATAR_SUFFIXES {
        if keep_suffix == Some(suffix) {
            continue;
        }
        let path = avatar_path(directory, encoded_id, suffix)?;
        match fs::remove_file(path) {
            Ok(()) => {}
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
            Err(error) => return Err(error.to_string()),
        }
    }
    Ok(())
}

fn write_atomic(directory: &Path, path: &Path, bytes: &[u8]) -> Result<(), String> {
    fs::create_dir_all(directory).map_err(|error| error.to_string())?;
    let file_name = path
        .file_name()
        .ok_or("Avatar dosya adı geçersiz")?
        .to_string_lossy();
    let temp_path = directory.join(format!(
        ".{file_name}.tmp-{}-{}",
        std::process::id(),
        TEMP_FILE_COUNTER.fetch_add(1, Ordering::Relaxed)
    ));
    let mut temp_file = OpenOptions::new()
        .write(true)
        .create_new(true)
        .open(&temp_path)
        .map_err(|error| error.to_string())?;
    if let Err(error) = temp_file
        .write_all(bytes)
        .and_then(|()| temp_file.sync_all())
    {
        let _ = fs::remove_file(&temp_path);
        return Err(error.to_string());
    }
    drop(temp_file);
    if let Err(error) = fs::rename(&temp_path, path) {
        let _ = fs::remove_file(&temp_path);
        return Err(error.to_string());
    }
    Ok(())
}

fn decode_avatar_image(mime: &str, base64: &str) -> Result<(&'static str, Vec<u8>), String> {
    let suffix = match mime {
        "image/png" => "png",
        "image/jpeg" => "jpg",
        "image/webp" => "webp",
        _ => return Err("PNG, JPG veya WebP görsel seçin".into()),
    };
    let max_base64_length = ((MAX_AVATAR_FILE_BYTES + 2) / 3) * 4;
    if base64.len() as u64 > max_base64_length {
        return Err("Avatar dosyası 5 MB sınırını aşıyor".into());
    }
    let bytes = decode_base64(base64)?;
    if bytes.len() as u64 > MAX_AVATAR_FILE_BYTES {
        return Err("Avatar dosyası 5 MB sınırını aşıyor".into());
    }
    validate_image_signature(suffix, &bytes)?;
    Ok((suffix, bytes))
}

fn validate_image_signature(suffix: &str, bytes: &[u8]) -> Result<(), String> {
    let valid = match suffix {
        "png" => bytes.starts_with(b"\x89PNG\r\n\x1a\n"),
        "jpg" | "jpeg" => bytes.starts_with(&[0xff, 0xd8, 0xff]),
        "webp" => bytes.len() >= 12 && bytes.starts_with(b"RIFF") && &bytes[8..12] == b"WEBP",
        _ => false,
    };
    if valid {
        Ok(())
    } else {
        Err("Görsel içeriği seçilen PNG, JPG veya WebP türüyle eşleşmiyor".into())
    }
}

fn mime_for_suffix(suffix: &str) -> Option<&'static str> {
    match suffix {
        "png" => Some("image/png"),
        "jpg" | "jpeg" => Some("image/jpeg"),
        "webp" => Some("image/webp"),
        _ => None,
    }
}

fn decode_base64(input: &str) -> Result<Vec<u8>, String> {
    if input.len() % 4 != 0 {
        return Err("Görsel verisi Base64 biçiminde değil".into());
    }
    let mut output = Vec::with_capacity((input.len() / 4) * 3);
    let chunks = input.as_bytes().chunks_exact(4);
    let chunk_count = chunks.len();
    for (index, chunk) in chunks.enumerate() {
        let last = index + 1 == chunk_count;
        let first = base64_value(chunk[0]).ok_or("Görsel verisi Base64 biçiminde değil")?;
        let second = base64_value(chunk[1]).ok_or("Görsel verisi Base64 biçiminde değil")?;
        output.push((first << 2) | (second >> 4));
        if chunk[2] == b'=' {
            if !last || chunk[3] != b'=' {
                return Err("Görsel verisi Base64 biçiminde değil".into());
            }
            continue;
        }
        let third = base64_value(chunk[2]).ok_or("Görsel verisi Base64 biçiminde değil")?;
        output.push((second << 4) | (third >> 2));
        if chunk[3] == b'=' {
            if !last {
                return Err("Görsel verisi Base64 biçiminde değil".into());
            }
            continue;
        }
        let fourth = base64_value(chunk[3]).ok_or("Görsel verisi Base64 biçiminde değil")?;
        output.push((third << 6) | fourth);
    }
    Ok(output)
}

fn base64_value(byte: u8) -> Option<u8> {
    match byte {
        b'A'..=b'Z' => Some(byte - b'A'),
        b'a'..=b'z' => Some(byte - b'a' + 26),
        b'0'..=b'9' => Some(byte - b'0' + 52),
        b'+' => Some(62),
        b'/' => Some(63),
        _ => None,
    }
}

fn list_library_entries(
    library_directory: &Path,
    agent_directory: &Path,
) -> Result<Vec<AvatarLibraryEntry>, String> {
    let mut entries = BTreeMap::new();
    collect_definitions(library_directory, &mut entries)?;
    collect_definitions(agent_directory, &mut entries)?;
    Ok(entries.into_values().collect())
}

fn collect_definitions(
    directory: &Path,
    entries: &mut BTreeMap<String, AvatarLibraryEntry>,
) -> Result<(), String> {
    if !directory.exists() {
        return Ok(());
    }
    let canonical_directory = fs::canonicalize(directory).map_err(|error| error.to_string())?;
    for item in fs::read_dir(directory).map_err(|error| error.to_string())? {
        let item = item.map_err(|error| error.to_string())?;
        let path = item.path();
        if !item.file_name().to_string_lossy().ends_with(".avatar.json") {
            continue;
        }
        let canonical_path = fs::canonicalize(&path).map_err(|error| error.to_string())?;
        if canonical_path.parent() != Some(canonical_directory.as_path()) {
            return Err("Avatar dosyası avatar dizininin dışında".into());
        }
        let definition = read_definition(&canonical_path)?;
        let id = library_id(&definition)?;
        let name = definition
            .get("name")
            .and_then(Value::as_str)
            .filter(|name| !name.trim().is_empty())
            .map(str::to_owned)
            .unwrap_or_else(|| "Özel avatar".into());
        entries.entry(id.clone()).or_insert(AvatarLibraryEntry {
            id,
            name,
            definition,
        });
    }
    Ok(())
}

fn read_definition(path: &Path) -> Result<Value, String> {
    let file = fs::File::open(path).map_err(|error| error.to_string())?;
    if file.metadata().map_err(|error| error.to_string())?.len() > MAX_AVATAR_FILE_BYTES {
        return Err("Avatar dosyası 5 MB sınırını aşıyor".into());
    }
    let mut bytes = Vec::new();
    file.take(MAX_AVATAR_FILE_BYTES + 1)
        .read_to_end(&mut bytes)
        .map_err(|error| error.to_string())?;
    parse_avatar_definition(&bytes)
}

fn save_library_definition(directory: &Path, definition: &Value) -> Result<String, String> {
    let id = library_id(definition)?;
    let path = avatar_path(directory, &id, "avatar.json")?;
    if path.exists() {
        let existing = read_definition(&path)?;
        if existing != *definition {
            return Err("Avatar kitaplığı kimlik çakışması algılandı".into());
        }
    }
    let bytes = serde_json::to_vec(definition).map_err(|error| error.to_string())?;
    write_atomic(directory, &path, &bytes)?;
    Ok(id)
}

fn remove_library_definition(directory: &Path, id: &str) -> Result<(), String> {
    let path = avatar_path(directory, id, "avatar.json")?;
    match fs::remove_file(path) {
        Ok(()) => Ok(()),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(()),
        Err(error) => Err(error.to_string()),
    }
}

fn library_id(definition: &Value) -> Result<String, String> {
    let bytes = serde_json::to_vec(definition).map_err(|error| error.to_string())?;
    let hash = bytes.iter().fold(0xcbf29ce484222325_u64, |hash, byte| {
        (hash ^ u64::from(*byte)).wrapping_mul(0x100000001b3)
    });
    Ok(format!("avatar-{hash:016x}"))
}

fn is_library_id(id: &str) -> bool {
    id.strip_prefix("avatar-").is_some_and(|suffix| {
        suffix.len() == 16
            && suffix
                .bytes()
                .all(|byte| byte.is_ascii_hexdigit() && !byte.is_ascii_uppercase())
    })
}

fn encode_base64(bytes: &[u8], alphabet: &[u8; 64], padded: bool) -> String {
    let mut output = String::with_capacity(bytes.len().div_ceil(3) * 4);
    for chunk in bytes.chunks(3) {
        let first = chunk[0];
        output.push(alphabet[(first >> 2) as usize] as char);
        output.push(
            alphabet[(((first & 0b11) << 4) | chunk.get(1).copied().unwrap_or(0) >> 4) as usize]
                as char,
        );
        if let Some(second) = chunk.get(1) {
            output.push(
                alphabet
                    [(((*second & 0b1111) << 2) | chunk.get(2).copied().unwrap_or(0) >> 6) as usize]
                    as char,
            );
        } else if padded {
            output.push('=');
        }
        if let Some(third) = chunk.get(2) {
            output.push(alphabet[(third & 0b111111) as usize] as char);
        } else if padded {
            output.push('=');
        }
    }
    output
}

#[cfg(test)]
mod tests {
    use super::{
        avatar_path, decode_avatar_image, encode_base64, encoded_agent_id, list_library_entries,
        parse_avatar_definition, read_avatar_file, remove_agent_avatar, remove_library_definition,
        save_agent_definition, save_agent_image, save_library_definition, BASE64URL_ALPHABET,
        MAX_AVATAR_FILE_BYTES,
    };
    use serde_json::json;
    use std::{
        fs,
        path::{Path, PathBuf},
        time::{SystemTime, UNIX_EPOCH},
    };

    fn temp_directory(label: &str) -> PathBuf {
        let nonce = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .unwrap()
            .as_nanos();
        let path = std::env::temp_dir().join(format!("amadeus-avatar-{label}-{nonce}"));
        fs::create_dir_all(&path).unwrap();
        path
    }

    fn valid_definition() -> serde_json::Value {
        json!({"schema":"amadeus/avatar","schemaVersion":1,"name":"Nova"})
    }

    #[test]
    fn encodes_agent_ids_as_unpadded_base64url_and_contains_paths() {
        assert_eq!(encoded_agent_id("test").unwrap(), "dGVzdA");
        assert_eq!(encode_base64(&[255, 255], BASE64URL_ALPHABET, false), "__8");
        assert!(encoded_agent_id("").is_err());
        assert!(encoded_agent_id(&"a".repeat(129)).is_err());
        let encoded = encoded_agent_id("../../outside").unwrap();
        let path = avatar_path(Path::new("/avatars"), &encoded, "png").unwrap();
        assert_eq!(path.parent(), Some(Path::new("/avatars")));
    }

    #[test]
    fn validates_the_definition_schema_and_size() {
        let valid = br#"{"schema":"amadeus/avatar","schemaVersion":1}"#;
        let old_studio = br#"{"schema":"bible-strong/avatar-definition","schemaVersion":1}"#;
        let invalid = br#"{"schema":"other","schemaVersion":1}"#;
        assert!(parse_avatar_definition(valid).is_ok());
        assert!(parse_avatar_definition(old_studio).is_ok());
        assert!(parse_avatar_definition(invalid).is_err());
        let oversized = vec![b' '; MAX_AVATAR_FILE_BYTES as usize + 1];
        assert!(parse_avatar_definition(&oversized).is_err());
    }

    #[test]
    fn saves_and_removes_agent_avatars_atomically_and_replaces_images() {
        let directory = temp_directory("agent");
        let encoded = encoded_agent_id("reviewer").unwrap();
        let old_image = directory.join(format!("{encoded}.png"));
        fs::write(&old_image, b"old image").unwrap();
        save_agent_definition(&directory, &encoded, &valid_definition()).unwrap();
        assert!(!old_image.exists());
        assert!(directory.join(format!("{encoded}.avatar.json")).exists());

        let png = b"\x89PNG\r\n\x1a\ncontent";
        save_agent_image(&directory, &encoded, "png", png).unwrap();
        assert!(!directory.join(format!("{encoded}.avatar.json")).exists());
        assert!(directory.join(format!("{encoded}.png")).exists());
        remove_agent_avatar(&directory, &encoded).unwrap();
        assert!(!directory.join(format!("{encoded}.png")).exists());
        fs::remove_dir_all(directory).unwrap();
    }

    #[test]
    fn rejects_bad_image_content_and_enforces_size_limit() {
        assert!(decode_avatar_image("image/png", "bm90IGEgcG5n").is_err());
        let oversized = vec![0; MAX_AVATAR_FILE_BYTES as usize + 1];
        let base64 = encode_base64(&oversized, super::BASE64_ALPHABET, true);
        assert!(decode_avatar_image("image/png", &base64).is_err());
    }

    #[test]
    fn saves_lists_deduplicated_library_definitions_and_removes_them() {
        let root = temp_directory("library");
        let library = root.join("avatar-library");
        let agents = root.join("agent-avatars");
        let definition = valid_definition();
        let id = save_library_definition(&library, &definition).unwrap();
        let encoded = encoded_agent_id("reviewer").unwrap();
        save_agent_definition(&agents, &encoded, &definition).unwrap();

        let entries = list_library_entries(&library, &agents).unwrap();
        assert_eq!(entries.len(), 1);
        assert_eq!(entries[0].id, id);
        assert_eq!(entries[0].name, "Nova");
        remove_library_definition(&library, &id).unwrap();
        assert!(library.join(format!("{id}.avatar.json")).exists() == false);
        assert!(list_library_entries(&library, &agents).unwrap().len() == 1);
        fs::remove_dir_all(root).unwrap();
    }

    #[test]
    fn loads_files_up_to_five_megabytes_and_rejects_larger_files() {
        let path =
            std::env::temp_dir().join(format!("amadeus-avatar-size-{}.png", std::process::id()));
        let exact_bytes = {
            let mut bytes = vec![0; MAX_AVATAR_FILE_BYTES as usize];
            bytes[..8].copy_from_slice(b"\x89PNG\r\n\x1a\n");
            bytes
        };
        fs::write(&path, exact_bytes).unwrap();
        let exact_limit = read_avatar_file(&path, "png");
        fs::write(&path, vec![0; MAX_AVATAR_FILE_BYTES as usize + 1]).unwrap();
        let over_limit = read_avatar_file(&path, "png");
        fs::remove_file(path).unwrap();
        assert!(exact_limit.is_ok());
        assert!(matches!(over_limit, Err(error) if error == "Avatar dosyası 5 MB sınırını aşıyor"));
    }
}
