# Control Android devices from Posse (posse android)

Posse connects directly to local Android devices using its bundled ADB and scrcpy-server. Use `posse android` to inspect UI hierarchies (or on-device Vision OCR), run touch/key actions, install/launch APKs, open deep links, read logcat/logs, and capture screenshots without configuring any MCP server.

All commands execute directly when a local Android device is ready (no interactive approval prompt is required). If the user clicks or drags on the Posse Android mirror canvas while an agent write action is in-flight, Posse immediately cancels the in-flight agent command and returns control to the user. Every command accepts `--json`, `-s <serial>`, and `--timeout <dur>`.

## Fast workflow (prefer UI tree + selectors + dev tools over blind screenshots)

```bash
posse android devices                                      # list connected devices
posse android unlock                                       # wake screen & swipe open non-PIN keyguard
posse android install app-debug.apk                        # install APK / APKS / XAPK
posse android open-url "myapp://detail/42"                 # jump directly via deep link
posse android observe                                      # compact UI tree with [e1]..[eN] refs
posse android tap e4 --settle 300ms                        # tap ref and wait 300ms before post-observe
posse android tap --text "退出登录" --timeout 3s           # tap directly by selector without hardcoding pixels
posse android tap-text "隐私协议"                          # tap rich-text ClickableSpan / Canvas text via OCR
posse android fill e1 "search text" --enter                # focuses, pastes UTF-8 text, presses Enter
posse android wait --present text="Results" --timeout 8s   # polls UI tree until condition matches
posse android read /sdcard/app.log --tail 80 --grep ERROR  # filter/tail logs on device (warns on truncation)
posse android logcat --pkg com.demo.app --level E          # read recent error logs
posse android screenshot --annotate                        # visual fallback with [eN] boxes when needed
```

## Commands

| Command | What it does |
|---|---|
| `devices` | List attached Android devices (`ready`, `unauthorized`, `offline`) and mark the terminal's bound device. |
| `unlock` | Wake display (with HarmonyOS/power-key fallback) and dismiss/swipe up non-PIN lockscreen; reports `stillLocked` if PIN/biometric is required. |
| `observe [--query Q] [--limit N] [--ocr]` | Read the current UI tree via UiAutomation (with uiautomator fallback), or run local Vision OCR (`--ocr`) for Canvas/WebView/game screens. Prints compact lines with `[eN]` refs, text, label, compact `id`, physical `bounds`, and traits. |
| `screenshot [-o path] [--annotate]` | Save the latest decoded mirror frame as JPEG to `$TMPDIR` (or `-o`) and print its path and size. `--annotate` overlays `[eN]` markers on clickable/editable elements. |
| `tap <eN \| x y \| selector> [--text T] [--label L] [--id ID] [--type T] [--trait T] [--where SPEC] [--index N] [--timeout 3s] [--long \| --double] [--settle 300ms] [--no-observe]` | Tap an element ref, physical pixel coordinates, or live UI selector (no hardcoded coordinates across resolutions). Returns the updated UI tree by default (auto-settles sparse transition frames). |
| `tap-text <query> [--index N] [--ocr] [--long \| --double] [--settle 300ms] [--no-observe]` | Tap visible text. Uses UI tree for short controls; automatically switches to local Vision OCR substring bounding boxes (with 2-frame stability check) for rich-text `ClickableSpan` links inside long `TextView`s or Canvas/WebView UI. |
| `swipe <x1 y1 x2 y2 \| up\|down\|left\|right> [--ms 300] [--settle 300ms] [--no-observe]` | Swipe by physical coordinates or screen direction. Returns the updated UI tree by default. |
| `fill [eN \| x y] [text] [--clear] [--enter] [--settle 300ms] [--no-observe]` | Optionally tap target input, optionally clear it, paste UTF-8 text via scrcpy clipboard paste (into target or current focus), and optionally press Enter. |
| `key <back\|home\|recent\|enter\|wake\|power\|dpadUp\|dpadDown\|dpadLeft\|dpadRight\|del\|tab\|escape> [--settle 300ms] [--no-observe]` | Send an Android system or navigation key. |
| `wait --present <cond> \| --absent <cond> [--timeout 10s] [--poll 250ms]` | Poll the full UI tree until every condition matches (`present`) or disappears on a readable foreground page (`absent`). Condition format: `text=...,label=...,id=...,type=...,trait=...`. |
| `batch [--settle 300ms] [--no-observe]` | Execute a JSON array of steps (`tap`, `tap-text`, `swipe`, `fill`, `key`, `wait`, `sleep`) from stdin or argument under one control lock, stopping on first error or user takeover. |
| `install <path>...` | Install `.apk`, `.apks`, `.xapk`, `.apkm`, or split-APK directories. |
| `launch [--no-wait] <pkg \| pkg/activity>` | Launch an app by package name or explicit component. `--no-wait` omits `am start -W` to test cold-start races (e.g. pressing Home mid-launch). |
| `stop <pkg>` | Force-stop an app (`am force-stop`). |
| `open-url <uri>` | Open a URL or app deep link (`ACTION_VIEW`). |
| `top` | Print the current foreground package and Activity. |
| `logcat [--pkg P] [--level V\|D\|I\|W\|E\|F] [--tag T] [--lines 100] [--since 30s] [--clear]` | Read recent logcat lines (or clear the buffer). |
| `info` / `network` / `crashes [lines]` | Inspect device hardware/OS/battery + QA state (`screenOn`, `locked`, `darkMode`), Wi-Fi/proxy/cellular/SIM (`cellularData`, `simState`, `operator`), or recent crash logs. |
| `clear-data <pkg>` / `uninstall <pkg>` / `rotate` | Clear app data (`pm clear`), uninstall third-party app, or rotate active mirror via scrcpy. |
| `throttle [status\|off\|4g_weak\|3g\|2g\|jitter\|offline] [--down KB/s] [--up KB/s] [--latency ms] [--jitter ms] [--drop %] [--upstream host:port] [--bypass host1,host2]` | Simulate weak network or blackhole offline mode for this Android device only via local HTTP/HTTPS proxy + `adb reverse` (auto-restores original proxy and exclusion list on off/exit). `--bypass` sets `global_http_proxy_exclusion_list` and passes matching hosts through unthrottled. |
| `push` / `pull` / `ls [-l] <dir>` / `mkdir` / `rm` / `mv` / `find [-l] <dir> <query>` / `read <file> [--tail N] [--grep PAT] [--regex] [--max-bytes N]` | Transfer, inspect (`ls -l` / `find -l` show size and mtime), and filter/read device files. `read` prints an explicit truncation warning to stderr (and `truncated: true` in `--json`) when output exceeds the byte limit. |

