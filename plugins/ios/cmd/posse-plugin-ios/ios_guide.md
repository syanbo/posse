# Control iOS simulators & USB physical iPhones from Posse (posse ios)

Posse connects natively to local iOS simulators (CoreSimulator, SimulatorKit, AXPTranslator, Vision OCR) and USB-connected physical iPhones (CoreMediaIO 60fps video + 48kHz audio, `devicectl`, `usbmuxd`/`lockdownd` syslog, and Posse's embedded self-developed Swift `PosseIOSRunner` for L2 touch & AX control).

- **Simulators (zero-signing)**: Full interactive UI automation, screenshots, `.app` install/launch/stop, deep links, unified logs, crash log listing & stacktrace parsing (`crashes`), and simulator state controls.
- **USB Physical iPhones (L1 zero-signing)**: Instant 60fps mirror + audio + `.mov` recording, kernel-level weak-network throttling (`throttle` via `ConditionInducer`, zero proxy & zero `sudo`), `.ipa`/`.app` install, uninstall, launch, stop, live USB syslog (`logs`), crash logs (`crashes`), read-only container/crash file pull (`pull`), and screenshots (`screenshot`).
- **USB Physical iPhones (L2 touch & AX via `PosseIOSRunner`)**: Configure your Apple signing Team once (`posse ios runner setup --team <TEAM_ID>` or the Runner Setup dialog in Posse), and unlock full interactive UI control (`observe`, `tap`, `tap-text`, `swipe`, `drag`, `pinch`, `fill`, `key`, `alert`, `perform`, `wait`, `batch`, and annotated screenshots) with automatic on-demand startup and 180s idle teardown.

All commands execute directly without interactive approval prompts. Every command accepts `--json`, `-u <udid>`, and `--timeout <dur>`.

## Fast workflow (prefer UI tree + dev tools over blind screenshots)

```bash
posse ios devices [--json]                                # list USB iPhones, simulators & Xcode/runtime toolchain (--json)
posse ios open [-u <udid>] [--gui]                        # bring device canvas to front in Posse (or Simulator.app with --gui)
posse ios runner doctor [-u <udid>]                       # check Xcode/DEVELOPER_DIR, runtimes, Apple Team, USB & Developer Mode
posse ios runner init [-u <udid>] [--team <TEAM_ID>]      # one-command guided setup, sign, install & launch Runner
posse ios runner teams                                    # list Xcode Apple Teams & Keychain development certs
posse ios runner setup --team <TEAM_ID>                   # save signing Team & default bundle ID (once)
posse ios apps [-u <udid>]                                # list installed apps (simulator or USB iPhone)
posse ios install ./build/MyApp.ipa -u <udid>             # install .ipa/.app on USB iPhone (or .app on simulator)
posse ios launch com.example.myapp [--restart] [--env K=V]... [-u <udid>] [-- args...]  # launch app (inject SIMCTL_CHILD_* / devicectl env)
posse ios stop com.example.myapp [-u <udid>]              # terminate app
posse ios observe [-u <udid>]                             # default for native & Flutter (AX tree with [eN] refs; auto-merges OCR when sparse)
posse ios observe --ocr [-u <udid>]                       # force Vision OCR ONLY when AX tree misses elements (canvas/games/images)
posse ios tap e4 [-u <udid>]                                  # tap e4, auto-settle transitions, and return fresh UI tree
posse ios tap-text "Continue" [-u <udid>]                     # find text (AX/OCR), verify stability, and tap
posse ios scroll-to "Developer" [--tap] [-u <udid>]           # deterministically scroll until visible (optional --tap)
posse ios swipe up [-u <udid>]                                # swipe up/down/left/right or x1 y1 x2 y2
posse ios pinch 1.8 [-u <udid>]                               # two-finger pinch zoom (USB physical iPhone)
posse ios fill e1 "你好 text" --enter [-u <udid>]             # focus, inject UTF-8/CJK text with read-back check, optionally press Enter
posse ios alert accept [-u <udid>]                            # inspect/accept/dismiss active iOS system or app alerts (simulator & USB iPhone)
posse ios perform toggle e5 [-u <udid>]                   # toggle Switch or adjust Slider (--value 0..1)
posse ios wait --present text="Results" --timeout 8s      # poll UI tree until condition matches
posse ios wait --absent-after-present "Loading"           # wait until transient spinner appears and disappears
posse ios throttle list [-u <udid>]                       # list built-in presets & iPhone ConditionInducer profiles
posse ios throttle 3g [-u <udid>]                         # kernel-level weak network on USB iPhone (4g_weak|3g|edge|2g|jitter|dns|offline|SlowNetwork*)
posse ios throttle off [-u <udid>]                        # restore normal network on USB iPhone
posse ios logs [-u <udid>]                                # read simulator unified logs or USB iPhone live syslog
posse ios crashes [-u <udid>] [--process <name>] [--since 1h] # list simulator or USB iPhone crash logs
posse ios crashes --latest [-u <udid>] [--process <name>]     # parse & print latest crash summary + faulting thread stacktrace
posse ios crashes <1|Foo.ips> [-u <udid>] [--all-threads]     # inspect a specific crash report by list index or filename
posse ios pull /crashes/Foo.ips [-o dest]                     # pull crash log (simulator/USB) or dev app container file (USB)
posse ios record start [-u <udid>] --out /tmp/repro.mp4   # lossless 60fps MP4 recording (USB CoreMediaIO or Simulator IOSurface)
posse ios record stop --json                              # finalize MP4 + frames.json timeline & action markers
posse ios record frames rec_xxx --from 0.2s --to 1.5s --only-changed  # export PNG/JPG frames via AVAssetReader (no ffmpeg)
posse ios screenshot [-u <udid>] [-o path] [--annotate]   # capture screenshot (with optional [eN] boxes)
```

## Commands

| Command | What it does |
|---|---|
| `devices [--json]` | List USB physical iPhones (`kind=usb`) and local simulators (`kind=simulator`). `--json` includes static per-device `capabilities` (L1/L2 Runner readiness, simulator vs physical features, without waking idle Runner), active Xcode / `DEVELOPER_DIR`, and available Simulator Runtimes. |
| `open [-u UDID] [--gui]` (alias `show`) | Bring the device mirror canvas to front inside Posse (auto-boots a shutdown simulator if specified by UDID). Pass `--gui` to open macOS Simulator.app instead. |
| `runner <doctor\|init\|status\|teams\|setup\|build\|start\|stop>` | Run preflight diagnostics (`doctor`, including active Xcode / `DEVELOPER_DIR` & Simulator Runtimes), one-command guided setup/sign/launch (`init`), inspect Xcode & Keychain Apple Teams, or manage `PosseIOSRunner` lifecycle. |
| `apps [-u UDID]` | List installed apps on the target USB iPhone or simulator. |
| `install <path> [-u UDID]` / `uninstall <bundleId> [-u UDID]` | Install `.ipa`/`.app` on USB iPhone or `.app` on simulator; uninstall by bundle ID. |
| `launch <bundleId> [--restart] [--env K=V]... [-u UDID] [-- args...]` / `stop <bundleId> [-u UDID]` | Launch or terminate an app on USB iPhone or simulator (`--restart` terminates any existing instance first; repeatable `--env K=V` injects `SIMCTL_CHILD_*` on simulator or `--environment-variables` on USB iPhone). |
| `observe [-u UDID] [--query Q] [--limit N] [--ocr]` | Read the current UI tree via AXPTranslator (simulator) or `PosseIOSRunner` (USB iPhone), auto-merging Vision OCR when sparse and never OCRing focused password fields. **Prefer default `observe` for both native and Flutter apps**; only pass `--ocr` when the AX tree lacks the target element (e.g. raw Canvas/games/image text). |
| `tap <eN \| x y \| selector> [--text T] [--label L] [--id ID] [--type T] [--trait T] [--where SPEC] [--index N] [--strict] [--allow-disabled] [--if-tag TAG] [--no-verify] [--expect-present C \| --expect-absent C] [--expect-timeout 5s] [--timeout 3s] [-u UDID] [--long \| --double] [--no-observe]` | Tap an element ref, physical coordinates, or live UI selector (auto-settles transitions). `--strict` rejects ambiguous/disabled hits; `--if-tag` guards against page changes; ref taps verify target stability unless `--no-verify` is passed; `--expect-*` waits for post-tap state without repeating the tap. |
| `tap-text <text> [-u UDID] [--index N] [--ocr] [--long \| --double] [--no-observe]` | Locate matching text via AX/OCR (preferring unobstructed, enabled controls), verify stability across two frames, and tap its center. |
| `scroll-to <text \| condition> [-u UDID] [--direction down\|up\|left\|right] [--max-scrolls 8] [--tap] [--index 0] [--ocr]` | Scroll deterministically (native `AXScroll*ByPage` on simulator with zero-velocity drag fallback; deterministic drag on USB iPhone) until target is visible, stopping automatically at list end. `--direction down` browses further down (finger swipes up); prefer plain text or `text=...` across Simulator & iPhone. |
| `swipe <x1 y1 x2 y2 \| up\|down\|left\|right> [--ms 300] [-u UDID]` | Swipe by physical coordinates or finger direction (`swipe up` moves finger upward). |
| `drag <x1 y1 x2 y2> [--ms 400] [-u UDID]` | Drag smoothly from `(x1, y1)` to `(x2, y2)`. |
| `pinch <scale> [cx cy] [--ms 300] [-u UDID]` | Two-finger pinch zoom on USB physical iPhone (`>1` zoom in, `<1` zoom out). |
| `fill [eN \| x y \| selector] <text> [--id ID] [--label L] [--type T] [--trait T] [--where SPEC] [--index N] [--strict] [--allow-disabled] [--if-tag TAG] [--no-verify] [--clear] [--enter] [-u UDID]` | Focus input by ref, coordinates, or selector, optionally clear, inject UTF-8/CJK text (with read-back verification on simulator and password-field OCR suppression), and optionally press Enter. |
| `key <home\|recent\|volumeUp\|volumeDown\|enter\|backspace\|tab\|space\|escape\|up\|down\|left\|right> [-u UDID]` | Send an iOS hardware or keyboard key (`recent` opens App Switcher; `lock` is simulator-only; `volumeUp`/`volumeDown` are USB iPhone Runner keys). |
| `alert <buttons\|accept\|dismiss\|tap> [label] [-u UDID]` | List buttons or accept/dismiss/tap an active iOS system (SpringBoard) or app alert on simulator or USB iPhone. |
| `perform <toggle\|adjust> <eN \| x y> [--value 0..1] [-u UDID]` | Toggle a Switch or adjust a Slider to normalized value `0..1` on simulator or USB iPhone (auto-settles after action). |
| `wait [--present C \| --absent C \| --absent-after-present C] [--ocr] [--timeout 10s] [--poll 300ms] [-u UDID]` | Poll UI tree (`AllNodes`, including occluded nodes; or Vision OCR with `--ocr`) until the condition matches. Use `wait` for slow network loading beyond Auto-Settle. |
| `batch [--no-observe] [-u UDID]` | Read a JSON array of steps (`tap`, `swipe`, `scroll_to`, `fill`, `key`, `sleep`, `wait`; supports `"settle":"auto"` or `settleMs`) from stdin and run sequentially. |
| `throttle <status\|list\|off\|4g_weak\|3g\|edge\|2g\|jitter\|dns\|offline\|SlowNetwork...> [-u UDID]` | Kernel-level weak-network simulation on USB physical iPhones via iOS `ConditionInducer` (no HTTP proxy, no `sudo`; covers TCP/UDP/DNS/QUIC on that device only; auto-restores on `off`, plugin exit, or USB disconnect). |
| `logs [-u UDID]` | Read live USB iPhone syslog (`syslog_relay`) or simulator unified logs. |
| `crashes [-u UDID] [--latest \| <index\|file\|subDir>] [--process P] [--since 1h] [--limit N] [--frames N] [--all-threads] [--raw]` | List simulator crashes (scoped by UDID from macOS DiagnosticReports) or USB iPhone `systemCrashLogs`, or parse and display crash summary, ASI, `Last Exception Backtrace`, and faulting thread stacktrace. |
| `pull [-u UDID] </crashes/... \| /containers/<bundleId>/...> [-o dest]` | Copy a crash log (simulator or USB iPhone) or developer-signed app sandbox file (USB iPhone) to Mac (read-only). |
| `screenshot [-u UDID] [-o path] [--annotate] [--ocr]` | Save the current frame from USB iPhone or simulator to `$TMPDIR` (or `-o`). `--annotate` overlays `[eN]` boxes. |
| `record start [--out PATH] [--max-duration 60s] [-u UDID]` / `record stop [ID] [-u UDID]` / `record status [ID]` / `record --duration 4s [--out PATH] [-u UDID]` | Lossless 60fps MP4 recording (reuses open mirror stream or runs headless via `CoreMediaIO` on USB iPhone / `IOSurface` on Simulator; splits segments on rotation; writes `frames.json` with `diffRatio`, `nearBlack`, and same-process action `markers`). Pass `ID` to `record stop` to retrieve an auto-stopped recording. |
| `record frames <ID> [--from 1.2s] [--to 2.0s] [--out-dir DIR] [--only-changed] [--threshold 0.005] [--format jpg\|png] [--scale 1.0] [--max 120]` | Export PNG/JPG frames for a time window from a finalized recording using macOS `AVAssetReader` (no `ffmpeg` required). |
| `boot <udid>` / `shutdown <udid>` / `open-url <uri>` | Boot/shut down a simulator or open a URL/deep link on simulator. |
| `sim rotate\|pose\|shake\|biometrics\|appearance\|location\|privacy\|status-bar\|cert\|addmedia\|container` | Manage simulator orientation, foldable hinge pose (`pose [closed\|half\|open\|angle N]`), shake, Face ID (`enroll\|unenroll\|match\|fail`), appearance, GPS, privacy, status bar, trusted root CA certs (`cert`), media import (`addmedia`), and app container paths (`container`). |

## Rules & Limits

- **Prefer default `observe` on Flutter too**: Flutter exposes full interactive semantics (`input`, `link`, `button`, Chinese labels) to default `observe` (`axp-translator` / `PosseIOSRunner`), and Posse already auto-merges OCR when the AX tree is sparse. Avoid passing `--ocr` unless an element is missing from default `observe`, as OCR can misread Chinese characters.
- **Coordinate space**: All `bounds` and `x y` arguments use **physical screen pixels** reported by `observe`. Posse automatically translates them to iOS logical points for USB physical iPhones and active display coordinates for simulators.
- **Ref safety**: `[eN]` refs belong to the latest complete `observe` snapshot. If a physical iPhone snapshot returns `partial: true`, run a narrower `observe` or tap by coordinates.
- **User priority & manual hold**: If the user clicks or drags the device canvas in Posse while an agent write action is running, Posse cancels the in-flight agent command and returns structured `outcome_unknown` (`"outcome_unknown": true, "retry_safe": false`, `effect: "unknown"`). When the user enables **Take over** (Manual Hold) on the canvas, write actions are rejected with `manual_control` (`effect: "none"`) while read-only commands (`observe`, `wait`, `screenshot`, `record`, `logs`, `crashes`) remain allowed until control is handed back or the 30-minute idle TTL expires.
- **Structured errors & batch progress**: `--json` errors follow `{code, message, phase, effect, retryable}` (`ambiguous_selector`, `element_disabled`, `snapshot_changed`, `incomplete_snapshot`, `manual_control`, `expectation_timeout`, `outcome_unknown`, etc.). `batch` returns per-step `steps`, `completedSteps`, and `failedStep` on both success and failure.
