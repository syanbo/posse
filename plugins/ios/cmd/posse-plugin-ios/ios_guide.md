# Control iOS simulators & USB physical iPhones from Posse (posse ios)

Posse connects natively to local iOS simulators (CoreSimulator, SimulatorKit, AXPTranslator, Vision OCR) and USB-connected physical iPhones (CoreMediaIO 60fps video + 48kHz audio, `devicectl`, `usbmuxd`/`lockdownd` syslog).

- **Simulators**: Full interactive UI automation (`observe`, `tap`, `tap-text`, `swipe`, `fill`, `key`, `wait`, `batch`), screenshots, `.app` install/launch/stop, deep links, logs, and simulator state controls.
- **USB Physical iPhones (L1 zero-signing)**: 60fps mirror + audio + `.mov` recording, `.ipa`/`.app` install, uninstall, launch, stop, live USB syslog (`logs`), crash logs (`crashes`), read-only container/crash file pull (`pull`), and screenshots (`screenshot`). Interactive touch/AX control on physical iPhones is currently view-only in L1 and arrives in M3 Runner.

All commands execute directly without interactive approval prompts. Every command accepts `--json`, `-u <udid>`, and `--timeout <dur>`.

## Fast workflow (prefer UI tree + dev tools over blind screenshots)

```bash
posse ios devices                                         # list USB physical iPhones and local simulators
posse ios apps [-u <udid>]                                # list installed apps (simulator or USB iPhone)
posse ios boot <udid>                                     # boot a simulator if needed
posse ios install ./build/MyApp.ipa -u <udid>             # install .ipa/.app on USB iPhone (or .app on simulator)
posse ios launch com.example.myapp [-u <udid>] [args...]  # launch app
posse ios stop com.example.myapp [-u <udid>]              # terminate app
posse ios logs [-u <udid>]                                # read simulator unified logs or USB iPhone live syslog
posse ios crashes [-u <udid>]                             # list USB iPhone crash logs (/crashes/...)
posse ios pull /crashes/Foo.ips [-o dest]                 # pull crash log or dev app container file from USB iPhone
posse ios screenshot [-u <udid>] [-o path] [--annotate]   # capture simulator or USB iPhone screenshot
posse ios open-url "myapp://detail/42"                    # jump directly via deep link (simulator)
posse ios observe                                         # compact UI tree with [e1]..[eN] refs (simulator)
posse ios observe --ocr                                   # local Vision OCR fallback for canvas/Flutter/games (simulator)
posse ios tap e4                                          # tap e4 and return fresh UI tree (simulator)
posse ios tap-text "Continue"                             # find text (AX/OCR), verify 2 frames, and tap (simulator)
posse ios fill e1 "search text" --enter                   # focus, paste UTF-8 text, press Enter (simulator)
posse ios wait --present text="Results" --timeout 8s      # poll UI tree until condition matches (simulator)
posse ios wait --absent-after-present "Loading"           # wait until transient spinner appears and disappears (simulator)
```

## Commands

| Command | What it does |
|---|---|
| `devices` | List USB physical iPhones (`kind=usb`) and local simulators (`kind=simulator`). |
| `apps [-u UDID]` | List installed apps on the target USB iPhone or simulator. |
| `install <path> [-u UDID]` / `uninstall <bundleId> [-u UDID]` | Install `.ipa`/`.app` on USB iPhone or `.app` on simulator; uninstall by bundle ID. |
| `launch <bundleId> [args...] [-u UDID]` / `stop <bundleId> [-u UDID]` | Launch or terminate an app on USB iPhone or simulator. |
| `logs [-u UDID]` | Read live USB iPhone syslog (`syslog_relay`) or simulator unified logs. |
| `crashes [-u UDID] [subDir]` | List crash logs on the connected USB physical iPhone (`systemCrashLogs`). |
| `pull [-u UDID] </crashes/... \| /containers/<bundleId>/...> [-o dest]` | Copy a crash log or developer-signed app sandbox file from USB physical iPhone to Mac (read-only). |
| `screenshot [-u UDID] [-o path] [--annotate] [--ocr]` | Save the current frame from USB iPhone or simulator as JPEG to `$TMPDIR` (or `-o`). `--annotate` overlays `[eN]` boxes on simulators. |
| `observe [--query Q] [--limit N] [--ocr]` | Read the current simulator UI tree via AXPTranslator (or local Vision OCR with `--ocr`). |
| `tap <eN \| x y> [--long \| --double] [--no-observe]` | Tap an element ref or physical pixel coordinates on simulator. |
| `tap-text <text> [--index N] [--ocr] [--long \| --double] [--no-observe]` | Locate matching text via AX/OCR, verify stability across two frames, and tap its center (simulator). |
| `swipe <x1 y1 x2 y2 \| up\|down\|left\|right> [--ms 300] [--no-observe]` | Swipe by physical coordinates or direction on simulator. |
| `fill <eN \| x y> <text> [--clear] [--enter] [--no-observe]` | Focus input, optionally clear, write UTF-8 text, and optionally press Enter (simulator; auto-suppresses OCR on password fields). |
| `key <home\|lock\|enter\|backspace\|tab\|space\|escape\|up\|down\|left\|right> [--no-observe]` | Send an iOS hardware or keyboard key on simulator. |
| `wait [--present C \| --absent C \| --absent-after-present C] [--ocr] [--timeout 10s] [--poll 300ms]` | Poll simulator UI tree (or Vision OCR with `--ocr`) until condition matches. |
| `batch [--no-observe]` | Read a JSON array of steps (`tap`, `swipe`, `fill`, `key`, `sleep`, `wait`) from stdin and run sequentially (simulator). |
| `boot <udid>` / `shutdown <udid>` | Boot or shut down a simulator. |
| `open-url <uri>` | Open a URL or app deep link on simulator. |
| `sim rotate\|shake\|biometrics\|appearance\|location\|privacy\|status-bar\|cert\|addmedia\|container` | Manage simulator orientation, shake, Face ID (`enroll\|unenroll\|match\|fail`), appearance, GPS, privacy, status bar, trusted root CA certs (`cert`), media import (`addmedia`), and app container paths (`container`). |

## Rules & Limits

- **Physical iPhone L1 scope**: USB physical iPhones work zero-signing for 60fps viewing, audio, `.mov` recording, `.ipa`/`.app` install, launch/stop, live syslog, crash logs, read-only container pull, and screenshots. Touch and AX commands (`observe`/`tap`/`swipe`/`fill`/`key`) currently target simulators until M3 Runner lands.
- **Coordinate space**: All `bounds` and `x y` arguments use **physical screen pixels** reported by `observe`.
- **Ref safety**: `[eN]` refs belong to the latest `observe` snapshot and screen generation. After reconnect or user takeover, run `observe` again before using refs.
- **User priority**: If the user clicks or drags the simulator canvas in Posse, control immediately returns to the user and in-flight agent actions stop.
