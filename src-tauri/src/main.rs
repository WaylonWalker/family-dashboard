use tauri::{Manager, WebviewUrl, WebviewWindowBuilder};

const FAMILY_HQ: &str = "https://family.waylonwalker.com/kiosk";
const BACKGROUND_TV: &str = "https://tv.wayl.one/kiosk";

#[tauri::command]
fn open_mode(app: tauri::AppHandle, mode: String) -> Result<(), String> {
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

    WebviewWindowBuilder::new(
        &app,
        label,
        WebviewUrl::External(url.parse().map_err(|e| format!("invalid URL: {e}"))?),
    )
    .title(title)
    .inner_size(1280.0, 800.0)
    .fullscreen(true)
    .build()
    .map(|_| ())
    .map_err(|e| e.to_string())
}

fn main() {
    tauri::Builder::default()
        .invoke_handler(tauri::generate_handler![open_mode])
        .run(tauri::generate_context!())
        .expect("error while running Family HQ Deck");
}
