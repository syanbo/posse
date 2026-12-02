// posse web 与开发者抽屉在页面里共用的脚本，挂在 window.__posse 上。
// 页面载入时经 PreloadScript 注入一次，console 与失败请求从页面脚本运行前就开始记。
(() => {
  if (window.__posse) return;

  const MAX_LOGS = 300;
  const MAX_NET = 100;
  const MAX_TEXT = 2048;
  const MAX_FIND = 1000;

  let eventSeq = 0;
  const logs = [];
  const failedNet = [];

  const trunc = (s, n = MAX_TEXT) => {
    s = String(s ?? "");
    return s.length > n ? s.slice(0, n) + "…" : s;
  };
  const fmt = (v) => {
    if (typeof v === "string") return trunc(v);
    if (v instanceof Error) return trunc(v.stack || String(v));
    try {
      return trunc(JSON.stringify(v));
    } catch {
      return trunc(String(v));
    }
  };
  const pushLog = (level, text, kind = "console") => {
    logs.push({ seq: ++eventSeq, level, kind, text: trunc(text), time: Date.now() });
    if (logs.length > MAX_LOGS) logs.shift();
  };
  const record = (level, args) => {
    pushLog(level, Array.from(args, fmt).join(" "), "console");
  };
  const pushNet = (entry) => {
    failedNet.push({ seq: ++eventSeq, time: Date.now(), ...entry });
    if (failedNet.length > MAX_NET) failedNet.shift();
  };

  for (const level of ["log", "info", "warn", "error", "debug"]) {
    const orig = console[level];
    if (typeof orig !== "function") continue;
    console[level] = function (...args) {
      record(level, args);
      return orig.apply(this, args);
    };
  }
  addEventListener(
    "error",
    (e) => {
      // 资源加载失败（img/script/link 等）在捕获阶段到达 window，target 是元素本身。
      const t = e.target;
      if (t && t !== window && t.nodeType === 1) {
        const resURL = t.currentSrc || t.src || t.href || "";
        if (resURL) {
          pushNet({
            kind: "resource",
            method: "GET",
            url: trunc(resURL, 512),
            status: 0,
            durationMs: 0,
            error: `failed to load <${String(t.localName || "resource").toLowerCase()}>`,
          });
        }
        return;
      }
      // 没有出处的 "Script error." 是 eval 表达式试探编译失败或跨域脚本的错误，没有内容。
      if (!e.filename && e.message === "Script error.") return;
      const loc = e.filename ? ` (${e.filename}:${e.lineno})` : "";
      const detail = e.error && e.error.stack ? e.error.stack : `${e.message}${loc}`;
      pushLog("error", detail, "exception");
    },
    true,
  );
  addEventListener("unhandledrejection", (e) => {
    pushLog("error", `Unhandled rejection: ${fmt(e.reason)}`, "rejection");
  });

  // 仅记录失败的 fetch（status >= 400 或网络异常）；文本/JSON 预览流式读满 2KB 即 cancel，
  // 绝不对 SSE 或大响应做全量 clone.text()。
  const isTextLike = (ct) => {
    if (!ct) return true;
    const low = String(ct).toLowerCase();
    if (low.includes("event-stream")) return false;
    return low.startsWith("text/") || low.includes("json") || low.includes("xml") || low.includes("javascript") || low.includes("urlencoded");
  };
  const readPreview = async (res) => {
    try {
      const ct = res.headers?.get("content-type") || "";
      if (!isTextLike(ct) || !res.body) return "";
      const clone = res.clone();
      const reader = clone.body.getReader();
      const dec = new TextDecoder();
      let out = "";
      try {
        while (out.length < MAX_TEXT) {
          const { value, done } = await reader.read();
          if (done) break;
          out += dec.decode(value, { stream: true });
        }
      } finally {
        reader.cancel().catch(() => {});
      }
      return trunc(out, MAX_TEXT);
    } catch {
      return "";
    }
  };

  if (typeof window.fetch === "function") {
    const origFetch = window.fetch;
    window.fetch = function (input, init) {
      const start = Date.now();
      const method = String((init && init.method) || (input && typeof input === "object" && input.method) || "GET").toUpperCase();
      const url = typeof input === "string" ? input : (input && input.url) || String(input || "");
      return origFetch.apply(this, arguments).then(
        (res) => {
          if (res && res.status >= 400) {
            const dur = Date.now() - start;
            readPreview(res).then((preview) => {
              pushNet({
                kind: "fetch",
                method,
                url: trunc(res.url || url, 512),
                status: res.status,
                durationMs: dur,
                preview,
              });
            });
          }
          return res;
        },
        (err) => {
          pushNet({
            kind: "fetch",
            method,
            url: trunc(url, 512),
            status: 0,
            durationMs: Date.now() - start,
            error: fmt(err),
          });
          throw err;
        },
      );
    };
  }

  if (typeof window.XMLHttpRequest === "function") {
    const XHR = window.XMLHttpRequest;
    const origOpen = XHR.prototype.open;
    const origSend = XHR.prototype.send;
    let xhrGen = 0;
    XHR.prototype.open = function (method, url) {
      this.__posseNet = { gen: ++xhrGen, method: String(method || "GET").toUpperCase(), url: String(url || "") };
      return origOpen.apply(this, arguments);
    };
    XHR.prototype.send = function () {
      const meta = this.__posseNet || { gen: ++xhrGen, method: "GET", url: "" };
      this.__posseNet = meta;
      meta.start = Date.now();
      const xhr = this;
      let done = false;
      const recordXHR = (errText) => {
        if (done || xhr.__posseNet !== meta) return;
        done = true;
        const status = xhr.status || 0;
        if (!errText && status < 400) return;
        let preview = "";
        try {
          const rt = xhr.responseType;
          if (rt === "" || rt === "text") {
            preview = trunc(xhr.responseText || "", MAX_TEXT);
          } else if (rt === "json" && xhr.response != null) {
            preview = fmt(xhr.response);
          }
        } catch {}
        pushNet({
          kind: "xhr",
          method: meta.method,
          url: trunc(xhr.responseURL || meta.url, 512),
          status,
          durationMs: Date.now() - (meta.start || Date.now()),
          preview,
          error: errText || "",
        });
      };
      const onAbort = () => {
        if (xhr.__posseNet === meta) done = true;
      };
      xhr.addEventListener("load", () => recordXHR(""), { once: true });
      xhr.addEventListener("error", () => recordXHR("network error"), { once: true });
      xhr.addEventListener("timeout", () => recordXHR("timeout"), { once: true });
      xhr.addEventListener("abort", onAbort, { once: true });
      return origSend.apply(this, arguments);
    };
  }

  let seq = 0;
  const implicitRole = (el) => {
    const tag = el.localName;
    switch (tag) {
      case "a":
        return el.hasAttribute("href") ? "link" : "";
      case "button":
      case "summary":
        return "button";
      case "select":
        return el.multiple || el.size > 1 ? "listbox" : "combobox";
      case "textarea":
        return "textbox";
      case "input": {
        const t = (el.type || "text").toLowerCase();
        if (t === "hidden") return "";
        if (["button", "submit", "reset", "image"].includes(t)) return "button";
        if (t === "checkbox") return "checkbox";
        if (t === "radio") return "radio";
        if (t === "range") return "slider";
        if (t === "search") return "searchbox";
        return "textbox";
      }
      case "h1":
      case "h2":
      case "h3":
      case "h4":
      case "h5":
      case "h6":
        return "heading";
      case "nav":
        return "navigation";
      case "main":
        return "main";
      case "form":
        return "form";
      case "dialog":
        return "dialog";
      case "img":
        return el.getAttribute("alt") ? "img" : "";
    }
    if (el.isContentEditable && !el.parentElement?.isContentEditable) return "textbox";
    return "";
  };
  const interactive = new Set([
    "link", "button", "checkbox", "radio", "combobox", "listbox", "textbox", "searchbox", "slider",
    "switch", "tab", "menuitem", "menuitemcheckbox", "menuitemradio", "option", "spinbutton", "treeitem",
  ]);
  const structural = new Set(["heading", "navigation", "main", "form", "dialog", "alertdialog", "alert", "img", "tablist", "menu"]);
  const visible = (el) => {
    if (el.closest("[aria-hidden=true]")) return false;
    const r = el.getBoundingClientRect();
    if (r.width === 0 && r.height === 0) return false;
    const s = getComputedStyle(el);
    return s.visibility !== "hidden" && s.display !== "none" && s.opacity !== "0";
  };
  const clip = (s, n = 80) => {
    s = (s || "").replace(/\s+/g, " ").trim();
    return s.length > n ? s.slice(0, n - 1) + "…" : s;
  };
  // labelText 是 label 自己的文字：包在里面的输入框、下拉框（连同选项）不算
  const labelText = (l) => {
    const c = l.cloneNode(true);
    c.querySelectorAll("input,select,textarea,button").forEach((n) => n.remove());
    return c.textContent;
  };
  const nameOf = (el, role) => {
    const by = el.getAttribute("aria-labelledby");
    if (by) {
      const root = (el.getRootNode && el.getRootNode()) || el.ownerDocument || document;
      const lookup = (id) =>
        (root.getElementById && root.getElementById(id)) ||
        (el.ownerDocument && el.ownerDocument.getElementById(id)) ||
        document.getElementById(id);
      const t = by.split(/\s+/).map((id) => lookup(id)?.innerText || "").join(" ");
      if (t.trim()) return clip(t);
    }
    const label = el.getAttribute("aria-label");
    if (label) return clip(label);
    if (el.labels && el.labels.length) return clip(Array.from(el.labels, labelText).join(" "));
    // 地标、表单的文字是里面所有元素的，只认显式的名字
    if (structural.has(role) && !["heading", "img"].includes(role)) return "";
    if (el.localName === "input" && ["button", "submit", "reset"].includes(el.type)) return clip(el.value);
    for (const a of ["alt", "title", "placeholder"]) {
      const v = el.getAttribute(a);
      if (v) return clip(v);
    }
    if (["input", "select", "textarea"].includes(el.localName)) return "";
    return clip(el.innerText);
  };
  const describe = (el, role) => {
    let line = role;
    if (role === "heading") {
      const level = el.getAttribute("aria-level") || (/^h[1-6]$/.test(el.localName) ? el.localName[1] : "");
      if (level) line += ` level=${level}`;
    }
    const name = nameOf(el, role);
    if (name) line += ` ${JSON.stringify(name)}`;
    if (el.localName === "select") {
      const opt = el.selectedOptions[0];
      if (opt) line += ` value=${JSON.stringify(clip(opt.text))}`;
    } else if (["input", "textarea"].includes(el.localName) && !["checkbox", "radio", "button", "submit", "reset"].includes(el.type)) {
      if (el.value) line += ` value=${JSON.stringify(el.type === "password" ? "••••" : clip(el.value))}`;
    } else if (el.isContentEditable && role === "textbox") {
      line += ` value=${JSON.stringify(clip(el.innerText))}`;
    }
    if (el.checked || el.getAttribute("aria-checked") === "true") line += " checked";
    if (el.getAttribute("aria-selected") === "true") line += " selected";
    if (el.getAttribute("aria-expanded")) line += ` expanded=${el.getAttribute("aria-expanded")}`;
    if (el.disabled || el.getAttribute("aria-disabled") === "true") line += " disabled";
    const activeRoot = (el.getRootNode && el.getRootNode()) || el.ownerDocument || document;
    if (el === activeRoot.activeElement || el === (el.ownerDocument && el.ownerDocument.activeElement)) line += " focused";
    if (role === "link") {
      const href = el.getAttribute("href");
      if (href && !href.startsWith("javascript:")) line += ` -> ${clip(href, 120)}`;
    }
    return line;
  };
  const refOf = (el) => {
    let ref = el.getAttribute("data-posse-ref");
    if (!ref) {
      ref = "e" + ++seq;
      el.setAttribute("data-posse-ref", ref);
    }
    return ref;
  };

  // snapshot 输出可见的可交互元素和标题、地标，按 DOM 嵌套缩进；可交互元素带 ref。
  // 支持遍历打开的 shadowRoot 和同源 iframe。
  const snapshot = (max = 600) => {
    const lines = [];
    let truncated = false;
    const walk = (node, depth) => {
      for (const el of node.children) {
        if (lines.length >= max) {
          truncated = true;
          return;
        }
        const role = el.getAttribute("role") || implicitRole(el);
        let next = depth;
        if ((interactive.has(role) || structural.has(role)) && visible(el)) {
          const ref = interactive.has(role) ? `[${refOf(el)}] ` : "";
          lines.push("  ".repeat(depth) + "- " + ref + describe(el, role));
          next = depth + 1;
          // 链接、按钮里面的文字已经是它的名字，不再往下
          if (["link", "button", "option", "menuitem", "tab", "heading"].includes(role)) continue;
        }
        if (el.shadowRoot) walk(el.shadowRoot, next);
        if (el.localName === "iframe" && visible(el)) {
          try {
            if (el.contentDocument && el.contentDocument.body) {
              walk(el.contentDocument.body, next);
            }
          } catch {}
        }
        walk(el, next);
      }
    };
    if (document.body) walk(document.body, 0);
    return { url: location.href, title: document.title, tree: lines.join("\n"), count: lines.length, truncated };
  };

  // deepQuery 也找打开的 shadow root 里面：snapshot 会给那里的元素编 ref
  const deepQuery = (root, sel) => {
    const hit = root.querySelector(sel);
    if (hit) return hit;
    for (const el of root.querySelectorAll("*")) {
      if (el.shadowRoot) {
        const inner = deepQuery(el.shadowRoot, sel);
        if (inner) return inner;
      }
      if (el.localName === "iframe") {
        try {
          if (el.contentDocument) {
            const inner = deepQuery(el.contentDocument, sel);
            if (inner) return inner;
          }
        } catch {}
      }
    }
    return null;
  };
  const find = (target) => {
    const sel = /^e\d+$/.test(target) ? `[data-posse-ref="${target}"]` : target;
    const el = deepQuery(document, sel);
    if (!el) throw new Error(`no element matches ${target}; run posse web snapshot for fresh refs`);
    return el;
  };

  const click = (target) => {
    const el = find(target);
    el.scrollIntoView({ block: "center", inline: "center" });
    const r = el.getBoundingClientRect();
    const view = (el.ownerDocument && el.ownerDocument.defaultView) || window;
    const at = { bubbles: true, cancelable: true, composed: true, view, clientX: r.left + r.width / 2, clientY: r.top + r.height / 2, button: 0 };
    el.dispatchEvent(new PointerEvent("pointerdown", { ...at, pointerType: "mouse", isPrimary: true }));
    el.dispatchEvent(new MouseEvent("mousedown", at));
    if (el.focus) el.focus();
    el.dispatchEvent(new PointerEvent("pointerup", { ...at, pointerType: "mouse", isPrimary: true }));
    el.dispatchEvent(new MouseEvent("mouseup", at));
    // 派发的 click 也会触发链接跳转、复选框切换、表单提交这些默认动作
    el.dispatchEvent(new MouseEvent("click", { ...at, detail: 1 }));
    return { url: location.href };
  };

  // fill 照用户输入改值：React 这类框架记着上一次的值，要经原型上的 setter 改，再发 input、change。
  const fill = (target, text) => {
    const el = find(target);
    el.scrollIntoView({ block: "center" });
    el.focus();
    if (el.localName === "select") {
      const opt = Array.from(el.options).find((o) => o.value === text || o.text.trim() === text);
      if (!opt) throw new Error(`no option ${JSON.stringify(text)} in ${target}`);
      el.value = opt.value;
    } else if (el.localName === "input" || el.localName === "textarea") {
      const proto = el.localName === "input" ? HTMLInputElement.prototype : HTMLTextAreaElement.prototype;
      Object.getOwnPropertyDescriptor(proto, "value").set.call(el, text);
    } else if (el.isContentEditable) {
      el.textContent = text;
    } else {
      throw new Error(`${target} is not a text field, select or editable element`);
    }
    el.dispatchEvent(new Event("input", { bubbles: true, composed: true }));
    el.dispatchEvent(new Event("change", { bubbles: true }));
    return { url: location.href };
  };

  const keyCodes = { Enter: 13, Tab: 9, Escape: 27, Backspace: 8, Delete: 46, Space: 32, ArrowUp: 38, ArrowDown: 40, ArrowLeft: 37, ArrowRight: 39, Home: 36, End: 35, PageUp: 33, PageDown: 34 };
  const focusables = () =>
    Array.from(document.querySelectorAll("a[href],button,input,select,textarea,[tabindex],[contenteditable]")).filter(
      (el) => !el.disabled && el.tabIndex >= 0 && visible(el),
    );

  // 单字符按键的 event.code 按美式键盘的物理键给：数字是 Digit1，符号各有名字，不能一律拼 Key。
  const symbolCodes = { " ": "Space", "-": "Minus", "_": "Minus", "=": "Equal", "+": "Equal", "[": "BracketLeft", "{": "BracketLeft", "]": "BracketRight", "}": "BracketRight", "\\": "Backslash", "|": "Backslash", ";": "Semicolon", ":": "Semicolon", "'": "Quote", '"': "Quote", ",": "Comma", "<": "Comma", ".": "Period", ">": "Period", "/": "Slash", "?": "Slash", "`": "Backquote", "~": "Backquote", "!": "Digit1", "@": "Digit2", "#": "Digit3", "$": "Digit4", "%": "Digit5", "^": "Digit6", "&": "Digit7", "*": "Digit8", "(": "Digit9", ")": "Digit0" };
  const codeFor = (key) => {
    if (key.length !== 1) return key;
    if (/[a-z]/i.test(key)) return "Key" + key.toUpperCase();
    if (/[0-9]/.test(key)) return "Digit" + key;
    return symbolCodes[key] || "";
  };

  // press 派发的是脚本合成的按键，浏览器不会照真按键做默认动作，常用的几个在这里补上。
  const press = (key, target) => {
    const el = target ? find(target) : document.activeElement || document.body;
    if (target) el.focus();
    const k = key === "Space" ? " " : key;
    const init = { key: k, code: codeFor(key), keyCode: keyCodes[key] || k.toUpperCase().charCodeAt(0), bubbles: true, cancelable: true, composed: true };
    const go = el.dispatchEvent(new KeyboardEvent("keydown", init));
    if (go && k.length === 1) el.dispatchEvent(new KeyboardEvent("keypress", init));
    if (go) {
      if (key === "Enter") {
        if (el.localName === "input" && el.form) el.form.requestSubmit();
        else if (["a", "button", "summary"].includes(el.localName) || el.getAttribute("role") === "button") el.click();
      } else if (key === "Tab") {
        const list = focusables();
        const next = list[(list.indexOf(el) + 1) % list.length];
        if (next) next.focus();
      } else if (key === "Space" && (el.type === "checkbox" || el.type === "radio" || el.localName === "button")) {
        el.click();
      }
    }
    el.dispatchEvent(new KeyboardEvent("keyup", init));
    return { url: location.href };
  };

  const check = (kind, arg) => {
    switch (kind) {
      case "load":
        return document.readyState === "complete";
      case "selector": {
        const el = deepQuery(document, arg);
        return !!el && visible(el);
      }
      case "text":
        return !!document.body && document.body.innerText.includes(arg);
    }
    throw new Error(`unknown wait kind ${kind}`);
  };

  // --- 页内查找（TreeWalker + CSS.highlights，NoBridge 下替代 mygo FindInPage）---
  let findRanges = [];
  let findIndex = -1;
  let findKey = "";
  let findStyle = null;
  let findSheet = null;
  let findColorKey = "";
  let findShadowRoots = [];
  let usedSelectionFallback = false;
  const buildFindCSS = (markBg, markOnBg) =>
    `::highlight(posse-find){background:${markBg};color:inherit}` +
    `::highlight(posse-find-active){background:${markOnBg};color:inherit}`;
  const adoptFindSheet = (root, sheet) => {
    if (!root || !sheet || !Array.isArray(root.adoptedStyleSheets)) return false;
    if (!root.adoptedStyleSheets.includes(sheet)) {
      root.adoptedStyleSheets = [...root.adoptedStyleSheets, sheet];
    }
    return true;
  };
  const ensureFindStyle = (markBg, markOnBg, shadows) => {
    const bg = markBg || "rgba(245,197,66,0.28)";
    const bgOn = markOnBg || "rgba(245,197,66,0.65)";
    const css = buildFindCSS(bg, bgOn);
    const ck = `${bg}|${bgOn}`;
    // 优先使用 constructable CSSStyleSheet + adoptedStyleSheets，绕开严格 style-src CSP 并覆盖命中的 shadowRoot。
    if (typeof CSSStyleSheet === "function" && Array.isArray(document.adoptedStyleSheets)) {
      try {
        if (!findSheet) findSheet = new CSSStyleSheet();
        if (findColorKey !== ck) {
          findSheet.replaceSync(css);
          findColorKey = ck;
        }
        adoptFindSheet(document, findSheet);
        for (const sr of shadows || []) {
          adoptFindSheet(sr, findSheet);
        }
        return;
      } catch {}
    }
    const host = document.head || document.documentElement;
    if (!host) return;
    if (!findStyle || !findStyle.isConnected) {
      findStyle = document.createElement("style");
      host.appendChild(findStyle);
    }
    if (findColorKey !== ck) {
      findStyle.textContent = css;
      findColorKey = ck;
    }
  };
  const stopFind = () => {
    findRanges = [];
    findIndex = -1;
    findKey = "";
    findShadowRoots = [];
    if (typeof CSS !== "undefined" && CSS.highlights) {
      CSS.highlights.delete("posse-find");
      CSS.highlights.delete("posse-find-active");
    }
    if (usedSelectionFallback) {
      usedSelectionFallback = false;
      try {
        const sel = window.getSelection();
        if (sel) sel.removeAllRanges();
      } catch {}
    }
    return { matches: 0, active: 0 };
  };
  const collectFindRanges = (root, needle, matchCase, out, shadows) => {
    const skip = new Set(["SCRIPT", "STYLE", "NOSCRIPT", "TEMPLATE", "TEXTAREA"]);
    const tw = document.createTreeWalker(root, NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT);
    let node;
    while ((node = tw.nextNode()) && out.length < MAX_FIND) {
      if (node.nodeType === 1) {
        if (node.shadowRoot) {
          shadows.push(node.shadowRoot);
          collectFindRanges(node.shadowRoot, needle, matchCase, out, shadows);
        }
        continue;
      }
      const p = node.parentElement;
      if (!p || skip.has(p.tagName) || !visible(p)) continue;
      const raw = node.nodeValue || "";
      if (!raw) continue;
      const hay = matchCase ? raw : raw.toLowerCase();
      let from = 0;
      while (out.length < MAX_FIND) {
        const idx = hay.indexOf(needle, from);
        if (idx < 0) break;
        const r = document.createRange();
        r.setStart(node, idx);
        r.setEnd(node, idx + needle.length);
        out.push(r);
        from = idx + needle.length;
      }
    }
  };
  const findText = (text, opts = {}) => {
    if (!text) return stopFind();
    const matchCase = !!opts.matchCase;
    const backward = !!opts.backward;
    const next = !!opts.next;
    const needle = matchCase ? text : text.toLowerCase();
    const key = `${matchCase ? "1" : "0"}:${text}`;
    if (!next || key !== findKey || findRanges.length === 0) {
      findRanges = [];
      findShadowRoots = [];
      if (document.body) collectFindRanges(document.body, needle, matchCase, findRanges, findShadowRoots);
      findKey = key;
      findIndex = findRanges.length ? (backward ? findRanges.length - 1 : 0) : -1;
    } else if (findRanges.length > 0) {
      findIndex = (findIndex + (backward ? -1 : 1) + findRanges.length) % findRanges.length;
    }
    if (findRanges.length === 0) {
      if (typeof CSS !== "undefined" && CSS.highlights) {
        CSS.highlights.delete("posse-find");
        CSS.highlights.delete("posse-find-active");
      }
      return { matches: 0, active: 0 };
    }
    const active = findRanges[findIndex];
    const el = active.startContainer.parentElement;
    if (el && el.scrollIntoView) el.scrollIntoView({ block: "center", inline: "nearest" });
    if (typeof CSS !== "undefined" && CSS.highlights && typeof Highlight !== "undefined") {
      ensureFindStyle(opts.markBg, opts.markOnBg, findShadowRoots);
      CSS.highlights.set("posse-find", new Highlight(...findRanges));
      CSS.highlights.set("posse-find-active", new Highlight(active));
    } else {
      usedSelectionFallback = true;
      const sel = window.getSelection();
      if (sel) {
        sel.removeAllRanges();
        sel.addRange(active);
      }
    }
    return { matches: findRanges.length, active: findIndex + 1 };
  };

  // --- 元素拾取与坐标查询（供原生遮罩和 screenshot --selector 共用）---
  let inspectedEl = null;
  const viewportInfo = () => {
    const vv = window.visualViewport;
    return {
      vw: window.innerWidth || document.documentElement.clientWidth || 0,
      vh: window.innerHeight || document.documentElement.clientHeight || 0,
      vScale: vv ? vv.scale : 1,
      vLeft: vv ? vv.offsetLeft : 0,
      vTop: vv ? vv.offsetTop : 0,
    };
  };
  const cssSelector = (el) => {
    if (!el || el.nodeType !== 1) return "";
    if (el.id) return `#${CSS.escape(el.id)}`;
    const parts = [];
    let cur = el;
    for (let depth = 0; cur && cur.nodeType === 1 && depth < 5; depth++) {
      let part = cur.localName;
      if (cur.id) {
        parts.unshift(`#${CSS.escape(cur.id)}`);
        break;
      }
      const cls = Array.from(cur.classList || []).slice(0, 2).map((c) => `.${CSS.escape(c)}`).join("");
      part += cls;
      if (cur.parentElement) {
        const siblings = Array.from(cur.parentElement.children).filter((s) => s.localName === cur.localName);
        if (siblings.length > 1) part += `:nth-of-type(${siblings.indexOf(cur) + 1})`;
      }
      parts.unshift(part);
      cur = cur.parentElement;
    }
    return parts.join(" > ");
  };
  const sourceHint = (el) => {
    let cur = el;
    for (let i = 0; cur && i < 6; i++, cur = cur.parentElement) {
      for (const attr of ["data-insp-path", "data-locator", "data-source-file", "data-source-loc"]) {
        const v = cur.getAttribute && cur.getAttribute(attr);
        if (v) return v;
      }
      const vue = cur.__vueParentComponent;
      if (vue && vue.type && vue.type.__file) return String(vue.type.__file);
      if (cur.__svelte_meta && cur.__svelte_meta.loc) {
        const loc = cur.__svelte_meta.loc;
        return `${loc.file}:${loc.line}`;
      }
      for (const k of Object.keys(cur)) {
        if (k.startsWith("__reactFiber$")) {
          let f = cur[k];
          for (let j = 0; f && j < 8; j++, f = f.return) {
            const name = f.type && (f.type.displayName || f.type.name);
            if (name && typeof name === "string") return `<${name}>`;
          }
        }
      }
    }
    return "";
  };
  const elementRect = (el) => {
    const r = el.getBoundingClientRect();
    let ox = 0;
    let oy = 0;
    let win = el.ownerDocument && el.ownerDocument.defaultView;
    while (win && win !== window) {
      const frame = win.frameElement;
      if (!frame) break;
      const fr = frame.getBoundingClientRect();
      ox += fr.left + (frame.clientLeft || 0);
      oy += fr.top + (frame.clientTop || 0);
      win = win.parent;
    }
    return { x: r.left + ox, y: r.top + oy, w: r.width, h: r.height };
  };
  const parentOf = (el) => {
    if (!el) return null;
    if (el.parentElement) {
      return el.parentElement === document.documentElement ? null : el.parentElement;
    }
    const root = el.getRootNode && el.getRootNode();
    if (root && root.host) {
      return root.host === document.documentElement ? null : root.host;
    }
    const win = el.ownerDocument && el.ownerDocument.defaultView;
    if (win && win !== window && win.frameElement) {
      return win.frameElement;
    }
    return null;
  };
  const describeInspect = (el, full) => {
    if (!el || el.nodeType !== 1) return { found: false, ...viewportInfo() };
    const rect = elementRect(el);
    const out = {
      found: true,
      tag: el.localName,
      id: el.id || "",
      classes: Array.from(el.classList || []).slice(0, 6),
      selector: cssSelector(el),
      rect,
      canParent: !!parentOf(el),
      canChild: Array.from(el.children || []).some(visible),
      ...viewportInfo(),
    };
    if (full) {
      const cs = getComputedStyle(el);
      const keys = ["display", "position", "width", "height", "color", "backgroundColor", "fontSize", "fontWeight", "padding", "margin", "borderRadius", "gap"];
      const styles = {};
      for (const k of keys) {
        const v = cs[k];
        if (v && v !== "none" && v !== "0px" && v !== "normal" && v !== "auto" && v !== "rgba(0, 0, 0, 0)") {
          styles[k] = v;
        }
      }
      out.styles = styles;
      out.html = trunc(el.outerHTML || "", 1500);
      out.source = sourceHint(el);
    }
    return out;
  };
  const deepElementAt = (x, y) => {
    let el = document.elementFromPoint(x, y);
    let ox = 0;
    let oy = 0;
    for (let depth = 0; el && depth < 12; depth++) {
      if (el.shadowRoot && el.shadowRoot.elementFromPoint) {
        const inner = el.shadowRoot.elementFromPoint(x - ox, y - oy);
        if (inner && inner !== el) {
          el = inner;
          continue;
        }
      }
      if (el.localName === "iframe") {
        try {
          if (el.contentDocument && el.contentDocument.elementFromPoint) {
            const fr = el.getBoundingClientRect();
            const dx = fr.left + (el.clientLeft || 0);
            const dy = fr.top + (el.clientTop || 0);
            const inner = el.contentDocument.elementFromPoint(x - ox - dx, y - oy - dy);
            if (inner) {
              ox += dx;
              oy += dy;
              el = inner;
              continue;
            }
          }
        } catch {}
      }
      break;
    }
    return el;
  };
  const inspectAt = (x, y, full = false) => {
    inspectedEl = deepElementAt(x, y);
    return describeInspect(inspectedEl, full);
  };
  const inspectStep = (dir, full = true) => {
    if (!inspectedEl || !inspectedEl.isConnected) return { found: false, ...viewportInfo() };
    if (dir < 0) {
      const p = parentOf(inspectedEl);
      if (p) inspectedEl = p;
    } else if (dir > 0) {
      const child = Array.from(inspectedEl.children || []).find(visible);
      if (child) inspectedEl = child;
    }
    return describeInspect(inspectedEl, full);
  };
  const inspectCurrent = () => describeInspect(inspectedEl, true);
  const inspectClear = () => {
    inspectedEl = null;
    return true;
  };
  const rectOf = (target) => {
    const el = find(target);
    el.scrollIntoView({ block: "center", inline: "center", behavior: "instant" });
    return { rect: elementRect(el), ...viewportInfo() };
  };

  const stat = () => {
    let errCount = failedNet.length;
    for (const l of logs) {
      if (l.level === "error") errCount++;
    }
    return { seq: eventSeq, errors: errCount, logs: logs.length, failedNet: failedNet.length };
  };
  const since = (afterSeq = 0) => {
    const base = afterSeq > eventSeq ? 0 : afterSeq;
    return {
      seq: eventSeq,
      logs: logs.filter((l) => l.seq > base),
      failedNet: failedNet.filter((n) => n.seq > base),
    };
  };
  const clearLogs = () => {
    logs.length = 0;
    failedNet.length = 0;
    return { seq: eventSeq };
  };
  const errors = () => ({
    logs: logs.filter((l) => l.level === "error"),
    failedNet: failedNet.slice(),
  });
  const network = (limit = 100) => {
    const n = Math.max(1, Math.min(MAX_NET, Number(limit) || MAX_NET));
    return failedNet.slice(-n);
  };

  Object.defineProperty(window, "__posse", {
    value: Object.freeze({
      snapshot,
      click,
      fill,
      press,
      check,
      console: () => logs.slice(),
      find: findText,
      stopFind,
      stat,
      since,
      clearLogs,
      errors,
      network,
      inspectAt,
      inspectStep,
      inspectCurrent,
      inspectClear,
      rectOf,
    }),
  });
})();
//# sourceURL=posse-webctl.js
