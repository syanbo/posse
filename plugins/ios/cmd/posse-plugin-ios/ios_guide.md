# Control iOS simulators from Posse (posse ios)

Posse connects natively to local iOS simulators via macOS CoreSimulator, SimulatorKit, AXPTranslator, and Vision OCR (zero XCTest runner, zero external MCP). Use `posse ios` to inspect UI hierarchies, run touch/key actions, capture screenshots, install/launch `.app` bundles, open deep links, read logs, and manage simulator state.

Read-only commands (`devices`, `observe`, `screenshot`, `wait`, `apps`, `logs`) work without prompting when a local simulator is booted. Interactive write actions (`tap`, `swipe`, `fill`, `key`, `batch`) require control permission for this terminal: if not yet granted, Posse prompts the user in the window ("Allow once" / "Allow session" / "Deny") and automatically opens the iOS mirror pane once allowed. Every command accepts `--json`, `-u <udid>`, and `--timeout <dur>`.

## Fast workflow (prefer UI tree + dev tools over blind screenshots)

```bash
posse ios devices                                         # list available iOS simulators
posse ios sim boot <udid>                                 # boot a simulator if needed
posse ios install ./build/MyApp.app                       # install .app bundle
posse ios launch com.example.myapp                        # launch app
posse ios open-url "myapp://detail/42"                    # jump directly via deep link
posse ios observe                                         # compact UI tree with [e1]..[eN] refs
posse ios observe --ocr                                   # local Vision OCR fallback for canvas/Flutter/games
posse ios tap e4                                          # tap e4 and return fresh UI tree
posse ios fill e1 "search text" --enter                   # focus, paste UTF-8 text, press Enter
posse ios wait --present text="Results" --timeout 8s      # poll UI tree until condition matches
posse ios wait --ocr-present "Success" --timeout 8s       # poll local Vision OCR until text appears
posse ios screenshot --annotate                           # visual fallback with [eN] boxes
```

## Commands

| Command | What it does |
|---|---|
| `devices` | List available iOS simulators (`Booted` / `Shutdown`), runtime, and the terminal's bound device. |
| `observe [--query Q] [--limit N] [--ocr]` | Read the current UI tree via AXPTranslator (or local Vision OCR with `--ocr`). Prints compact lines with `[eN]` refs and physical `bounds`. |
| `screenshot [-o path] [--annotate] [--ocr]` | Save the current simulator frame as JPEG to `$TMPDIR` (or `-o`) and print its path and size. `--annotate` overlays `[eN]` boxes. |
| `tap <eN \| x y> [--long \| --double] [--no-observe]` | Tap an element ref from the latest `observe` or physical pixel coordinates. Returns the updated UI tree by default. |
| `swipe <x1 y1 x2 y2 \| up\|down\|left\|right> [--ms 300] [--no-observe]` | Swipe by physical coordinates or screen direction. Returns the updated UI tree by default. |
| `fill <eN \| x y> <text> [--clear] [--enter] [--no-observe]` | Focus target input, optionally clear it, write UTF-8 text (via AX / pasteboard), and optionally press Enter. |
| `key <home\|lock\|siri\|side\|volumeUp\|volumeDown\|enter\|del\|tab\|escape> [--no-observe]` | Send an iOS hardware or keyboard key. |
| `wait [--present C] [--absent C] [--ocr-present T] [--ocr-absent T] [--timeout 10s] [--poll 250ms]` | Poll UI tree and/or local Vision OCR until all conditions match. Exit code 3 on timeout. |
| `batch [--no-observe]` | Read a JSON array of steps (`tap`, `swipe`, `fill`, `key`, `wait`) from stdin and run sequentially under one control lock. |
| `install <path>` / `uninstall <bundleId>` | Install a `.app` bundle or uninstall an app. |
| `launch <bundleId>` / `stop <bundleId>` | Launch or terminate an app on the simulator. |
| `open-url <uri>` | Open a URL or app deep link on the simulator. |
| `apps` | List installed apps on the simulator. |
| `logs [--last 30s] [--predicate P] [--lines 100]` | Read recent unified logs from the simulator. |
| `sim boot\|shutdown\|erase\|appearance\|rotate\|shake\|biometrics\|location\|privacy\|status-bar\|container` | Manage simulator lifecycle, appearance, orientation rotation, shake gesture, Face ID/Touch ID match/fail, simulated GPS, privacy permissions, status bar overrides, and app container paths. |

## Rules & Limits

- **Coordinate space**: All `bounds` and `x y` arguments use **physical screen pixels** reported by `observe`. Posse automatically maps them to the active display (including foldable multi-display simulators like iPhone Duo) and handles orientation.
- **Ref safety**: `[eN]` refs belong to the latest `observe` snapshot and screen generation. After reconnect or user takeover, run `observe` again before using refs.
- **User priority**: If the user clicks or drags the simulator canvas in Posse, control immediately returns to the user and in-flight agent actions stop.
