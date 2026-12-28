//! S3: the servers this app knows (Settings > Sunucular).
//!
//! The environment is chosen per chat (the chip above the composer): the
//! implicit "Bu bilgisayar" and any saved server. A chat on a server lives on that
//! server. This file holds only names and addresses and the one setting "which
//! environment new chats start in"; sessions stay in the Keychain under the
//! server's address (auth.rs), so removing an entry is one place to forget
//! them.
use crate::connection::server_origin;
use serde::{Deserialize, Serialize};
use std::path::{Path, PathBuf};
use std::sync::Mutex;

#[cfg(not(feature = "standalone"))]
const CONNECTIONS_FILE: &str = ".amadeus/desktop/connections.json";
#[cfg(feature = "standalone")]
const CONNECTIONS_FILE: &str = ".amadeus/app/connections.json";
// Before S3 the app remembered the one server it was switched to in this file.
#[cfg(not(feature = "standalone"))]
const LEGACY_FILE: &str = ".amadeus/desktop/connection.json";
#[cfg(feature = "standalone")]
const LEGACY_FILE: &str = ".amadeus/app/connection.json";
const LEGACY_ID: &str = "imported";
pub(crate) const LOCAL_ID: &str = "local";
const MAX_SERVERS: usize = 20;
const MAX_NAME_CHARS: usize = 40;

// Every read-modify-write of the file goes through this one lock.
static STORE_LOCK: Mutex<()> = Mutex::new(());

#[derive(Clone, Deserialize, Serialize, Debug, PartialEq)]
pub(crate) struct Saved {
    pub(crate) id: String,
    pub(crate) name: String,
    pub(crate) url: String,
}

#[derive(Clone, Deserialize, Serialize, Debug, PartialEq, Default)]
pub(crate) struct Store {
    #[serde(default)]
    pub(crate) servers: Vec<Saved>,
    /// Where new chats start: a server id, or None for this Mac.
    #[serde(default)]
    pub(crate) default_env: Option<String>,
}

#[derive(Deserialize)]
struct LegacyConnection {
    backend_url: String,
}

/// Server ids are short lowercase letters and digits (`new_id` makes hex),
/// and ride in attachment URLs and headers; `local` is this Mac and is no
/// server's id.
pub(crate) fn valid_server_id(id: &str) -> bool {
    (1..=32).contains(&id.len()) && id.bytes().all(|byte| byte.is_ascii_lowercase() || byte.is_ascii_digit())
}

/// A name the user can read in a list: trimmed, one line, not empty, short.
pub(crate) fn clean_name(raw: &str) -> Result<String, String> {
    let name = raw.trim();
    if name.is_empty() {
        return Err("Bağlantıya bir ad ver".into());
    }
    if name.chars().count() > MAX_NAME_CHARS || name.chars().any(char::is_control) {
        return Err(format!("Ad en fazla {MAX_NAME_CHARS} karakter olabilir"));
    }
    Ok(name.to_owned())
}

impl Store {
    /// What a file on disk may say is not trusted: entries that are not valid
    /// server addresses, repeats, and a default that names nothing are dropped.
    fn sanitized(mut self) -> Self {
        let mut ids: Vec<String> = Vec::new();
        let mut urls: Vec<String> = Vec::new();
        let mut names: Vec<String> = Vec::new();
        self.servers.retain(|saved| {
            let valid = saved.id != LOCAL_ID
                && valid_server_id(&saved.id)
                && clean_name(&saved.name).is_ok()
                && server_origin(&saved.url).is_ok_and(|origin| origin == saved.url)
                && !ids.contains(&saved.id)
                && !urls.contains(&saved.url)
                && !names.contains(&saved.name.to_lowercase());
            if valid {
                ids.push(saved.id.clone());
                urls.push(saved.url.clone());
                names.push(saved.name.to_lowercase());
            }
            valid
        });
        self.servers.truncate(MAX_SERVERS);
        if self.default_env.as_deref().is_some_and(|id| id == LOCAL_ID || self.find(id).is_none()) {
            self.default_env = None;
        }
        self
    }

