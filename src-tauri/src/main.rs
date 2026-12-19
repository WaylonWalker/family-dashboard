use std::sync::{
    atomic::{AtomicBool, Ordering},
    Arc, Mutex,
};
use tauri::{webview::Color, Manager, WebviewUrl, WebviewWindowBuilder};

#[cfg(target_os = "linux")]
mod controller;

struct HomeBrief(Mutex<String>);

const FAMILY_HQ: &str = "https://family.waylonwalker.com/kiosk";
// The pairing route also redirects an already paired display to its named kiosk.
const BACKGROUND_TV: &str = "https://tv.wayl.one/pair";
const NAVIGATION: &str = include_str!("../../deck-app/navigation.js");
const BACK_PATH: &str = "/__family_hq_deck_back";
const SWITCH_PATH: &str = "/__family_hq_deck_switch";
const BRIEF_PATH: &str = "/__family_hq_deck_brief";
const BRIEF: &str = include_str!("../../deck-app/brief.js");
const UPDATE_PATH: &str = "/__family_hq_deck_update";

fn allowed_url(label: &str, url: &tauri::Url) -> bool {
    match label {
        "main" => {
            (url.scheme() == "tauri" && url.host_str() == Some("localhost"))
                || (matches!(url.scheme(), "http" | "https")
                    && url.host_str() == Some("tauri.localhost"))
        }
        "family-hq" => {
            url.scheme() == "https"
                && url.host_str() == Some("family.waylonwalker.com")
                && url.port().is_none()
        }
        "background-tv" => {
            url.scheme() == "https" && url.host_str() == Some("tv.wayl.one") && url.port().is_none()
        }
        _ => false,
    }
}

fn is_launcher(window: &tauri::WebviewWindow) -> bool {
    window.label() == "main" && window.url().is_ok_and(|url| allowed_url("main", &url))
}

#[tauri::command]
fn deck_version(window: tauri::WebviewWindow) -> Result<&'static str, String> {
    if !is_launcher(&window) {
        return Err("launcher only".into());
    }
    Ok(env!("CARGO_PKG_VERSION"))
}

fn installed_launcher() -> Result<std::path::PathBuf, String> {
    let data = std::env::var_os("XDG_DATA_HOME")
        .filter(|value| !value.is_empty())
        .map(std::path::PathBuf::from)
        .or_else(|| {
            std::env::var_os("HOME").map(|home| std::path::PathBuf::from(home).join(".local/share"))
        })
        .filter(|path| path.is_absolute())
        .ok_or("Could not find the user data directory.")?;
    let root = data.join("family-hq");
    let launcher = root.join("bin/family-hq-deck");
    if !root.join("update.json").is_file() || !launcher.is_file() {
        return Err("Install Family HQ Deck from family.waylonwalker.com/deck first.".into());
    }
    let active = std::env::var_os("APPIMAGE")
        .map(std::path::PathBuf::from)
        .and_then(|path| path.canonicalize().ok());
    let releases = root.join("releases").canonicalize().ok();
    if !matches!((active, releases), (Some(path), Some(releases)) if path.starts_with(&releases)) {
        return Err("Open the installed Family HQ Deck from your application menu.".into());
    }
    Ok(launcher)
}

#[tauri::command]
async fn check_update(window: tauri::WebviewWindow) -> Result<String, String> {
    if !is_launcher(&window) {
        return Err("launcher only".into());
    }
    stage_update().await
}

async fn stage_update() -> Result<String, String> {
    let launcher = installed_launcher()?;
    let result = tauri::async_runtime::spawn_blocking(move || {
        std::process::Command::new(launcher)
            .args(["update", "--stage-only"])
            .output()
    })
    .await
    .map_err(|error| error.to_string())?
    .map_err(|error| error.to_string())?;
    if !result.status.success() {
        return Err("Update check failed. Check your connection and try again.".into());
    }
    if result.stdout.is_empty() {
        Ok("No newer release to download.".into())
    } else {
        Ok("Update ready. It will apply the next time you open Family HQ Deck.".into())
    }
}

#[tauri::command]
fn uninstall(app: tauri::AppHandle, window: tauri::WebviewWindow) -> Result<(), String> {
    if !is_launcher(&window) {
        return Err("launcher only".into());
    }
    if app.get_webview_window("family-hq").is_some()
        || app.get_webview_window("background-tv").is_some()
    {
        return Err("Return from the open kiosk before uninstalling.".into());
    }
    installed_launcher()?;
    std::process::Command::new("/bin/sh")
        .args([
            "-c",
            include_str!("../../scripts/deck-site/uninstall.sh"),
            "uninstall",
            "--wait-for-exit",
        ])
        .spawn()
        .map_err(|error| error.to_string())?;
    app.exit(0);
    Ok(())
}

