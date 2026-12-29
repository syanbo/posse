package com.posse.device;

import android.accessibilityservice.AccessibilityServiceInfo;
import android.app.UiAutomation;
import android.content.Context;
import android.graphics.Point;
import android.graphics.Rect;
import android.hardware.display.DisplayManager;
import android.os.Build;
import android.os.Looper;
import android.util.Xml;
import android.view.Display;
import android.view.accessibility.AccessibilityEvent;
import android.view.accessibility.AccessibilityNodeInfo;
import android.view.accessibility.AccessibilityWindowInfo;

import org.xmlpull.v1.XmlSerializer;

import java.io.BufferedOutputStream;
import java.io.BufferedReader;
import java.io.ByteArrayOutputStream;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.lang.reflect.Constructor;
import java.lang.reflect.InvocationTargetException;
import java.lang.reflect.Method;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.HashSet;
import java.util.List;
import java.util.Set;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.Executors;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.ScheduledFuture;
import java.util.concurrent.TimeUnit;

// 通过长连 app_process 按需连接 UiAutomation 即时读取 UI 树，空闲 5 秒自动断开，避免持续占用无障碍槽位。
public final class UiHierarchy {
    private static final String HELPER_ABI = "posse-ui-hierarchy-v2";
    private static final int CONNECT_FLAGS = UiAutomation.FLAG_DONT_SUPPRESS_ACCESSIBILITY_SERVICES;
    private static final long IDLE_DISCONNECT_MS = 5_000L;
    private static final int MAX_XML_BYTES = 4 * 1024 * 1024;
    private static final int MAX_DEPTH = 128;

    private final Context context;
    private final Object lock = new Object();
    private final ScheduledExecutorService scheduler = Executors.newSingleThreadScheduledExecutor(r -> {
        Thread t = new Thread(r, "posse-ui-idle");
        t.setDaemon(true);
        return t;
    });

    private UiAutomation automation;
    private ScheduledFuture<?> idleTask;
    private long idleGen;

    private static final class Failure extends Exception {
        final String code;
        Failure(String code, String message) {
            super(message);
            this.code = code;
        }
    }

    private static final class BoundedOutputStream extends ByteArrayOutputStream {
        private final int limit;

        BoundedOutputStream(int initial, int limit) {
            super(initial);
            this.limit = limit;
        }

        private void ensureBudget(int extra) throws java.io.IOException {
            if (count + extra > limit) {
                throw new java.io.IOException("xml_limit");
            }
        }

        @Override
        public synchronized void write(int b) {
            if (count + 1 > limit) {
                throw new IllegalStateException("xml_limit");
            }
            super.write(b);
        }

        @Override
        public synchronized void write(byte[] b, int off, int len) {
            if (count + len > limit) {
                throw new IllegalStateException("xml_limit");
            }
            super.write(b, off, len);
        }
    }

    private static final class Capture {
        final byte[] xml;
        final int width;
        final int height;
        final int rotation;

        Capture(byte[] xml, int width, int height, int rotation) {
            this.xml = xml;
            this.width = width;
            this.height = height;
            this.rotation = rotation;
        }
    }

    private UiHierarchy(Context context) {
        this.context = context;
    }