    pub(crate) fn find(&self, id: &str) -> Option<&Saved> {
        self.servers.iter().find(|saved| saved.id == id)
    }

    pub(crate) fn find_url(&self, url: &str) -> Option<&Saved> {
        self.servers.iter().find(|saved| saved.url == url)
    }

    /// Names and addresses are each listed once. Refuses a repeat, naming the
    /// entry that has it; `except` is the entry being edited.
    fn ensure_unique(&self, name: Option<&str>, url: Option<&str>, except: Option<&str>) -> Result<(), String> {
        let other = |saved: &&Saved| Some(saved.id.as_str()) != except;
        if let Some(url) = url {
            if let Some(saved) = self.servers.iter().filter(other).find(|saved| saved.url == url) {
                return Err(format!("Bu adres zaten kayıtlı: {}", saved.name));
            }
        }
        if let Some(name) = name {
            if self.servers.iter().filter(other).any(|saved| saved.name.to_lowercase() == name.to_lowercase()) {
                return Err("Bu adda bir sunucu zaten var".into());
            }
        }
        Ok(())
    }

    /// Adds a server; `url` is an origin from `server_origin`.
    pub(crate) fn add(&mut self, id: String, name: &str, url: &str) -> Result<(), String> {
        let name = clean_name(name)?;
        self.ensure_unique(Some(&name), Some(url), None)?;
        if self.servers.len() >= MAX_SERVERS {
            return Err(format!("En fazla {MAX_SERVERS} sunucu kaydedilebilir"));
        }
        self.servers.push(Saved { id, name, url: url.to_owned() });
        Ok(())
    }

    pub(crate) fn rename(&mut self, id: &str, name: &str) -> Result<(), String> {
        let name = clean_name(name)?;
        self.ensure_unique(Some(&name), None, Some(id))?;
        let saved = self.servers.iter_mut().find(|saved| saved.id == id).ok_or("Sunucu bulunamadı")?;
        saved.name = name;
        Ok(())
    }

    /// Removes a server; the default environment goes back to this Mac if it
    /// was that server.
    pub(crate) fn remove(&mut self, id: &str) -> Result<Saved, String> {
        let index = self.servers.iter().position(|saved| saved.id == id).ok_or("Sunucu bulunamadı")?;
        let removed = self.servers.remove(index);
        if self.default_env.as_deref() == Some(id) {
            self.default_env = None;
        }
        Ok(removed)
    }

    pub(crate) fn set_default_env(&mut self, id: &str) -> Result<(), String> {
        if id != LOCAL_ID && self.find(id).is_none() {
            return Err("Sunucu bulunamadı".into());
        }
        self.default_env = (id != LOCAL_ID).then(|| id.to_owned());
        Ok(())
    }

    /// The environment new chats start in: a server id, or `local`.
    pub(crate) fn default_env_id(&self) -> &str {
        self.default_env.as_deref().unwrap_or(LOCAL_ID)
    }
}

fn store_path(home: &Path) -> PathBuf {
    home.join(CONNECTIONS_FILE)
}

fn legacy_path(home: &Path) -> PathBuf {
    home.join(LEGACY_FILE)
}

/// The saved servers; a missing or unreadable file reads as an empty list. The
/// file of the one-server era is read as a single entry.
pub(crate) fn read_store(home: &Path) -> Store {
    if let Ok(raw) = std::fs::read_to_string(store_path(home)) {
        return serde_json::from_str::<Store>(&raw).map(Store::sanitized).unwrap_or_default();
    }
    let legacy = std::fs::read_to_string(legacy_path(home))
        .ok()
        .and_then(|raw| serde_json::from_str::<LegacyConnection>(&raw).ok())
        .and_then(|legacy| server_origin(&legacy.backend_url).ok());
    let Some(url) = legacy else { return Store::default() };
    let name = reqwest::Url::parse(&url).ok().and_then(|url| url.host_str().map(str::to_owned)).unwrap_or_else(|| url.clone());
    Store {
        servers: vec![Saved { id: LEGACY_ID.into(), name: name.chars().take(MAX_NAME_CHARS).collect(), url }],
        default_env: None,
    }
    .sanitized()
}

