# Control iOS simulators & USB physical iPhones from Posse (posse ios)

Posse connects natively to local iOS simulators (CoreSimulator, SimulatorKit, AXPTranslator, Vision OCR) and USB-connected physical iPhones (CoreMediaIO 60fps video + 48kHz audio, `devicectl`, `usbmuxd`/`lockdownd` syslog, and Posse's embedded self-developed Swift `PosseIOSRunner` for L2 touch & AX control).

- **Simulators (zero-signing)**: Full interactive UI automation, screenshots, `.app` install/launch/stop, deep links, logs, and simulator state controls.
- **USB Physical iPhones (L1 zero-signing)**: Instant 60fps mirror + audio + `.mov` recording, `.ipa`/`.app` install, uninstall, launch, stop, live USB syslog (`logs`), crash logs (`crashes`), read-only container/crash file pull (`pull`), and screenshots (`screenshot`).
- **USB Physical iPhones (L2 touch & AX via `PosseIOSRunner`)**: Configure your Apple signing Team once (`posse ios runner setup --team <TEAM_ID>` or the Runner Setup dialog in Posse), and unlock full interactive UI control (`observe`, `tap`, `tap-text`, `swipe`, `drag`, `pinch`, `fill`, `key`, `alert`, `perform`, `wait`, `batch`, and annotated screenshots) with automatic on-demand startup and 180s idle teardown.

All commands execute directly without interactive approval prompts. Every command accepts `--json`, `-u <udid>`, and `--timeout <dur>`.

## Fast workflow (prefer UI tree + dev tools over blind screenshots)

```bash
posse ios devices                                         # list USB physical iPhones and local simulators
posse ios runner doctor [-u <udid>]                       # check Xcode, Apple Team, USB pairing & Developer Mode
posse ios runner init [-u <udid>] [--team <TEAM_ID>]      # one-command guided setup, sign, install & launch Runner
posse ios runner teams                                    # list Xcode Apple Teams & Keychain development certs
posse ios runner setup --team <TEAM_ID>                   # save signing Team & default bundle ID (once)
posse ios apps [-u <udid>]                                # list installed apps (simulator or USB iPhone)
posse ios install ./build/MyApp.ipa -u <udid>             # install .ipa/.app on USB iPhone (or .app on simulator)
posse ios launch com.example.myapp [-u <udid>] [args...]  # launch app (devicectl with Runner activate fallback)
posse ios stop com.example.myapp [-u <udid>]              # terminate app
posse ios observe [-u <udid>]                             # compact UI tree with [e1]..[eN] refs (auto-merges OCR)
posse ios observe --ocr [-u <udid>]                       # local Vision OCR fallback for canvas/Flutter/games
posse ios tap e4 [-u <udid>]                              # tap e4 and return fresh UI tree
posse ios tap-text "Continue" [-u <udid>]                 # find text (AX/OCR), verify 2 frames, and tap
posse ios swipe up [-u <udid>]                            # swipe up/down/left/right or x1 y1 x2 y2
posse ios pinch 1.8 [-u <udid>]                           # two-finger pinch zoom (USB physical iPhone)
posse ios fill e1 "search text" --enter [-u <udid>]       # focus, type text, press Enter (auto-protects passwords)
posse ios alert accept [-u <udid>]                        # inspect/accept/dismiss iOS system alerts (USB iPhone)
posse ios perform toggle e5 [-u <udid>]                   # toggle Switch or adjust Slider (--value 0..1)
posse ios wait --present text="Results" --timeout 8s      # poll UI tree until condition matches
posse ios wait --absent-after-present "Loading"           # wait until transient spinner appears and disappears
posse ios logs [-u <udid>]                                # read simulator unified logs or USB iPhone live syslog
posse ios crashes [-u <udid>]                             # list USB iPhone crash logs (/crashes/...)
posse ios pull /crashes/Foo.ips [-o dest]                 # pull crash log or dev app container file from USB iPhone
posse ios screenshot [-u <udid>] [-o path] [--annotate]   # capture screenshot (with optional [eN] boxes)
```

## Commands

| Command | What it does |
|---|---|
| `devices` | List USB physical iPhones (`kind=usb`) and local simulators (`kind=simulator`). |
| `runner <doctor\|init\|status\|teams\|setup\|build\|start\|stop>` | Run preflight diagnostics (`doctor`), one-command guided setup/sign/launch (`init`), inspect Xcode & Keychain Apple Teams, or manage `PosseIOSRunner` lifecycle. |
| `apps [-u UDID]` | List installed apps on the target USB iPhone or simulator. |
| `install <path> [-u UDID]` / `uninstall <bundleId> [-u UDID]` | Install `.ipa`/`.app` on USB iPhone or `.app` on simulator; uninstall by bundle ID. |
| `launch <bundleId> [args...] [-u UDID]` / `stop <bundleId> [-u UDID]` | Launch or terminate an app on USB iPhone or simulator. |
| `observe [-u UDID] [--query Q] [--limit N] [--ocr]` | Read the current UI tree via AXPTranslator (simulator) or `PosseIOSRunner` (USB iPhone), auto-merging Vision OCR when sparse and never OCRing focused password fields. |
| `tap <eN \| x y> [-u UDID] [--long \| --double] [--no-observe]` | Tap an element ref or physical pixel coordinates. |
| `tap-text <text> [-u UDID] [--index N] [--ocr] [--long \| --double] [--no-observe]` | Locate matching text via AX/OCR, verify stability across two frames, and tap its center. |
| `swipe <x1 y1 x2 y2 \| up\|down\|left\|right> [--ms 300] [-u UDID]` | Swipe by physical coordinates or screen direction. |
| `drag <x1 y1 x2 y2> [--ms 400] [-u UDID]` | Drag smoothly from `(x1, y1)` to `(x2, y2)`. |
| `pinch <scale> [cx cy] [--ms 300] [-u UDID]` | Two-finger pinch zoom on USB physical iPhone (`>1` zoom in, `<1` zoom out). |
| `fill [eN \| x y] <text> [--clear] [--enter] [-u UDID]` | Focus input, optionally clear, type UTF-8 text, and optionally press Enter (auto-suppresses OCR on password fields). |
| `key <home\|volumeUp\|volumeDown\|enter\|backspace\|tab\|space\|escape\|up\|down\|left\|right> [-u UDID]` | Send an iOS hardware or keyboard key (`lock` is simulator-only; `volumeUp`/`volumeDown` are USB iPhone Runner keys). |
| `alert <buttons\|accept\|dismiss\|tap> [label] [-u UDID]` | List buttons or accept/dismiss/tap an active iOS system or app alert (USB iPhone). |
| `perform <toggle\|adjust> <eN \| x y> [--value 0..1] [-u UDID]` | Toggle a Switch or adjust a Slider to normalized value `0..1` (USB iPhone). |
| `wait [--present C \| --absent C \| --absent-after-present C] [--ocr] [--timeout 10s] [--poll 300ms] [-u UDID]` | Poll UI tree (or Vision OCR with `--ocr`) until the condition matches. |
| `batch [--no-observe] [-u UDID]` | Read a JSON array of steps (`tap`, `swipe`, `fill`, `key`, `sleep`, `wait`) from stdin and run sequentially. |
| `logs [-u UDID]` | Read live USB iPhone syslog (`syslog_relay`) or simulator unified logs. |
| `crashes [-u UDID] [subDir]` | List crash logs on the connected USB physical iPhone (`systemCrashLogs`). |
| `pull [-u UDID] </crashes/... \| /containers/<bundleId>/...> [-o dest]` | Copy a crash log or developer-signed app sandbox file from USB physical iPhone to Mac (read-only). |
| `screenshot [-u UDID] [-o path] [--annotate] [--ocr]` | Save the current frame from USB iPhone or simulator to `$TMPDIR` (or `-o`). `--annotate` overlays `[eN]` boxes. |
| `boot <udid>` / `shutdown <udid>` / `open-url <uri>` | Boot/shut down a simulator or open a URL/deep link on simulator. |
| `sim rotate\|shake\|biometrics\|appearance\|location\|privacy\|status-bar\|cert\|addmedia\|container` | Manage simulator orientation, shake, Face ID (`enroll\|unenroll\|match\|fail`), appearance, GPS, privacy, status bar, trusted root CA certs (`cert`), media import (`addmedia`), and app container paths (`container`). |

## Rules & Limits

- **Coordinate space**: All `bounds` and `x y` arguments use **physical screen pixels** reported by `observe`. Posse automatically translates them to iOS logical points for USB physical iPhones and active display coordinates for simulators.
- **Ref safety**: `[eN]` refs belong to the latest complete `observe` snapshot. If a physical iPhone snapshot returns `partial: true`, run a narrower `observe` or tap by coordinates.
- **User priority & safety**: If the user clicks or drags the device canvas in Posse while an agent action is running, Posse immediately cancels the in-flight agent command (`POST /cancel`) and returns control to the user. Interrupted physical write calls report `"outcome_unknown": true, "retry_safe": false` so agents re-observe before deciding whether to retry.
