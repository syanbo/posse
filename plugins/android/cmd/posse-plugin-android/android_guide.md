# Control Android devices from Posse (posse android)

Posse connects directly to local Android devices using its bundled ADB and scrcpy-server. Use `posse android` to inspect UI hierarchies, run touch/key actions, install/launch APKs, open deep links, read logcat, and capture screenshots without configuring any MCP server.

Read-only commands (`devices`, `observe`, `wait`, `top`, `logcat`, `screenshot`) work without prompting when a local device is ready. Interactive write actions (`tap`, `swipe`, `fill`, `key`, `batch`) require control permission for this terminal: if not yet granted, Posse prompts the user in the window ("Allow once" / "Allow session" / "Deny") and automatically opens the Android mirror pane once allowed. Every command accepts `--json`, `-s <serial>`, and `--timeout <dur>`.

## Fast workflow (prefer UI tree + dev tools over blind screenshots)

```bash
posse android devices                                    # list connected devices
posse android install app-debug.apk                      # install APK / APKS / XAPK
posse android open-url "myapp://detail/42"               # jump directly via deep link
posse android observe                                    # compact UI tree with [e1]..[eN] refs
posse android tap e4                                     # taps e4 and returns the fresh UI tree
posse android fill e1 "search text" --enter              # focuses, pastes UTF-8 text, presses Enter
posse android wait --present text="Results" --timeout 8s # polls UI tree until condition matches
posse android logcat --pkg com.demo.app --level E        # read recent error logs
posse android screenshot --annotate                      # visual fallback with [eN] boxes when needed
```

## Commands

| Command | What it does |
|---|---|
| `devices` | List attached Android devices (`ready`, `unauthorized`, `offline`) and mark the terminal's bound device. |
| `observe [--query Q] [--limit N]` | Read the current UI tree via UiAutomation (with uiautomator fallback). Prints compact lines with `[eN]` refs, text, label, compact `id`, physical `bounds`, and traits. |
| `screenshot [-o path] [--annotate]` | Save the latest decoded mirror frame as JPEG to `$TMPDIR` (or `-o`) and print its path and size. `--annotate` overlays `[eN]` markers on clickable/editable elements. |
| `tap <eN \| x y> [--long \| --double] [--no-observe]` | Tap an element ref from the latest `observe` or physical pixel coordinates. Returns the updated UI tree by default. |
| `swipe <x1 y1 x2 y2 \| up\|down\|left\|right> [--ms 300] [--no-observe]` | Swipe by physical coordinates or screen direction. Returns the updated UI tree by default. |
| `fill [eN \| x y] [text] [--clear] [--enter] [--no-observe]` | Optionally tap target input, optionally clear it, paste UTF-8 text via scrcpy clipboard paste (into target or current focus), and optionally press Enter. |
| `key <back\|home\|recent\|enter\|wake\|dpadUp\|dpadDown\|dpadLeft\|dpadRight\|del\|tab\|escape> [--no-observe]` | Send an Android system or navigation key. |
| `wait --present <cond> \| --absent <cond> [--timeout 10s] [--poll 250ms]` | Poll the full UI tree until every condition matches (`present`) or disappears on a readable foreground page (`absent`). Condition format: `text=...,label=...,id=...,type=...,trait=...` (repeatable). Exit code 3 on timeout. |
| `batch [--no-observe]` | Read a JSON array of steps (`tap`, `swipe`, `fill`, `key`, `wait`) from stdin, execute sequentially under one control lock, stop on first error or user takeover, and return the final UI tree. |
| `install <path>...` | Install `.apk`, `.apks`, `.xapk`, `.apkm`, or split-APK directories. |
| `launch <pkg \| pkg/activity>` | Launch an app by package name or explicit component. |
| `stop <pkg>` | Force-stop an app (`am force-stop`). |
| `open-url <uri>` | Open a URL or app deep link (`ACTION_VIEW`). |
| `top` | Print the current foreground package and Activity. |
| `logcat [--pkg P] [--level V\|D\|I\|W\|E\|F] [--tag T] [--lines 100] [--since 30s] [--clear]` | Read recent logcat lines (or clear the buffer). |
| `info` / `network` / `crashes [lines]` | Inspect device hardware/OS/battery details, Wi-Fi/proxy status, or recent crash logs. |
| `clear-data <pkg>` / `uninstall <pkg>` / `rotate` | Clear app data (`pm clear`), uninstall third-party app, or rotate active mirror via scrcpy. |
| `throttle [status\|off\|4g_weak\|3g\|2g\|jitter\|offline] [--down KB/s] [--up KB/s] [--latency ms] [--jitter ms] [--drop %] [--upstream host:port]` | Simulate weak network or blackhole offline mode for this Android device only via local HTTP/HTTPS proxy + `adb reverse` (auto-restores original proxy on off/exit). |
| `push <local> <remote-dir>` / `pull <remote> <local>` / `mkdir` / `rm` / `mv` / `find` / `read` | Transfer and manage device files (`push`, `pull`, `mkdir`, `rm`, `mv`, `find <dir> <query>`, `read <file>`). |

## Rules & Limits

- **Coordinate space**: All `bounds` and `x y` arguments use **physical screen pixels** reported by `observe`. Posse converts them to the scrcpy stream coordinates automatically.
- **Ref safety**: `[eN]` refs belong to the latest `observe` snapshot and screen generation. After rotation, reconnect, or user takeover, run `observe` again before using refs.
- **Visual fallback**: Canvas, games, maps, or custom-drawn views may expose no UI nodes; use `screenshot` (or `screenshot --annotate` for mixed screens) and inspect the image with your file reader.
- **User priority**: If the user clicks or drags the mirror canvas in Posse, control immediately returns to the user and in-flight agent actions stop.
