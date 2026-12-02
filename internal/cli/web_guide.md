# Drive web pages in the Posse window (posse web)

Posse's web tabs are real WebKit pages inside the Posse window, next to the terminals. Use them to check a dev server, fill a form or read a page the user is looking at. They need the Posse window to be open; if a command says the window is not open, ask the user to open Posse instead of retrying.

Commands act on the web tabs of your workspace (the one this terminal is in). With several tabs, they use the one shown most recently; `--tab N` picks another (numbers come from `posse web open` and `posse web list`). Every command takes `--json`, `--workspace W` and `--timeout D` (default 30s).

## Typical loop

```bash
posse web open http://localhost:3000      # prints the tab number
posse web wait                            # until the page has loaded
posse web snapshot                        # interactive elements with refs like [e3]
posse web fill e3 "alice@example.com"
posse web click e5
posse web wait --for text "Welcome"
posse web screenshot                      # prints a PNG path; read the image to see the page
```

Take a fresh `snapshot` after the page changes: refs stay on the elements they were given to, new elements get new refs, and a new page starts over.

## Commands

| Command | What it does |
|---|---|
| `open <url> [--reuse [--tab N]]` | Open and show a web tab in your workspace without moving keyboard focus. `--reuse` uses the selected web tab or the most recently shown one, opening a new tab if neither exists. With `--tab N`, reuse that specific tab. `localhost:3000` and local HTML file paths also work. |
| `list` | Your workspace's web tabs; `*` marks the one used without `--tab`. |
| `goto <url>`, `reload`, `back`, `forward` | Navigate the tab. They return at once; follow with `wait`. |
| `wait [--for load\|selector <css>\|text <s>]` | `load` waits for the page's load event. `selector` and `text` can match the new page as soon as it is committed, while resources such as images are still loading. Exit code 3 on timeout. |
| `snapshot` | Visible interactive elements, headings and landmarks as an indented list: `[ref] role "name" value=… checked disabled focused -> href`. |
| `click <ref\|css>` | Scroll into view and click (pointer and mouse events, then click). |
| `fill <ref\|css> <text>` | Set a text field, textarea, contenteditable or select (by option value or text), firing input and change. |
| `press <key> [--on <ref\|css>]` | Key on the focused element: Enter, Tab, Escape, Space, Backspace, arrows, or one character. |
| `eval <js>` (`-` reads stdin) | Run JavaScript as the body of an async function; `return` a value to get it back as JSON. |
| `screenshot [--selector <ref\|css>] [-o path]` | PNG of the visible page (or cropped to a specific ref/selector), saved to a temp file unless `-o`. |
| `console` | The page's last 300 console messages and uncaught errors since it loaded. |
| `errors` | Console errors, uncaught exceptions, unhandled rejections, and failed fetch/XHR/resource requests. |
| `network [--failed] [--limit N]` | Recent failed fetch/XHR/resource requests (status >= 400 or network errors) with truncated text previews. |
| `devtools` | Toggle Web Inspector for the web tab. |
| `device <iphone\|se\|pixel\|ipad\|off> [--landscape]` | Show the page at a phone's (or iPad's) CSS size with its user agent, and reload it; `screenshot` then captures that size. `off` goes back to desktop. Follow with `wait`. |

## Limits

- Keys and clicks are synthetic DOM events. Enter submits the form of a focused input, Tab moves focus, Space toggles checkboxes and presses buttons, Enter on links and buttons clicks them; other keys only reach the page's own handlers (no text is typed: use `fill`).
- Same-origin iframes and open shadow roots are inspected; cross-origin iframes and closed shadow roots are not seen.
- `open` makes the tab the current one of your workspace's file tab, but the window only shows the workspace selected in its sidebar. A tab that has never been on screen cannot be captured (`screenshot` says so); the other commands work.
- Pages run with the user's cookies of the Posse window, not those of their browser.
- `device` sets the width and the user agent only: no touch events, safe areas or device pixel ratio. Sites that pick the mobile layout by `ontouchstart` will still look like desktop.