fn write_store(home: &Path, store: &Store) -> Result<(), String> {
    let path = store_path(home);
    let fail = |_| "Sunucu listesi kaydedilemedi".to_owned();
    std::fs::create_dir_all(path.parent().ok_or("Sunucu listesi kaydedilemedi")?).map_err(fail)?;
    let body = serde_json::to_string(store).map_err(|_| "Sunucu listesi kaydedilemedi")?;
    // Write then rename, so a crash never leaves half a file.
    let temp = path.with_extension("json.tmp");
    std::fs::write(&temp, body).map_err(fail)?;
    std::fs::rename(&temp, &path).map_err(fail)?;
    // The list now holds what the old file did.
    let _ = std::fs::remove_file(legacy_path(home));
    Ok(())
}

/// Reads the list, lets `change` edit it, stores it, and hands the stored
/// list to `publish`, all under one lock: two changes at once reach the disk
/// and `publish` in the same order. Nothing is stored or published when
/// `change` fails.
pub(crate) fn update_store<T>(
    home: &Path,
    change: impl FnOnce(&mut Store) -> Result<T, String>,
    publish: impl FnOnce(&Store),
) -> Result<T, String> {
    let _guard = STORE_LOCK.lock().unwrap_or_else(|poisoned| poisoned.into_inner());
    let mut store = read_store(home);
    let result = change(&mut store)?;
    write_store(home, &store)?;
    publish(&store);
    Ok(result)
}

