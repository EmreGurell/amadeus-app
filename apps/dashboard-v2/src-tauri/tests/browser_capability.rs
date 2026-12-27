use std::{collections::BTreeMap, fs, path::Path};
use tauri::{
    ipc::{Origin, RuntimeAuthority},
    utils::{
        acl::{capability::Capability, manifest::Manifest, resolved::Resolved},
        platform::Target,
    },
};

fn policy() -> (BTreeMap<String, Manifest>, BTreeMap<String, Capability>) {
    let root = Path::new(env!("CARGO_MANIFEST_DIR"));
    let manifests = serde_json::from_str(
        &fs::read_to_string(root.join("gen/schemas/acl-manifests.json")).unwrap(),
    )
    .unwrap();
    let capabilities = fs::read_dir(root.join("capabilities"))
        .unwrap()
        .map(|entry| entry.unwrap().path())
        .filter(|path| path.extension().is_some_and(|ext| ext == "json"))
        .map(|path| {
            let capability: Capability =
                serde_json::from_str(&fs::read_to_string(path).unwrap()).unwrap();
            (capability.identifier.clone(), capability)
        })
        .collect();
    (manifests, capabilities)
}

#[test]
fn main_is_scoped_only_to_its_webview() {
    let (_, capabilities) = policy();
    let main = &capabilities["default"];
    assert!(
        main.windows.is_empty(),
        "window matching would grant every child access"
    );
    assert_eq!(main.webviews, ["main"]);
    assert!(main.local);
    assert!(main.remote.is_none());
}

#[test]
fn real_tauri_resolver_denies_every_granted_command_to_browser_children() {
    let (manifests, capabilities) = policy();
    let resolved = Resolved::resolve(&manifests, capabilities, Target::current()).unwrap();
    let commands: Vec<_> = resolved.allowed_commands.keys().cloned().collect();
    assert!(!commands.is_empty());
    let authority = tauri::runtime_authority!(manifests, resolved);
    assert!(authority
        .resolve_access("preview_open", "main", "main", &Origin::Local)
        .is_some());
    assert!(authority
        .resolve_access("preview_browser", "main", "main", &Origin::Local)
        .is_some());
    for child in ["browser-1", "browser-4294967295"] {
        for origin in [
            Origin::Local, // Even if a redirect reaches the dev/app origin.
            Origin::Remote {
                url: "https://example.com/".parse().unwrap(),
            },
            Origin::Remote {
                url: "https://studio.example.com/".parse().unwrap(),
            },
        ] {
            for command in &commands {
                assert!(authority
                    .resolve_access(command, "main", child, &origin)
                    .is_none());
            }
        }
    }
}

#[test]
fn adding_a_webview_selector_does_not_narrow_a_window_selector() {
    let (manifests, mut capabilities) = policy();
    let main = capabilities.get_mut("default").unwrap();
    main.windows = vec!["main".into()];
    main.webviews = vec!["main".into()];
    let resolved = Resolved::resolve(&manifests, capabilities, Target::current()).unwrap();
    let authority: RuntimeAuthority = tauri::runtime_authority!(manifests, resolved);
    assert!(authority
        .resolve_access("preview_open", "main", "browser-1", &Origin::Local)
        .is_some());
    assert!(authority
        .resolve_access(
            "preview_open",
            "main",
            "browser-1",
            &Origin::Remote {
                url: "https://example.com/".parse().unwrap(),
            }
        )
        .is_none());
}