fn shared_palette(name: &str) -> Option<([u8; 3], [&'static str; 7])> {
    // Tokens used by both kiosk shells, based on Background TV's palettes.
    match name {
        "horizon" => Some((
            [12, 20, 33],
            [
                "#0c1421", "#162638", "#233b50", "#eaf5fc", "#abc3d4", "#77dcec", "#38566d",
            ],
        )),
        "underground" => Some((
            [16, 19, 16],
            [
                "#101310", "#1c241e", "#29352a", "#edf2eb", "#a8b5a7", "#d7ed83", "#435244",
            ],
        )),
        "retro" => Some((
            [27, 19, 25],
            [
                "#1b1319", "#30232d", "#46313b", "#fff0de", "#ccb2ac", "#ffc680", "#6b4d56",
            ],
        )),
        _ => None,
    }
}

#[tauri::command]
fn open_mode(
    app: tauri::AppHandle,
    window: tauri::WebviewWindow,
    mode: String,
    palette: Option<String>,
) -> Result<(), String> {
    if !is_launcher(&window) {
        return Err("launcher only".into());
    }
    show_mode(&app, &mode, palette)
}

fn show_mode(app: &tauri::AppHandle, mode: &str, palette: Option<String>) -> Result<(), String> {
    let (label, title, url) = match mode {
        "family" => ("family-hq", "Family HQ", FAMILY_HQ),
        "tv" => ("background-tv", "Background TV", BACKGROUND_TV),
        _ => return Err("unknown launch mode".into()),
    };
    if let Some(window) = app.get_webview_window(label) {
        if window.is_visible().unwrap_or(false) {
            window.set_focus().map_err(|e| e.to_string())?;
        }
        return Ok(());
    }

    let handle = app.clone();
    let mut navigation = format!(
        "Object.defineProperty(window, '__familyHQDeckVersion', {{ value: '{}' }});\n{}",
        env!("CARGO_PKG_VERSION"),
        NAVIGATION
    );
    if label == "family-hq" {
        navigation.push_str("\n");
        navigation.push_str(BRIEF);
    }
    if label == "background-tv" {
        if let Ok(brief) = app.state::<HomeBrief>().0.lock() {
            navigation.push_str(&format!("\nwindow.__familyHQDeckTVBrief = {{{brief}}};"));
        }
    }
    let mut background = Color(45, 53, 59, 255);
    if let Some(([red, green, blue], colors)) = palette.as_deref().and_then(shared_palette) {
        background = Color(red, green, blue, 255);
        let origin = url
            .strip_suffix(if mode == "tv" { "/pair" } else { "/kiosk" })
            .unwrap_or(url);
        let names = if mode == "tv" {
            [
                "--tv-bg",
                "--tv-surface",
                "--tv-raised",
                "--tv-ink",
                "--tv-muted",
                "--tv-accent",
                "--tv-line",
            ]
        } else {
            [
                "--bg",
                "--surface",
                "--soft",
                "--ink",
                "--muted",
                "--accent",
                "--line",
            ]
        };
        navigation.push_str(&format!(
            "\nif (location.origin === '{origin}') {{ document.addEventListener('DOMContentLoaded', () => {{"
        ));
        for (name, color) in names.into_iter().zip(colors) {
            navigation.push_str(&format!(
                "document.documentElement.style.setProperty('{name}', '{color}', 'important');"
            ));
        }
        navigation.push_str("document.documentElement.style.colorScheme = 'dark'; }); }");
    }
    let finished = Arc::new(AtomicBool::new(false));
    let loaded = Arc::clone(&finished);
    let window = WebviewWindowBuilder::new(
        app,
        label,
        WebviewUrl::External(url.parse().map_err(|e| format!("invalid URL: {e}"))?),
    )
    .title(title)
    .inner_size(1280.0, 800.0)
    .fullscreen(true)
    .visible(false)
    .background_color(background)
    .initialization_script(navigation)
    .on_page_load(move |window, load| {
        if load.event() == tauri::webview::PageLoadEvent::Finished
            && !loaded.swap(true, Ordering::AcqRel)
        {
            let _ = window.show();
            let _ = window.set_focus();
        }
    })
    .on_navigation(move |url| {
        if label == "family-hq" && allowed_url(label, url) && url.path() == BRIEF_PATH {
            let mut fields = Vec::new();
            for (key, value) in url.query_pairs() {
                if matches!(
                    key.as_ref(),
                    "bg" | "surface" | "soft" | "ink" | "muted" | "accent" | "line"
                ) && value.len() == 7
                    && value.starts_with('#')
                    && value.as_bytes()[1..].iter().all(u8::is_ascii_hexdigit)
                {
                    fields.push(format!("'{key}':'{value}'"));
                } else if key == "alert"
                    && matches!(value.as_ref(), "Sensor warning" | "Leave soon")
                {
                    fields.push(format!("'alert':'{value}'"));
                } else if key == "until" {
                    if let Ok(until) = value.parse::<u64>() {
                        fields.push(format!("'until':{until}"));
                    }
                }
            }
            let brief = fields.join(",");
            if let Ok(mut saved) = handle.state::<HomeBrief>().0.lock() {
                *saved = brief.clone();
            }
            if let Some(main) = handle.get_webview_window("main") {
                if is_launcher(&main) {
                    let _ = main.eval(format!("window.__familyHQDeckBrief?.({{{}}})", brief));
                }
            }
            return false;
        }
        // These fixed paths are consumed locally and grant no remote IPC.
        if allowed_url(label, url) && url.path() == UPDATE_PATH {
            let app = handle.clone();
            tauri::async_runtime::spawn(async move {
                let status = match stage_update().await {
                    Ok(message) if message.starts_with("Update ready.") => "ready",
                    Ok(_) => "current",
                    Err(_) => "failed",
                };
                let ui = app.clone();
                let _ = app.run_on_main_thread(move || {
                    if let Some(window) = ui.get_webview_window(label) {
                        if window
                            .url()
                            .is_ok_and(|current| allowed_url(label, &current))
                        {
                            let _ = window
                                .eval(format!("window.__familyHQDeckUpdateStatus?.('{status}')"));
                        }
                    }
                });
            });
            return false;
        }
        if allowed_url(label, url) && matches!(url.path(), BACK_PATH | SWITCH_PATH) {
            let switch = url.path() == SWITCH_PATH;
            let palette = palette.clone();
            let app = handle.clone();
            let _ = handle.run_on_main_thread(move || {
                if switch {
                    if let Some(main) = app.get_webview_window("main") {
                        let _ = main.show();
                        let _ = main.set_focus();
                    }
                    let other = if label == "family-hq" { "tv" } else { "family" };
                    if show_mode(&app, other, palette).is_ok() {
                        if let Some(window) = app.get_webview_window(label) {
                            let _ = window.close();
                        }
                        return;
                    }
                }
                if let Some(window) = app.get_webview_window(label) {
                    let _ = window.close();
                }
                if let Some(main) = app.get_webview_window("main") {
                    let _ = main.show();
                    let _ = main.set_focus();
                }
            });
            return false;
        }
        true
    })
    .build()
    .map_err(|e| e.to_string())?;
    let app = app.clone();
    std::thread::spawn(move || {
        std::thread::sleep(std::time::Duration::from_secs(20));
        if !finished.swap(true, Ordering::AcqRel) {
            let ui = app.clone();
            let _ = app.run_on_main_thread(move || {
                let _ = window.close();
                if let Some(main) = ui.get_webview_window("main") {
                    if is_launcher(&main) {
                        let _ = main.eval("window.__familyHQDeckLoadFailed?.()");
                    }
                }
            });
        }
    });
    Ok(())
}

fn main() {
    tauri::Builder::default()
        .manage(HomeBrief(Mutex::new(String::new())))
        .setup(|app| {
            #[cfg(target_os = "linux")]
            {
                let handle = app.handle().clone();
                controller::start(move |action| {
                    let app = handle.clone();
                    // No actions are sent to background windows, other programs, or
                    // a redirected authentication site. The fixed action names
                    // contain no user-controlled input, URLs or code.
                    let _ = handle.run_on_main_thread(move || {
                        for (label, window) in app.webview_windows() {
                            if window.is_focused().unwrap_or(false)
                                && window.url().is_ok_and(|url| allowed_url(&label, &url))
                            {
                                let _ = window.eval(format!(
                                    "window.__familyHQDeckInput?.('{}')",
                                    action.name()
                                ));
                                break;
                            }
                        }
                    });
                });
            }
            Ok(())
        })
        .invoke_handler(tauri::generate_handler![
            open_mode,
            deck_version,
            check_update,
            uninstall
        ])
        .run(tauri::generate_context!())
        .expect("error while running Family HQ Deck");
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn navigation_is_limited_to_the_right_window_origin() {
        for (label, url, expected) in [
            ("main", "tauri://localhost/", true),
            ("main", "https://tv.wayl.one/kiosk", false),
            ("family-hq", "https://family.waylonwalker.com/kiosk", true),
            (
                "family-hq",
                "https://family.waylonwalker.com:8443/kiosk",
                false,
            ),
            (
                "family-hq",
                "https://family.waylonwalker.com.evil.net/kiosk",
                false,
            ),
            ("background-tv", "https://tv.wayl.one/kiosk", true),
            ("background-tv", "http://tv.wayl.one/kiosk", false),
            (
                "background-tv",
                "https://family.waylonwalker.com/kiosk",
                false,
            ),
        ] {
            assert_eq!(
                allowed_url(label, &url.parse().unwrap()),
                expected,
                "{label} {url}"
            );
        }
    }
}