    private UiAutomation ensureConnected() throws Exception {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.R) {
            throw new Failure("unsupported", "Android 11 or higher is required");
        }
        if (automation != null) {
            return automation;
        }
        UiAutomation instance = createAutomation();
        try {
            connect(instance);
            configure(instance);
        } catch (Throwable err) {
            disconnect(instance);
            throw mapConnectError(err);
        }
        automation = instance;
        return instance;
    }

    private static Exception mapConnectError(Throwable err) {
        Throwable cause = unwrap(err);
        String msg = cause.getMessage();
        if (msg != null && (msg.contains("Already connected") || msg.contains("already registered"))) {
            return new Failure("busy", "another UiAutomation service is connected");
        }
        if (cause instanceof SecurityException) {
            return new Failure("permission", msg != null ? msg : "permission denied");
        }
        if (cause instanceof Failure) {
            return (Failure) cause;
        }
        return new Failure("failed", msg != null ? msg : cause.getClass().getSimpleName());
    }

    private static Throwable unwrap(Throwable err) {
        while (err instanceof InvocationTargetException && err.getCause() != null) {
            err = err.getCause();
        }
        return err;
    }

    private static UiAutomation createAutomation() throws Exception {
        Object connection = Class.forName("android.app.UiAutomationConnection")
                .getDeclaredConstructor()
                .newInstance();
        Constructor<?> matched = null;
        for (Constructor<?> ctor : UiAutomation.class.getDeclaredConstructors()) {
            Class<?>[] types = ctor.getParameterTypes();
            if (types.length >= 2 && types.length <= 3
                    && types[0] == Looper.class
                    && types[1].isInstance(connection)
                    && (types.length == 2 || types[2] == int.class)) {
                matched = ctor;
                break;
            }
        }
        if (matched == null) {
            throw new Failure("unsupported", "UiAutomation constructor unavailable");
        }
        matched.setAccessible(true);
        if (matched.getParameterTypes().length == 3) {
            return (UiAutomation) matched.newInstance(Looper.getMainLooper(), connection, CONNECT_FLAGS);
        }
        return (UiAutomation) matched.newInstance(Looper.getMainLooper(), connection);
    }

    private static void connect(UiAutomation instance) throws Exception {
        Method connect = null;
        for (Method m : instance.getClass().getDeclaredMethods()) {
            Class<?>[] types = m.getParameterTypes();
            if ("connect".equals(m.getName()) && types.length == 1 && types[0] == int.class) {
                connect = m;
                break;
            }
        }
        if (connect == null) {
            throw new Failure("unsupported", "UiAutomation.connect(int) unavailable");
        }
        connect.setAccessible(true);
        connect.invoke(instance, CONNECT_FLAGS);
    }

    private static void disconnect(UiAutomation instance) {
        if (instance == null) return;
        try {
            Method m = instance.getClass().getDeclaredMethod("disconnect");
            m.setAccessible(true);
            m.invoke(instance);
        } catch (Throwable ignored) {
        }
    }

    private static void configure(UiAutomation instance) throws InterruptedException {
        CountDownLatch ready = new CountDownLatch(1);
        instance.setOnAccessibilityEventListener(event -> ready.countDown());
        AccessibilityServiceInfo info = new AccessibilityServiceInfo();
        info.eventTypes = AccessibilityEvent.TYPES_ALL_MASK;
        info.feedbackType = AccessibilityServiceInfo.FEEDBACK_GENERIC;
        info.flags = AccessibilityServiceInfo.FLAG_RETRIEVE_INTERACTIVE_WINDOWS
                | AccessibilityServiceInfo.FLAG_REPORT_VIEW_IDS
                | AccessibilityServiceInfo.FLAG_INCLUDE_NOT_IMPORTANT_VIEWS;
        instance.setServiceInfo(info);
        // 静态页面可能不立刻触发事件；只要拿到窗口或收到首个事件就立刻继续，不必傻等超时。
        long deadline = System.nanoTime() + TimeUnit.MILLISECONDS.toNanos(1500);
        while (System.nanoTime() < deadline) {
            if (ready.await(30, TimeUnit.MILLISECONDS)) {
                break;
            }
            List<AccessibilityWindowInfo> probe = instance.getWindows();
            if (probe != null && !probe.isEmpty()) {
                for (AccessibilityWindowInfo w : probe) {
                    if (w != null) w.recycle();
                }
                break;
            }
        }
        instance.setOnAccessibilityEventListener(null);
    }

    private void cancelIdleLocked() {
        idleGen++;
        if (idleTask != null) {
            idleTask.cancel(false);
            idleTask = null;
        }
    }

    private void scheduleIdleDisconnectLocked() {
        cancelIdleLocked();
        final long gen = idleGen;
        idleTask = scheduler.schedule(() -> {
            synchronized (lock) {
                // 仅断开同代次的空闲连接，避免旧定时任务抢锁误断刚复用好的新连接。
                if (gen != idleGen) {
                    return;
                }
                if (automation != null) {
                    disconnect(automation);
                    automation = null;
                }
                idleTask = null;
            }
        }, IDLE_DISCONNECT_MS, TimeUnit.MILLISECONDS);
    }

    private void resetLocked() {
        cancelIdleLocked();
        if (automation != null) {
            disconnect(automation);
            automation = null;
        }
    }

    private void close() {
        synchronized (lock) {
            resetLocked();
        }
        scheduler.shutdownNow();
    }

    private Capture capture() throws Exception {
        synchronized (lock) {
            cancelIdleLocked();
            try {
                UiAutomation instance = ensureConnected();
                Capture result = dumpFrom(instance);
                scheduleIdleDisconnectLocked();
                return result;
            } catch (Throwable err) {
                Throwable cause = unwrap(err);
                if (!(cause instanceof Failure) || !"busy".equals(((Failure) cause).code)) {
                    resetLocked();
                }
                if (cause instanceof Exception) {
                    throw (Exception) cause;
                }
                throw new Failure("failed", cause.getClass().getSimpleName());
            }
        }
    }

    private Capture dumpFrom(UiAutomation instance) throws Exception {
        DisplayManager dm = (DisplayManager) context.getSystemService(Context.DISPLAY_SERVICE);
        Display display = dm != null ? dm.getDisplay(Display.DEFAULT_DISPLAY) : null;
        if (display == null) {
            throw new Failure("failed", "default display unavailable");
        }
        Point size = new Point();
        display.getRealSize(size);
        if (size.x <= 0 || size.y <= 0) {
            throw new Failure("failed", "invalid display size");
        }
        int rotation = display.getRotation();

        List<AccessibilityWindowInfo> windows = instance.getWindows();
        Set<Integer> excluded = new HashSet<>();
        List<AccessibilityNodeInfo> roots = new ArrayList<>();
        String foregroundPackage = null;

        try {
            if (windows != null) {
                for (AccessibilityWindowInfo w : windows) {
                    if (w != null && w.getType() == AccessibilityWindowInfo.TYPE_INPUT_METHOD) {
                        excluded.add(w.getId());
                    }
                }
                for (AccessibilityWindowInfo w : windows) {
                    if (w == null) continue;
                    if (includesWindow(w.getId(), w.getType(), excluded)) {
                        AccessibilityNodeInfo root = w.getRoot();
                        if (root != null) {
                            roots.add(root);
                        }
                    }
                }
            }
            for (int attempt = 0; attempt < 8; attempt++) {
                AccessibilityNodeInfo active = instance.getRootInActiveWindow();
                if (active != null) {
                    boolean retained = false;
                    try {
                        AccessibilityWindowInfo aw = active.getWindow();
                        Integer wtype = null;
                        if (aw != null) {
                            try {
                                wtype = aw.getType();
                            } finally {
                                aw.recycle();
                            }
                        }
                        if (includesWindow(active.getWindowId(), wtype, excluded)) {
                            CharSequence pkg = active.getPackageName();
                            if (pkg != null && pkg.length() > 0) {
                                foregroundPackage = pkg.toString();
                            }
                            boolean exists = false;
                            for (AccessibilityNodeInfo existing : roots) {
                                if (existing.getWindowId() == active.getWindowId()) {
                                    exists = true;
                                    break;
                                }
                            }
                            if (!exists) {
                                roots.add(active);
                                retained = true;
                            }
                        }
                    } finally {
                        if (!retained) {
                            active.recycle();
                        }
                    }
                    break;
                }
                Thread.sleep(25);
            }
            if (roots.isEmpty()) {
                throw new Failure("empty", "UI hierarchy is empty");
            }
            byte[] xml = serialize(roots, foregroundPackage, rotation);
            return new Capture(xml, size.x, size.y, rotation);
        } finally {
            if (windows != null) {
                for (AccessibilityWindowInfo w : windows) {
                    if (w != null) w.recycle();
                }
            }
            for (AccessibilityNodeInfo root : roots) {
                if (root != null) root.recycle();
            }
        }
    }

    private static boolean includesWindow(int id, Integer type, Set<Integer> excluded) {
        return (type == null || type != AccessibilityWindowInfo.TYPE_INPUT_METHOD) && !excluded.contains(id);
    }

    private static byte[] serialize(List<AccessibilityNodeInfo> roots, String foregroundPackage, int rotation) throws Exception {
        BoundedOutputStream nodesOut = new BoundedOutputStream(32 * 1024, MAX_XML_BYTES);
        boolean[] truncated = new boolean[]{false};
        XmlSerializer nodeXml = Xml.newSerializer();
        try {
            nodeXml.setOutput(nodesOut, "UTF-8");
            for (int i = 0; i < roots.size(); i++) {
                writeNode(nodeXml, roots.get(i), i, 0, nodesOut, truncated);
            }
            nodeXml.flush();
        } catch (IllegalStateException err) {
            if ("xml_limit".equals(err.getMessage())) {
                throw new Failure("too_large", "UI hierarchy exceeds 4 MiB");
            }
            throw err;
        }
        StringBuilder hdr = new StringBuilder(160);
        hdr.append("<?xml version='1.0' encoding='UTF-8' standalone='yes' ?>");
        hdr.append("<hierarchy rotation=\"").append(rotation).append("\"");
        if (foregroundPackage != null && !foregroundPackage.isEmpty()) {
            hdr.append(" active-package=\"").append(escapeXMLAttr(cleanXML(foregroundPackage))).append("\"");
        }
        if (truncated[0]) {
            hdr.append(" partial=\"true\" partial-reason=\"max_depth\"");
        }
        hdr.append(" helper-abi=\"").append(HELPER_ABI).append("\">");
        byte[] prefix = hdr.toString().getBytes(StandardCharsets.UTF_8);
        byte[] suffix = "</hierarchy>".getBytes(StandardCharsets.UTF_8);
        if (prefix.length + nodesOut.size() + suffix.length > MAX_XML_BYTES) {
            throw new Failure("too_large", "UI hierarchy exceeds 4 MiB");
        }
        ByteArrayOutputStream full = new ByteArrayOutputStream(prefix.length + nodesOut.size() + suffix.length);
        full.write(prefix);
        nodesOut.writeTo(full);
        full.write(suffix);
        return full.toByteArray();
    }

    private static String escapeXMLAttr(String value) {
        StringBuilder sb = new StringBuilder(value.length());
        for (int i = 0; i < value.length(); i++) {
            char c = value.charAt(i);
            switch (c) {
                case '&': sb.append("&amp;"); break;
                case '"': sb.append("&quot;"); break;
                case '<': sb.append("&lt;"); break;
                case '>': sb.append("&gt;"); break;
                default: sb.append(c); break;
            }
        }
        return sb.toString();
    }

    private static void writeNode(XmlSerializer xml, AccessibilityNodeInfo node, int index, int depth, BoundedOutputStream out, boolean[] truncated) throws Exception {
        if (depth > MAX_DEPTH) {
            truncated[0] = true;
            return;
        }
        if (out.size() >= MAX_XML_BYTES) {
            throw new Failure("too_large", "UI hierarchy exceeds 4 MiB");
        }
        Rect bounds = new Rect();
        node.getBoundsInScreen(bounds);
        boolean isPassword = node.isPassword();
        boolean showingHint = isPassword && node.isShowingHintText();
        CharSequence rawText = (isPassword && !showingHint) ? "" : node.getText();
        xml.startTag(null, "node");
        xml.attribute(null, "index", Integer.toString(index));
        xml.attribute(null, "text", cleanXML(rawText));
        if (showingHint) {
            xml.attribute(null, "showing-hint", "true");
        }
        xml.attribute(null, "resource-id", cleanXML(node.getViewIdResourceName()));
        xml.attribute(null, "class", cleanXML(node.getClassName()));
        xml.attribute(null, "package", cleanXML(node.getPackageName()));
        xml.attribute(null, "content-desc", cleanXML(node.getContentDescription()));
        xml.attribute(null, "checkable", Boolean.toString(node.isCheckable()));
        xml.attribute(null, "checked", Boolean.toString(node.isChecked()));
        xml.attribute(null, "clickable", Boolean.toString(node.isClickable()));
        xml.attribute(null, "enabled", Boolean.toString(node.isEnabled()));
        xml.attribute(null, "focusable", Boolean.toString(node.isFocusable()));
        xml.attribute(null, "focused", Boolean.toString(node.isFocused()));
        xml.attribute(null, "scrollable", Boolean.toString(node.isScrollable()));
        xml.attribute(null, "long-clickable", Boolean.toString(node.isLongClickable()));
        xml.attribute(null, "password", Boolean.toString(isPassword));
        xml.attribute(null, "selected", Boolean.toString(node.isSelected()));
        xml.attribute(null, "visible-to-user", Boolean.toString(node.isVisibleToUser()));
        xml.attribute(null, "bounds", "[" + bounds.left + "," + bounds.top + "][" + bounds.right + "," + bounds.bottom + "]");
        int count = node.getChildCount();
        for (int i = 0; i < count; i++) {
            AccessibilityNodeInfo child = node.getChild(i);
            if (child == null) continue;
            try {
                writeNode(xml, child, i, depth + 1, out, truncated);
            } finally {
                child.recycle();
            }
        }
        xml.endTag(null, "node");
    }

    private static String cleanXML(CharSequence value) {
        if (value == null || value.length() == 0) {
            return "";
        }
        String input = value.toString();
        StringBuilder sb = new StringBuilder(input.length());
        for (int offset = 0; offset < input.length(); ) {
            int cp = input.codePointAt(offset);
            if (cp == 0x9 || cp == 0xA || cp == 0xD
                    || (cp >= 0x20 && cp <= 0xD7FF)
                    || (cp >= 0xE000 && cp <= 0xFFFD)
                    || (cp >= 0x10000 && cp <= 0x10FFFF)) {
                sb.appendCodePoint(cp);
            }
            offset += Character.charCount(cp);
        }
        return sb.toString();
    }

    private static void writeLine(OutputStream out, String line) throws Exception {
        out.write(line.getBytes(StandardCharsets.UTF_8));
        out.write('\n');
        out.flush();
    }

    private static String sanitizeLine(String text) {
        if (text == null || text.isEmpty()) return "unknown error";
        return text.replace('\r', ' ').replace('\n', ' ').trim();
    }

    private static void writeCapture(OutputStream out, Capture c) throws Exception {
        String hdr = "OK " + c.xml.length + " " + c.width + " " + c.height + " " + c.rotation + "\n";
        out.write(hdr.getBytes(StandardCharsets.UTF_8));
        out.write(c.xml);
        out.write('\n');
        out.flush();
    }

    private static void writeError(OutputStream out, Throwable err) {
        Throwable cause = unwrap(err);
        String code = "failed";
        String msg = cause.getMessage();
        if (cause instanceof Failure) {
            code = ((Failure) cause).code;
        } else {
            // 识别同包 Hotspot.shellContext() 抛出的 Failure.kind，避免丢掉 unsupported/permission 码。
            try {
                java.lang.reflect.Field f = cause.getClass().getDeclaredField("kind");
                f.setAccessible(true);
                Object kind = f.get(cause);
                if (kind instanceof String && !((String) kind).isEmpty()) {
                    code = (String) kind;
                    if (msg == null || msg.isEmpty()) {
                        msg = code;
                    }
                }
            } catch (Throwable ignored) {
            }
        }
        msg = sanitizeLine(msg != null ? msg : cause.getClass().getSimpleName());
        try {
            writeLine(out, "ERR " + code + " " + msg);
        } catch (Exception ignored) {
        }
    }

    public static void main(String[] args) {
        boolean daemon = args.length > 0 && "--daemon".equals(args[0]);
        OutputStream out = new BufferedOutputStream(System.out, 64 * 1024);
        try {
            if (Looper.myLooper() == null) {
                Looper.prepareMainLooper();
            }
            Context ctx = Hotspot.shellContext();
            UiHierarchy svc = new UiHierarchy(ctx);
            new Thread(() -> {
                try {
                    if (!daemon) {
                        try {
                            writeCapture(out, svc.capture());
                        } catch (Throwable err) {
                            writeError(out, err);
                        } finally {
                            svc.close();
                        }
                        System.exit(0);
                        return;
                    }
                    BufferedReader in = new BufferedReader(new InputStreamReader(System.in, StandardCharsets.UTF_8));
                    String line;
                    while ((line = in.readLine()) != null) {
                        String cmd = line.trim();
                        if (cmd.isEmpty()) continue;
                        if ("QUIT".equals(cmd)) break;
                        if ("PING".equals(cmd)) {
                            writeLine(out, "PONG");
                            continue;
                        }
                        if ("DUMP".equals(cmd)) {
                            try {
                                writeCapture(out, svc.capture());
                            } catch (Throwable err) {
                                writeError(out, err);
                            }
                            continue;
                        }
                        writeLine(out, "ERR bad_request unknown command");
                    }
                } catch (Throwable err) {
                    writeError(out, err);
                } finally {
                    svc.close();
                    System.exit(0);
                }
            }, "posse-ui-worker").start();
            Looper.loop();
        } catch (Throwable err) {
            writeError(out, err);
            System.exit(1);
        }
    }
}
