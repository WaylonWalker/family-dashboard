// Read standard Linux gamepad events without grabbing devices or installing drivers.
// Controllers not made readable by the current session are skipped.
use std::{
    collections::{HashMap, HashSet},
    fs::{self, File, OpenOptions},
    io::{self, Read},
    os::unix::{fs::OpenOptionsExt, io::AsRawFd},
    path::{Path, PathBuf},
    thread,
    time::{Duration, Instant},
};

#[derive(Clone, Copy, Debug, Eq, Hash, PartialEq)]
pub enum Action {
    Up,
    Down,
    Left,
    Right,
    Activate,
    Back,
    Menu,
    Panel,
    Pan,
    Keyboard,
    Mute,
    ScrubLeft,
    ScrubRight,
    Previous,
    Next,
    ScrollUp,
    ScrollDown,
    ScrollLeft,
    ScrollRight,
}
impl Action {
    pub fn name(self) -> &'static str {
        use Action::*;
        match self {
            Up => "up",
            Down => "down",
            Left => "left",
            Right => "right",
            Activate => "activate",
            Back => "back",
            Menu => "menu",
            Keyboard => "keyboard",
            Panel => "panel",
            Pan => "pan",
            Mute => "mute",
            ScrubLeft => "scrubleft",
            ScrubRight => "scrubright",
            Previous => "previous",
            Next => "next",
            ScrollUp => "scrollup",
            ScrollDown => "scrolldown",
            ScrollLeft => "scrollleft",
            ScrollRight => "scrollright",
        }
    }
    fn repeats(self) -> bool {
        !matches!(
            self,
            Self::Activate
                | Self::Back
                | Self::Menu
                | Self::Panel
                | Self::Pan
                | Self::Mute
                | Self::Keyboard
                | Self::Previous
                | Self::Next
        )
    }
}

fn button(code: u16) -> Option<Action> {
    use Action::*;
    Some(match code {
        0x130 => Activate,
        0x131 => Back,
        0x134 => Mute,
        0x133 => Panel,
        0x13a => Keyboard,
        0x13b => Menu,
        0x13e => Pan,
        0x138 => ScrubLeft,
        0x139 => ScrubRight,
        0x136 => Previous,
        0x137 => Next,
        0x220 => Up,
        0x221 => Down,
        0x222 => Left,
        0x223 => Right,
        _ => return None,
    })
}

fn axis(code: u16, value: f64, held: Option<Action>) -> Option<Action> {
    use Action::*;
    let (negative, positive) = match code {
        0 | 0x10 => (Left, Right),
        1 | 0x11 => (Up, Down),
        3 => (ScrollLeft, ScrollRight),
        4 => (ScrollUp, ScrollDown),
        _ => return None,
    };
    if value <= -0.55 || (held == Some(negative) && value <= -0.35) {
        Some(negative)
    } else if value >= 0.55 || (held == Some(positive) && value >= 0.35) {
        Some(positive)
    } else {
        None
    }
}

// sysfs bitmaps list machine words from most significant to least significant.
fn has_key(bitmap: &str, key: usize) -> bool {
    let bits = usize::BITS as usize;
    bitmap
        .split_whitespace()
        .rev()
        .nth(key / bits)
        .and_then(|word| usize::from_str_radix(word, 16).ok())
        .is_some_and(|word| word & (1usize << (key % bits)) != 0)
}

#[repr(C)]
#[derive(Default)]
struct AbsInfo {
    value: i32,
    minimum: i32,
    maximum: i32,
    fuzz: i32,
    flat: i32,
    resolution: i32,
}

fn read_axis(file: &File, code: u16) -> Option<(i32, i32)> {
    let mut info = AbsInfo::default();
    // EVIOCGABS(code), as defined in linux/input.h for x86_64 Linux.
    let request = (2u64 << 30)
        | ((std::mem::size_of::<AbsInfo>() as u64) << 16)
        | (0x45 << 8)
        | (0x40 + u64::from(code));
    // SAFETY: valid open evdev descriptor and writable C-layout input_absinfo.
    let result = unsafe { libc::ioctl(file.as_raw_fd(), request as libc::c_ulong, &mut info) };
    (result == 0 && info.minimum < info.maximum).then_some((info.minimum, info.maximum))
}

struct Device {
    file: File,
    axes: HashMap<u16, (i32, i32)>,
    sources: HashMap<(u16, u16), Action>,
    next: HashMap<Action, Instant>,
    resync: bool,
    playstation: bool,
    triggers: [u8; 2],
}