/// A fresh id for a new entry.
pub(crate) fn new_id() -> Result<String, String> {
    let bytes = crate::google_auth::random_bytes::<6>()?;
    Ok(bytes.iter().map(|byte| format!("{byte:02x}")).collect())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn temp_home(name: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!("amadeus-store-{name}-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        dir
    }

    fn with_two() -> Store {
        let mut store = Store::default();
        store.add("a1".into(), "Atölye", "https://one.example.test").unwrap();
        store.add("b2".into(), "Ev", "https://two.example.test:8443").unwrap();
        store
    }

    #[test]
    fn an_address_or_a_name_cannot_be_added_twice() {
        let mut store = with_two();
        let error = store.add("c3".into(), "Başka ad", "https://one.example.test").unwrap_err();
        assert!(error.contains("Atölye"), "{error}");
        assert!(store.add("c3".into(), "ATÖLYE", "https://three.example.test").is_err());
        assert!(store.add("c3".into(), "ev", "https://three.example.test").is_err());
        assert_eq!(store.servers.len(), 2);
    }

    #[test]
    fn names_are_checked() {
        for bad in ["", "   ", "a\nb", &"x".repeat(41)] {
            assert!(clean_name(bad).is_err(), "{bad:?} should be refused");
        }
        assert_eq!(clean_name("  Ev sunucusu ").unwrap(), "Ev sunucusu");
        let mut store = with_two();
        assert!(store.rename("a1", " ").is_err());
        assert!(store.rename("a1", "Ev").is_err());
        // Keeping its own name (or changing its case) is not a repeat.
        store.rename("a1", "atölye").unwrap();
        store.rename("a1", "Yeni ad").unwrap();
        assert_eq!(store.find("a1").unwrap().name, "Yeni ad");
        assert!(store.rename("zz", "Ad").is_err());
    }

    #[test]
    fn new_chats_start_on_this_mac_unless_a_server_is_chosen() {
        let mut store = with_two();
        assert_eq!(store.default_env_id(), LOCAL_ID);
        store.set_default_env("b2").unwrap();
        assert_eq!(store.default_env_id(), "b2");
        assert!(store.set_default_env("zz").is_err());
        store.set_default_env(LOCAL_ID).unwrap();
        assert_eq!(store.default_env_id(), LOCAL_ID);
    }

    #[test]
    fn removing_a_server_sends_the_default_back_to_this_mac() {
        let mut store = with_two();
        store.set_default_env("a1").unwrap();
        let removed = store.remove("a1").unwrap();
        assert_eq!(removed.url, "https://one.example.test");
        assert_eq!(store.default_env_id(), LOCAL_ID);
        assert_eq!(store.servers.len(), 1);
        assert!(store.remove("a1").is_err());
    }

    #[test]
    fn the_list_round_trips_and_a_failed_change_stores_nothing() {
        let home = temp_home("roundtrip");
        assert_eq!(read_store(&home), Store::default());
        update_store(&home, |store| store.add("a1".into(), "Atölye", "https://one.example.test"), |_| {}).unwrap();
        let failed = update_store(&home, |store| {
            store.add("b2".into(), "Ev", "https://two.example.test")?;
            Err::<(), _>("olmadı".into())
        }, |_| panic!("a failed change publishes nothing"));
        assert!(failed.is_err());
        assert_eq!(read_store(&home).servers.len(), 1);
        let _ = std::fs::remove_dir_all(&home);
    }

    #[test]
    fn a_hand_edited_file_cannot_smuggle_in_bad_entries() {
        let home = temp_home("sanitize");
        std::fs::create_dir_all(store_path(&home).parent().unwrap()).unwrap();
        std::fs::write(
            store_path(&home),
            r#"{"servers":[
                {"id":"a1","name":"Iyi","url":"https://one.example.test"},
                {"id":"a1","name":"Aynı kimlik","url":"https://three.example.test"},
                {"id":"b2","name":"Aynı adres","url":"https://one.example.test"},
                {"id":"c3","name":"Düz http","url":"http://evil.example.test"},
                {"id":"local","name":"Taklit","url":"https://four.example.test"},
                {"id":"e5","name":"IYI","url":"https://six.example.test"},
                {"id":"d4","name":"","url":"https://five.example.test"},
                {"id":"server-one","name":"Tire","url":"https://seven.example.test"}],
              "default_env":"gone"}"#,
        )
        .unwrap();
        let store = read_store(&home);
        assert_eq!(store.servers.iter().map(|saved| saved.id.as_str()).collect::<Vec<_>>(), ["a1"]);
        assert_eq!(store.default_env, None);
        std::fs::write(store_path(&home), "not json").unwrap();
        assert_eq!(read_store(&home), Store::default());
        let _ = std::fs::remove_dir_all(&home);
    }

    #[test]
    fn the_one_server_file_of_before_is_read_as_a_single_server() {
        let home = temp_home("legacy");
        std::fs::create_dir_all(legacy_path(&home).parent().unwrap()).unwrap();
        std::fs::write(legacy_path(&home), r#"{"backend_url":"https://one.example.test"}"#).unwrap();
        let store = read_store(&home);
        assert_eq!(store.servers.len(), 1);
        assert_eq!(store.servers[0].name, "one.example.test");
        assert_eq!(store.default_env_id(), LOCAL_ID);
        // The first change writes the new file and retires the old one.
        update_store(&home, |store| store.set_default_env(LEGACY_ID), |_| {}).unwrap();
        assert!(store_path(&home).exists() && !legacy_path(&home).exists());
        assert_eq!(read_store(&home).default_env_id(), LEGACY_ID);
        // An old file naming a refused address is ignored, as before.
        let other = temp_home("legacy-bad");
        std::fs::create_dir_all(legacy_path(&other).parent().unwrap()).unwrap();
        std::fs::write(legacy_path(&other), r#"{"backend_url":"http://evil.example.test"}"#).unwrap();
        assert_eq!(read_store(&other), Store::default());
        let _ = std::fs::remove_dir_all(&home);
        let _ = std::fs::remove_dir_all(&other);
    }
}