## `batch` JSON examples

Pass a JSON array via stdin or `--steps`:

```bash
posse android batch --settle 300ms <<'EOF'
[
  {"action": "tap", "id": "authsdk_switch_view", "timeoutMs": 3000},
  {"action": "wait", "present": "text=手机号登录", "timeoutMs": 5000},
  {"action": "fill", "type": "EditText", "text": "13800138000", "clear": true},
  {"action": "tap-text", "query": "隐私协议", "ocr": true, "settleMs": 300},
  {"action": "key", "key": "back"},
  {"action": "tap", "where": "text=登录,trait=clickable"}
]
EOF
```

Supported step fields:
- `tap`: `ref`, `x`/`y`, or selector (`where`, `text`, `label`, `id`, `type`, `trait`, `index`, `timeoutMs`), plus `long`, `double`, `settleMs`.
- `tap-text`: `query` (or `text`), `index`, `ocr`, `long`, `double`, `settleMs`.
- `fill`: target via `ref`, `x`/`y`, or selector (`where`, `label`, `id`, `type`, `trait`, `index`, `timeoutMs`), input `text`, plus `clear`, `enter`, `settleMs`.
- `swipe`: `direction` (`up|down|left|right`) or `x1`/`y1`/`x2`/`y2`, `durationMs`, `settleMs`.
- `key`: `key` (`back`, `home`, `enter`, etc.), `settleMs`.
- `wait`: `present` or `absent` condition string, `timeoutMs`.
- `sleep`: `sleepMs`.

## Rules & Limits

- **Coordinate space**: All `bounds` and `x y` arguments use **physical screen pixels** reported by `observe`. Posse converts them to the scrcpy stream coordinates automatically.
- **Ref safety**: `[eN]` refs belong to the latest `observe` snapshot and screen generation. In multi-step flows across page transitions, prefer `tap --text/--id/--label` or `batch` selectors instead of stale `[eN]` refs or hardcoded pixel coordinates.
- **Rich-text / Canvas fallback**: Use `tap-text <substring>` (or `observe --ocr`) when clicking a `ClickableSpan` link inside a long `TextView` or custom-drawn Canvas/WebView/game elements.
- **Throttle & anti-proxy SDKs**: `throttle` configures Android's global `http_proxy`. While `--bypass <hosts>` adds hosts to `global_http_proxy_exclusion_list` and skips local shaping, security SDKs that reject *any* non-empty system proxy (for example Aliyun one-tap login returning `600005`) may still refuse service until `posse android throttle off`.
- **User priority**: If the user clicks or drags the mirror canvas in Posse, control immediately returns to the user and in-flight agent actions stop.