impl Device {
    fn open(path: &Path) -> io::Result<Self> {
        let file = OpenOptions::new()
            .read(true)
            .custom_flags(libc::O_NONBLOCK | libc::O_CLOEXEC)
            .open(path)?;
        let axes = [0, 1, 2, 3, 4, 5, 0x10, 0x11]
            .into_iter()
            .filter_map(|code| read_axis(&file, code).map(|range| (code, range)))
            .collect();
        Ok(Self {
            file,
            axes,
            sources: HashMap::new(),
            next: HashMap::new(),
            resync: false,
            playstation: path.file_name().is_some_and(|name| {
                fs::read_to_string(
                    Path::new("/sys/class/input")
                        .join(name)
                        .join("device/id/vendor"),
                )
                .is_ok_and(|vendor| vendor.trim() == "054c")
            }),
            triggers: [0; 2],
        })
    }
    fn event(&mut self, kind: u16, code: u16, value: i32) {
        if kind == 0 && code == 3 {
            // SYN_DROPPED: discard stale state instead of leaving an action held.
            self.sources.clear();
            self.next.clear();
            self.triggers = [0; 2];
            self.resync = true;
            return;
        }
        if self.resync {
            if kind == 0 && code == 0 {
                self.resync = false;
            }
            return;
        }
        let key = (kind, code);
        let action = match kind {
            1 => {
                if (code == 0x138 && self.axes.contains_key(&2))
                    || (code == 0x139 && self.axes.contains_key(&5))
                {
                    return;
                }
                if value == 2 {
                    return;
                } // Use our own repeat cadence.
                if value == 1 {
                    button(match (self.playstation, code) {
                        (true, 0x133) => 0x134,
                        (true, 0x134) => 0x133,
                        _ => code,
                    })
                } else {
                    None
                }
            }
            3 => {
                let Some(&(min, max)) = self.axes.get(&code) else {
                    return;
                };
                let norm = 2.0 * (f64::from(value) - f64::from(min))
                    / (f64::from(max) - f64::from(min))
                    - 1.0;
                if matches!(code, 2 | 5) {
                    let i = usize::from(code == 5);
                    let force = ((norm + 1.0) * 50.0).clamp(0.0, 100.0) as u8;
                    self.triggers[i] = force;
                    // A lower release threshold keeps a lightly held trigger
                    // from sending new presses on every noisy sample.
                    let threshold = if self.sources.contains_key(&key) {
                        8
                    } else {
                        12
                    };
                    (force >= threshold).then_some(if i == 0 {
                        Action::ScrubLeft
                    } else {
                        Action::ScrubRight
                    })
                } else {
                    axis(code, norm, self.sources.get(&key).copied())
                }
            }
            _ => return,
        };
        if let Some(action) = action {
            self.sources.insert(key, action);
        } else {
            self.sources.remove(&key);
        }
    }
    fn emit(&mut self, now: Instant, send: &impl Fn(Action, u8)) {
        let held: HashSet<_> = self.sources.values().copied().collect();
        self.next.retain(|action, _| held.contains(action));
        for action in held {
            let strength = match action {
                Action::ScrubLeft => self.triggers[0].max(
                    if self.sources.contains_key(&(1, 0x138)) && !self.axes.contains_key(&2) {
                        100
                    } else {
                        0
                    },
                ),
                Action::ScrubRight => self.triggers[1].max(
                    if self.sources.contains_key(&(1, 0x139)) && !self.axes.contains_key(&5) {
                        100
                    } else {
                        0
                    },
                ),
                _ => 100,
            };
            if let Some(next) = self.next.get_mut(&action) {
                if action.repeats() && now >= *next {
                    send(action, strength);
                    *next = now + Duration::from_millis(110);
                }
            } else {
                send(action, strength);
                self.next.insert(
                    action,
                    now + Duration::from_millis(
                        if matches!(action, Action::ScrubLeft | Action::ScrubRight) {
                            110
                        } else {
                            350
                        },
                    ),
                );
            }
        }
    }
    fn poll(&mut self, send: &impl Fn(Action, u8)) -> io::Result<()> {
        // struct input_event: timeval followed by u16, u16 and i32.
        const HEADER: usize = std::mem::size_of::<libc::timeval>();
        const SIZE: usize = HEADER + 8;
        let mut buf = [0u8; SIZE * 32];
        // Bound work per device so a busy device cannot starve others.
        for _ in 0..8 {
            match self.file.read(&mut buf) {
                Ok(0) => return Err(io::ErrorKind::UnexpectedEof.into()),
                Ok(n) => {
                    if n % SIZE != 0 {
                        return Err(io::ErrorKind::InvalidData.into());
                    }
                    for event in buf[..n].chunks_exact(SIZE) {
                        let kind = u16::from_ne_bytes([event[HEADER], event[HEADER + 1]]);
                        let code = u16::from_ne_bytes([event[HEADER + 2], event[HEADER + 3]]);
                        let value =
                            i32::from_ne_bytes(event[HEADER + 4..HEADER + 8].try_into().unwrap());
                        self.event(kind, code, value);
                        // Emit per event so a quick press/release is not lost.
                        self.emit(Instant::now(), send);
                    }
                }
                Err(e) if e.kind() == io::ErrorKind::WouldBlock => break,
                Err(e) if e.kind() == io::ErrorKind::Interrupted => continue,
                Err(e) => return Err(e),
            }
        }
        self.emit(Instant::now(), send);
        Ok(())
    }
}

