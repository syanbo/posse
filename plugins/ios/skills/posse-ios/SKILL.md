---
name: posse-ios
description: "Inspect, debug, and control local iOS simulators and USB physical iPhones with `posse ios`: read compact UI hierarchies with [eN] refs (with occluded-element detection) or Vision OCR, run auto-settling tap/tap-text/scroll-to/swipe/drag/pinch/fill/key/alert/perform/wait/batch actions (via native simulator bridge or self-developed PosseIOSRunner on USB iPhone), capture annotated screenshots, record lossless MP4 video and export frames without ffmpeg, install .ipa/.app, launch apps with --env/--restart, read live logs and symbolicated crash logs, and pull dev container files. Use when running inside Posse (POSSE_TERMINAL_ID is set) and working with an iOS simulator or USB iPhone."
---

Before running any `posse ios` command, run `posse ios guide` and follow it: it is the guide for this exact posse-ios plugin version.

Key workflow defaults:
- Write actions (`tap`, `tap-text`, `swipe`, `drag`, `pinch`, `fill`, `key`, `perform`, `batch`) **auto-settle** animations and return a fresh UI tree—do not manually add `sleep` or `--settle 300ms` (use `--settle 0` only to skip waiting, or `wait` for slow network loading).
- Use `posse ios scroll-to <text|condition> [--direction down|up|left|right] [--tap]` instead of blind `swipe` loops to locate off-screen items deterministically with automatic end-of-list detection.
- `alert <buttons|accept|dismiss|tap>`, `perform <toggle|adjust>`, `crashes`, and `launch --env/--restart` work on both iOS simulators and USB physical iPhones.
