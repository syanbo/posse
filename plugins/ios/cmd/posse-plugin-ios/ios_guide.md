# Control iOS simulators from Posse (posse ios)

Posse connects natively to local iOS simulators via macOS CoreSimulator, SimulatorKit, AXPTranslator, and Vision OCR (zero XCTest runner, zero external MCP). Use `posse ios` to inspect UI hierarchies, run touch/key actions, capture screenshots, install/launch `.app` bundles, open deep links, read logs, and manage simulator state.

All commands execute directly when a local simulator is booted (no interactive approval prompt is required). If the user clicks or drags on the Posse iOS mirror canvas while an agent write action is in-flight, Posse immediately cancels the in-flight agent command and returns control to the user. Every command accepts `--json`, `-u <udid>`, and `--timeout <dur>`.

## Fast workflow (prefer UI tree + dev tools over blind screenshots)

```bash
posse ios devices                                         # list available iOS simulators
posse ios boot <udid>                                     # boot a simulator if needed
posse ios install ./build/MyApp.app                       # install .app bundle on booted simulator (or pass -u <udid>)
posse ios launch com.example.myapp                        # launch app
posse ios open-url "myapp://detail/42"                    # jump directly via deep link
posse ios observe                                         # compact UI tree with [e1]..[eN] refs (auto-merges OCR when AX is sparse)
posse ios observe --ocr                                   # local Vision OCR fallback for canvas/Flutter/games
posse ios tap e4                                          # tap e4 and return fresh UI tree
posse ios tap-text "Continue"                             # find text (AX/OCR), verify 2 frames, and tap
posse ios fill e1 "search text" --enter                   # focus, paste UTF-8 text, press Enter
posse ios wait --present text="Results" --timeout 8s      # poll UI tree until condition matches
posse ios wait --absent-after-present "Loading"           # wait until transient spinner appears and disappears
posse ios screenshot --annotate                           # visual fallback with [eN] boxes
```

## Commands

| Command | What it does |
|---|---|
| `devices` | List available iOS simulators (`Booted` / `Shutdown`), runtime, and the terminal's bound device. |
| `observe [--query Q] [--limit N] [--ocr]` | Read the current UI tree via AXPTranslator (or local Vision OCR with `--ocr`). Prints compact lines with `[eN]` refs and physical `bounds`. |
| `screenshot [-o path] [--annotate] [--ocr]` | Save the current simulator frame as JPEG to `$TMPDIR` (or `-o`) and print its path and size. `--annotate` overlays `[eN]` boxes. |
| `tap <eN \| x y> [--long \| --double] [--no-observe]` | Tap an element ref from the latest `observe` or physical pixel coordinates. Returns the updated UI tree by default. |
| `tap-text <text> [--index N] [--ocr] [--long \| --double] [--no-observe]` | Locate matching text via AX (with OCR fallback), verify stability across two frames, and tap its center. |
| `swipe <x1 y1 x2 y2 \| up\|down\|left\|right> [--ms 300] [--no-observe]` | Swipe by physical coordinates or screen direction. Returns the updated UI tree by default. |
| `fill <eN \| x y> <text> [--clear] [--enter] [--no-observe]` | Focus target input, optionally clear it, write UTF-8 text (via AX / pasteboard), and optionally press Enter. Automatically suppresses OCR on password fields. |
| `key <home\|lock\|enter\|backspace\|tab\|space\|escape\|up\|down\|left\|right> [--no-observe]` | Send an iOS hardware or keyboard key. |
| `wait [--present C \| --absent C \| --absent-after-present C] [--ocr] [--timeout 10s] [--poll 300ms]` | Poll UI tree (or Vision OCR with `--ocr`) until the condition matches. |
| `batch [--no-observe]` | Read a JSON array of steps (`tap`, `swipe`, `fill`, `key`, `sleep`, `wait`) from stdin and run sequentially. |
| `boot <udid>` / `shutdown <udid>` | Boot or shut down a simulator. |
| `install <path>` / `uninstall <bundleId>` | Install a `.app` bundle or uninstall an app (defaults to booted simulator; accepts `-u <udid>` or legacy `<udid> <arg>`). |
| `launch <bundleId> [args...]` / `stop <bundleId>` | Launch or terminate an app on the simulator. |
| `open-url <uri>` | Open a URL or app deep link on the simulator. |
| `logs` | Read recent unified logs from the simulator. |
| `sim rotate\|shake\|biometrics\|appearance\|location\|privacy\|status-bar\|cert\|addmedia\|container` | Manage simulator orientation, shake gesture, Face ID (`enroll\|unenroll\|match\|fail`), appearance, GPS location, privacy permissions, clean status bar, trusted HTTPS root CA certificates (`cert`), media library import (`addmedia`), and app sandbox container paths (`container`). |

## Rules & Limits

- **Coordinate space**: All `bounds` and `x y` arguments use **physical screen pixels** reported by `observe`. Posse automatically maps them to the active display (including foldable multi-display simulators like iPhone Duo) and handles orientation.
- **Ref safety**: `[eN]` refs belong to the latest `observe` snapshot and screen generation. After reconnect or user takeover, run `observe` again before using refs.
- **User priority**: If the user clicks or drags the simulator canvas in Posse, control immediately returns to the user and in-flight agent actions stop.
