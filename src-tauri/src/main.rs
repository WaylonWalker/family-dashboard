use tauri::{Manager, WebviewUrl, WebviewWindowBuilder};

#[cfg(target_os = "linux")]
mod controller;

const FAMILY_HQ: &str = "https://family.waylonwalker.com/kiosk";
// The pairing route also redirects an already paired display to its named kiosk.
const BACKGROUND_TV: &str = "https://tv.wayl.one/pair";
const NAVIGATION: &str = include_str!("../../deck-app/navigation.js");
const BACK_PATH: &str = "/__family_hq_deck_back";

fn allowed_url(label: &str, url: &tauri::Url) -> bool {
    match label {
        "main" => {
            (url.scheme() == "tauri" && url.host_str() == Some("localhost"))
                || (matches!(url.scheme(), "http" | "https") && url.host_str() == Some("tauri.localhost"))
        }
        "family-hq" => url.scheme() == "https" && url.host_str() == Some("family.waylonwalker.com") && url.port().is_none(),
        "background-tv" => url.scheme() == "https" && url.host_str() == Some("tv.wayl.one") && url.port().is_none(),
        _ => false,
    }
}

#[tauri::command]
fn open_mode(app: tauri::AppHandle, window: tauri::WebviewWindow, mode: String) -> Result<(), String> {
    if window.label() != "main" || !window.url().is_ok_and(|url| allowed_url("main", &url)) {
        return Err("launcher only".into());
    }
    let (label, title, url) = match mode.as_str() {
        "family" => ("family-hq", "Family HQ", FAMILY_HQ),
        "tv" => ("background-tv", "Background TV", BACKGROUND_TV),
        _ => return Err("unknown launch mode".into()),
    };
    if let Some(window) = app.get_webview_window(label) {
        window.show().map_err(|e| e.to_string())?;
        window.set_focus().map_err(|e| e.to_string())?;
        return Ok(());
    }

    let handle = app.clone();
    let navigation = format!(
        "Object.defineProperty(window, '__familyHQDeckVersion', {{ value: '{}' }});\n{}",
        env!("CARGO_PKG_VERSION"),
        NAVIGATION
    );
    WebviewWindowBuilder::new(
        &app,
        label,
        WebviewUrl::External(url.parse().map_err(|e| format!("invalid URL: {e}"))?),
    )
    .title(title)
    .inner_size(1280.0, 800.0)
    .fullscreen(true)
    .initialization_script(navigation)
    .on_navigation(move |url| {
        // A same-origin, local-only return action. No remote IPC permission is needed.
        if allowed_url(label, url) && url.path() == BACK_PATH {
            let app = handle.clone();
            let _ = handle.run_on_main_thread(move || {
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
    .map(|_| ())
    .map_err(|e| e.to_string())
}

fn main() {
    tauri::Builder::default()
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
                                    "window.__familyHQDeckInput?.('{}')", action.name()
                                ));
                                break;
                            }
                        }
                    });
                });
            }
            Ok(())
        })
        .invoke_handler(tauri::generate_handler![open_mode])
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
            ("family-hq", "https://family.waylonwalker.com:8443/kiosk", false),
            ("family-hq", "https://family.waylonwalker.com.evil.net/kiosk", false),
            ("background-tv", "https://tv.wayl.one/kiosk", true),
            ("background-tv", "http://tv.wayl.one/kiosk", false),
            ("background-tv", "https://family.waylonwalker.com/kiosk", false),
        ] {
            assert_eq!(allowed_url(label, &url.parse().unwrap()), expected, "{label} {url}");
        }
    }
}