fn gamepads() -> HashSet<PathBuf> {
    let Ok(entries) = fs::read_dir("/sys/class/input") else {
        return HashSet::new();
    };
    entries
        .filter_map(Result::ok)
        .filter_map(|entry| {
            let name = entry.file_name();
            if !name.to_str().is_some_and(|name| name.starts_with("event")) {
                return None;
            }
            let keys = fs::read_to_string(entry.path().join("device/capabilities/key")).ok()?;
            // Require positional gamepad buttons, not a keyboard, touchpad or mouse.
            if !has_key(&keys, 0x130) || !has_key(&keys, 0x131) {
                return None;
            }
            Some(Path::new("/dev/input").join(name))
        })
        .collect()
}

pub fn start(send: impl Fn(Action, u8) + Send + 'static) {
    thread::spawn(move || {
        let mut devices = HashMap::<PathBuf, Device>::new();
        let mut scan_at = Instant::now();
        loop {
            let now = Instant::now();
            if now >= scan_at {
                let paths = gamepads();
                devices.retain(|path, _| paths.contains(path));
                for path in paths {
                    if !devices.contains_key(&path) {
                        if let Ok(device) = Device::open(&path) {
                            devices.insert(path, device);
                        }
                    }
                }
                scan_at = now + Duration::from_secs(1);
            }
            devices.retain(|_, device| device.poll(&send).is_ok());
            thread::sleep(Duration::from_millis(16));
        }
    });
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn gamepad_capability_words_are_high_first() {
        let mut words = vec!["0".to_string(); 0x130 / usize::BITS as usize + 1];
        let low =
            (1usize << (0x130 % usize::BITS as usize)) | (1usize << (0x131 % usize::BITS as usize));
        words[0] = format!("{low:x}");
        let bitmap = words.join(" ");
        assert!(has_key(&bitmap, 0x130));
        assert!(has_key(&bitmap, 0x131));
        assert!(!has_key(&bitmap, 0x132));
        assert!(!has_key("garbage", 0x130));
    }
    #[test]
    fn button_and_axis_mappings() {
        assert_eq!(button(0x130), Some(Action::Activate));
        assert_eq!(button(0x131), Some(Action::Back));
        assert_eq!(button(0x13b), Some(Action::Menu));
        assert_eq!(button(0x133), Some(Action::Panel));
        assert_eq!(button(0x134), Some(Action::Mute));
        assert_eq!(axis(0, -0.8, None), Some(Action::Left));
        assert_eq!(axis(0, -0.4, Some(Action::Left)), Some(Action::Left));
        assert_eq!(axis(0, -0.4, None), None);
        assert_eq!(axis(0, 0.2, Some(Action::Left)), None);
        assert_eq!(axis(4, 0.85, None), Some(Action::ScrollDown));
        assert_eq!(axis(0x11, -1.0, None), Some(Action::Up));
    }
    #[test]
    fn shoulders_and_dialog_actions_are_single_press() {
        assert!(!Action::Previous.repeats());
        assert!(!Action::Next.repeats());
        assert!(!Action::Activate.repeats());
        assert!(!Action::Back.repeats());
        assert!(Action::Down.repeats());
        assert!(Action::ScrubRight.repeats());
    }
    #[test]
    fn light_analog_trigger_stays_held_until_release() {
        let mut device = Device::open(Path::new("/dev/null")).unwrap();
        device.axes.insert(2, (0, 100));
        device.event(3, 2, 10);
        assert!(device.sources.is_empty());
        device.event(3, 2, 13);
        assert_eq!(device.sources.get(&(3, 2)), Some(&Action::ScrubLeft));
        device.event(3, 2, 10);
        assert_eq!(device.sources.get(&(3, 2)), Some(&Action::ScrubLeft));
        device.event(3, 2, 7);
        assert!(device.sources.is_empty());
    }
}
