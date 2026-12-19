<div align="center">
  <img src="docs/assets/readme/icon.png" alt="Posse" width="84" />
  <h1>Posse</h1>
  <p>
    <strong>A native macOS terminal workbench for AI coding agents</strong><br/>
    Run Claude Code, Codex, Grok, Antigravity, and OpenCode side by side with clear status at a glance — keep managing them from your phone or Feishu/Lark, and even control your Mac desktop right through the Privacy Screen Saver.
  </p>
  <h3>
    Download Posse: <a href="https://posse.shaoyan.uk/Posse.dmg">Apple Silicon</a> · <a href="https://posse.shaoyan.uk/Posse-Intel.dmg">Intel Mac</a> · <a href="https://posse.shaoyan.uk/android/index.html">Android</a>
  </h3>
  <p>macOS 13+ · MyGo Native UI · libghostty-vt · <a href="LICENSE">MIT</a></p>
  <p><a href="README.md">简体中文</a> · <strong>English</strong> · <a href="CHANGELOG.md">Changelog</a></p>
</div>

<p align="center">
  <img src="docs/assets/readme/hero.png" alt="Posse workbench: sidebar listing agent sessions and status by project, with split panes for Claude Code, a shell, and Markdown preview" width="100%" />
</p>

---

## Why Posse

- **Close the window anytime; terminals keep running.** A single Go daemon owns every PTY. Reopen the window and everything reattaches intact; upgrades hand terminals over to the new daemon without interrupting running agents.
- **Native, light, and modular.** Drawn natively with [MyGo](https://github.com/egoist/mygo), the window only attaches to visible terminals. Official Android and iOS Simulator device plugins download on demand with zero idle memory when unused.
- **Leaves your agent configs untouched.** Session status comes from OSC 7501 and launch-injected hooks—nothing is written into your `~/.claude` or `~/.codex` configs.
- **One window, connected everywhere.** Terminals, multi-repo Git, live Markdown/code/video previews, role-based group chats, SSH remote hosts, mobile remote desktop, and Feishu/Lark bots all live under one roof.

> **Built for you if:** you love JetBrains (IDEA / WebStorm) Git workflows, want an Orca/herdr multi-agent setup without Electron overhead, or frequently keep tasks moving from your phone or Feishu/Lark while away from your desk.

---

## Highlights

<table>
  <tr>
    <td width="38%" valign="middle">
      <h3>Mobile Remote Desktop &amp; Screen Saver Passthrough</h3>
      <p>
        View and control your Mac desktop from your phone with low latency: trackpad gestures, direct external hardware keyboard pass-through, foldable laptop posture, single-window focus, and lock-screen password unlock, with adaptive low-latency rate control that keeps text crisp on weak links.
      </p>
      <p>
        When <strong>Privacy Screen Saver</strong> (<code>⌃⌥⌘L</code> pure black or 5×7 LED dot-matrix clock) shields your physical Mac displays, Posse Mobile <strong>sees and controls the real desktop right through the shield</strong>, restoring cover on disconnect.
      </p>
    </td>
    <td width="62%">
      <img src="docs/assets/readme/mobile-desk.png" alt="Phone remotely controlling Mac desktop in landscape" width="100%" />
    </td>
  </tr>
  <tr>
    <td width="38%" valign="middle">
      <h3>Manage Agents Anywhere from Your Phone</h3>
      <p>
        Track live and background-waiting sessions, type into terminals, send images and files, approve Claude permission prompts, and inspect history or Git diffs.
      </p>
      <p>
        Connects directly over LAN or <strong>embedded Tailscale</strong>, or via a self-hosted relay—end-to-end encrypted over WebSocket / QUIC. Much of Posse itself was built by its author dispatching agents from a phone on the go.
      </p>
    </td>
    <td width="62%">
      <img src="docs/assets/readme/mobile-terminal.png" alt="Phone terminal view" width="48%" />
      <img src="docs/assets/readme/mobile-home.png" alt="Phone home screen" width="48%" />
    </td>
  </tr>
  <tr>
    <td width="38%" valign="middle">
      <h3>Multi-Agent Orchestration &amp; Cron Schedules</h3>
      <p>
        Dispatch work with <code>posse task</code> using a chosen model, reasoning effort, and isolated git worktree; answer single- or multi-choice worker questions right in the Tasks view with live diff summaries.
      </p>
      <p>
        Switch to <code>posse schedule</code> in the same view for <strong>recurring agent or shell workflows</strong> with a desktop inbox and cross-run <code>memory.md</code>.
      </p>
    </td>
    <td width="62%">
      <img src="docs/assets/readme/tasks.png" alt="Tasks view: dispatched and scheduled runs, worker Q&A, and worktree diff summary" width="100%" />
    </td>
  </tr>
  <tr>
    <td width="38%" valign="middle">
      <h3>Global Roles &amp; Team Group Chats</h3>
      <p>
        <strong>Global Roles</strong> feature custom circular avatars, read-only/ask/auto permissions, persistent role memory, mounted skills, writable file scopes, repo role discovery, one-line AI generation, direct terminal launch, and Feishu/Lark bot bindings.
      </p>
      <p>
        Spin up <strong>one-click Team group chats</strong> right inside the workspace sidebar with member-to-member @mentions, a live summary &amp; key-messages drawer, and LAN collaboration.
      </p>
    </td>
    <td width="62%">
      <img src="docs/assets/readme/roles.png" alt="Global Roles modal with custom avatars, permissions, skills, and Feishu bindings" width="100%" /><br/>
      <img src="docs/assets/readme/groupchat.png" alt="Workspace Group Chat view with multi-agent discussion and details drawer" width="100%" />
    </td>
  </tr>
  <tr>
    <td width="38%" valign="middle">
      <h3>Theme Mode &amp; Visual Theme Editor</h3>
      <p>
        Ships with <strong>8 curated theme families</strong> (including 2 always-dark themes) unifying window UI, 16-color terminals &amp; cursors, code/diff syntax highlighting, Markdown/Mermaid, and mobile terminal cursors—plus <code>⇧⌘T</code> live preview, Ghostty / iTerm2 / VS Code import, and <code>posse theme</code> CLI hot reload.
      </p>
      <p>
        Includes a <strong>22-color visual editor</strong> with an inline HSV workbench, Liquid Glass &amp; System Vibrancy materials, pane density, inactive pane dimming, and opt-in Claude Code CLI theme sync.
      </p>
    </td>
    <td width="62%">
      <img src="docs/assets/readme/themes.png" alt="Standalone Settings window showing Appearance and curated themes" width="49%" />
      <img src="docs/assets/readme/theme-editor.png" alt="22-color Visual Theme Editor with inline HSV workbench" width="49%" />
    </td>
  </tr>
  <tr>
    <td width="38%" valign="middle">
      <h3>Multi-Repo Git Modeled on WebStorm</h3>
      <p>
        Grouped changes, side-by-side diffs, commits, batch rollback, expandable stash trees, branch compare, Annotate, commit graph, conflict resolution, and worktree sync/merge—with live color-coded change counts in the status bar.
      </p>
    </td>
    <td width="62%">
      <img src="docs/assets/readme/git.png" alt="Git changes list and side-by-side diff" width="100%" />
    </td>
  </tr>
  <tr>
    <td width="38%" valign="middle">
      <h3>Cross-Agent Session History</h3>
      <p>
        Incremental full-text search across Claude Code, Codex, Grok, Antigravity, OpenCode, and Cursor IDE transcripts with model and reasoning-effort badges; pick any session to resume it in a new terminal with its original settings.
      </p>
    </td>
    <td width="62%">
      <img src="docs/assets/readme/history.png" alt="Full-text session history search" width="100%" />
    </td>
  </tr>
</table>

---

## More Capabilities

<table>
  <tr>
    <td width="50%" valign="top">
      <h4>Plugin System &amp; Device Mirroring</h4>
      <ul>
        <li>Supports <strong>L0</strong> themes &amp; skills, <strong>L1</strong> single-file scripts &amp; dynamic CLI commands (<code>posse run</code>), and <strong>L3</strong> shared-memory device surfaces.</li>
        <li>Official <code>posse.android</code> (Android device mirroring &amp; <code>posse android</code> automation) and <code>posse.ios</code> (Xcode iOS Simulator mirroring &amp; Vision OCR control) download on demand from GitHub Releases with Ed25519 signature verification and zero idle memory.</li>
      </ul>
    </td>
    <td width="50%" valign="top">
      <h4>Concurrent SSH Remotes &amp; Feishu/Lark Gateway</h4>
      <ul>
        <li><strong>SSH remote workspaces</strong>: macOS/Linux headless servers with concurrent multi-desktop sessions, independent per-screen fonts, 3-minute background keep-alive when switching hosts, and automatic control recovery.</li>
        <li><strong>Feishu/Lark multi-bot gateway</strong>: managed <code>lark-cli</code> streams, Card 2.0 progress/approval/choice cards, role-decoupled routing, and colleague-group permission boundaries.</li>
      </ul>
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <h4>Editor &amp; Rich Previews</h4>
      <ul>
        <li>Three-mode Markdown (<strong>Source / Live Edit / Preview</strong> with lexical syntax highlighting, Callouts, Mermaid, and Wiki links).</li>
        <li>Built-in image, animation, video, and local HTML previews—open external files temporarily via CLI or drag-and-drop onto the tab bar.</li>
      </ul>
    </td>
    <td width="50%" valign="top">
      <h4>Workbench Craftsmanship</h4>
      <ul>
        <li>Arbitrarily nested split panes, spring-animated panels (deferring PTY reflow during motion), <code>⇧⌘N</code> quick drafts, and one-click <code>posse</code> CLI install.</li>
        <li>Agent-drivable built-in Web tabs (<code>posse web</code>), Skills &amp; MCP manager, Plan Usage &amp; Keep Awake, and a standalone Settings window with bilingual <code>⌘F</code> search.</li>
      </ul>
    </td>
  </tr>
</table>

---

## Supported Agents

| Agent | Status Source | Remote Approval |
| --- | --- | --- |
| [Claude Code](https://github.com/anthropics/claude-code) | OSC 7501 + hooks | Phone / Feishu |
| [Codex](https://github.com/openai/codex) | OSC 7501 + hooks | — |
| [Grok](https://docs.x.ai/build/overview) | OSC 7501 + terminal title | — |
| Antigravity (`agy`) | OSC 7501 + hooks | Feishu |
| [OpenCode](https://opencode.ai) | Plugin hooks | — |

---

## Install

### macOS (macOS 13+)

- **Direct download**: [Apple Silicon (`Posse.dmg`)](https://posse.shaoyan.uk/Posse.dmg) · [Intel (`Posse-Intel.dmg`)](https://posse.shaoyan.uk/Posse-Intel.dmg). Drag into Applications for automatic updates; install the `posse` CLI in one click from inside the app.
- **Homebrew** (installs both the app and the `posse` CLI):

```sh
brew install --cask syanbo/tap/posse
```

### Mobile

- **Android**: open <https://posse.shaoyan.uk/android/index.html> on your phone to download and install.
- **iOS**: not on the App Store yet—build and install directly with Xcode, [fvm](https://fvm.app), and Go (a free Apple ID works).

<details>
<summary>Expand iOS build &amp; signing instructions</summary>

1. Open `mobile/ios/Runner.xcworkspace` in Xcode and update the signing Team and Bundle Identifier:
   - **Paid developer account**: update `PushService` to `<your ID>.PushService`, set both targets’ App Group to `group.<your ID>`, and update `group.com.neolabsapp.posse.mobile` in `PushPlugin.swift` and `NotificationService.swift`.
   - **Free Apple ID**: remove Push Notifications and App Groups from `Runner`’s Signing & Capabilities and delete the `PushService` target (everything works except offline push notifications; reinstall every 7 days).
2. Connect your iPhone with Developer Mode enabled and run:
   ```sh
   cd mobile && fvm install && fvm flutter run --release
   ```
3. Before first launch, trust your developer certificate in Settings › General › VPN & Device Management.

</details>

Once installed, click **Mobile** in the Mac sidebar and scan the QR code to pair.

---

## Quick Start & CLI

1. Click **+** at the bottom left to add a project folder and create a workspace (main directory or a new git worktree).
2. Start an agent session—or type `claude`, `codex`, `grok`, `agy`, or `opencode` in any Posse terminal to get automatic status tracking.
3. Every terminal includes `posse` in `PATH` for both humans and agents (`posse --help` lists all commands):

```sh
# Launch an agent inside an isolated git worktree
posse workspace create myapp feat-login --mode worktree --agent claude --prompt "Add remember-me to login"

# Dispatch work to another agent (agents run `posse task guide` first)
posse task start --agent codex --worktree fix-crash "Reproduce and fix the startup nil pointer"

# Schedule recurring agent or shell workflows
posse schedule create --name nightly-audit --cron "0 2 * * *" --agent claude --project myapp --prompt "Audit yesterday's commits for regressions"

# Hot-switch themes, install official plugins, or search session history
posse theme set tokyo-night
posse plugin install posse.android
posse history search "reconnect"
```

---

## Architecture

```mermaid
flowchart LR
  subgraph Mac["Mac Host"]
    W["Native Window<br/>posse app (MyGo)"] -- Unix Socket --> D["Daemon<br/>posse daemon"]
    C["CLI / Agents<br/>posse ..."] -- Unix Socket --> D
    P3["L3 Device Plugins<br/>posse.android / posse.ios"] -- Socket + SHM --> D
    D --> T["PTY + libghostty-vt"]
  end
  M["Mobile App (Flutter)"] -- "WebSocket / QUIC / Tailscale<br/>End-to-End Encrypted" --> D
  R["SSH Headless Remotes<br/>macOS / Linux"] -. "SSH Socket Forward" .- W
  L["Feishu / Lark Bots<br/>lark-cli Streams"] -- Card 2.0 --> D
```

A single `posse` binary acts as the native window, persistent daemon, and CLI. The daemon owns all terminals and workspace state while the desktop window, mobile app, and Feishu gateway connect as clients; daemon upgrades hand live terminals over seamlessly.

---

## Build from Source

Requires Go (version in `go.mod`, fetched automatically via `GOTOOLCHAIN=auto`) and Xcode. In mainland China, set `export GOPROXY=https://goproxy.cn,direct` first.

```sh
git clone https://github.com/syanbo/posse.git && cd posse
. scripts/ts-tags.sh && posse_apply_ts_tags && go build -o bin/posse ./cmd/posse
. scripts/ts-tags.sh && posse_apply_ts_tags && go tool mygo build -platform darwin/arm64 -skip-dmg -sign - -skip-notarize
# Use darwin/amd64 on Intel Macs
```

Ad-hoc signed local builds do not auto-update and will not be overwritten by official releases. Further docs:

- Mobile client build: [`mobile/README.md`](mobile/README.md)
- Development & verification commands: [`AGENTS.md`](AGENTS.md)
- Release & packaging guide: [`docs/release.md`](docs/release.md)
- Contributing & Security: [`CONTRIBUTING.md`](CONTRIBUTING.md) · [`SECURITY.md`](SECURITY.md)

---

## Acknowledgments

- [MyGo](https://github.com/egoist/mygo): native desktop UI framework.
- [Ghostty](https://github.com/ghostty-org/ghostty): `libghostty-vt` terminal engine.
- [Orca](https://github.com/stablyai/orca): interaction design and mobile protocol handshake inspiration.
- [WebStorm](https://www.jetbrains.com/webstorm/): Git UI workflows and terminology.
- [herdr](https://github.com/herdrdev/herdr), [cmux](https://github.com/manaflow-ai/cmux): Dock badges, agent web tabs, and split-pane inspiration.
- [libghostty for Dart / flterm](https://github.com/elias8/libghostty): mobile terminal engine bindings and widget (`mobile/third_party/flterm`).
- [Moonlight](https://moonlight-stream.org), [RustDesk](https://github.com/rustdesk/rustdesk): remote desktop bitrate telemetry and capture recovery reference.
- [Nerd Fonts](https://www.nerdfonts.com): mobile terminal symbol font.
- [Pele](https://github.com/obsidianmd/pele), [Mayoi](https://github.com/sorrycc/Mayoi): Mermaid layout and UI polish inspiration.
- [Alma](https://alma.now): encrypted binary frame transport inspiration.
- Coding agents that helped build Posse: [Claude Code](https://github.com/anthropics/claude-code), [Codex](https://github.com/openai/codex), [Grok Build](https://docs.x.ai/build/overview), Antigravity (`agy`), plus all open-source maintainers in `go.mod` and `mobile/pubspec.yaml`.

## License

[MIT](LICENSE). The “Posse” name and app icon are not licensed with the code; please use a different name and icon for modified distributions.
