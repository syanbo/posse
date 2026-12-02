package com.posse.device;

import android.content.Context;
import android.content.pm.ApplicationInfo;
import android.net.TetheringManager;
import android.net.wifi.SoftApConfiguration;
import android.net.wifi.WifiManager;
import android.os.Build;
import android.os.Looper;
import android.os.SystemClock;

import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.lang.reflect.InvocationTargetException;
import java.lang.reflect.Method;
import java.nio.charset.StandardCharsets;
import java.util.Objects;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;

public final class Hotspot {
    private final WifiManager wifi;
    private final TetheringManager tether;
    private final String[] wifiInterfaces;
    private static final String[] SECURITIES = {"open", "wpa2", "transition", "wpa3"};

    private static final class Failure extends Exception {
        final String kind;
        Failure(String kind) { this.kind = kind; }
    }

    private static Object call(Object target, String method, Class<?>[] types, Object... args) throws Exception {
        return target.getClass().getMethod(method, types).invoke(target, args);
    }

    private static Object read(Object target, String method) throws Exception {
        return call(target, method, new Class<?>[0]);
    }

    static Context shellContext() throws Exception {
        // app_process 没有 APK 的 Context。使用当前 shell UID 自己的包，让服务正常检查权限和归属。
        if (android.os.Process.myUid() != 2000 || Build.VERSION.SDK_INT < 30) throw new Failure("unsupported");
        Class<?> threadType = Class.forName("android.app.ActivityThread");
        Object thread = threadType.getMethod("systemMain").invoke(null);
        Context sys = (Context) read(thread, "getSystemContext");
        ApplicationInfo info = sys.getPackageManager().getApplicationInfo("com.android.shell", 0);
        if (info.uid != android.os.Process.myUid()) throw new Failure("permission");
        Class<?> compat = Class.forName("android.content.res.CompatibilityInfo");
        Object pkg = call(thread, "getPackageInfoNoCheck", new Class<?>[]{ApplicationInfo.class, compat},
                info, compat.getField("DEFAULT_COMPATIBILITY_INFO").get(null));
        Method create = Class.forName("android.app.ContextImpl").getDeclaredMethod("createAppContext",
                threadType, Class.forName("android.app.LoadedApk"));
        create.setAccessible(true);
        Context context = (Context) create.invoke(null, thread, pkg);
        if (!"com.android.shell".equals(context.getOpPackageName())) throw new Failure("permission");
        return context;
    }

    Hotspot(Context context) throws Exception {
        wifi = context.getSystemService(WifiManager.class);
        tether = context.getSystemService(TetheringManager.class);
        if (wifi == null || tether == null) throw new Failure("unsupported");
        wifiInterfaces = (String[]) read(tether, "getTetherableWifiRegexs");
        if (wifiInterfaces == null || wifiInterfaces.length == 0) throw new Failure("unsupported");
    }

    private boolean enabled() throws Exception {
        // 只读取系统已经共享上网的 Wi-Fi 接口，本地热点或 USB 共享均不算。
        String[] active = (String[]) read(tether, "getTetheredIfaces");
        if (active == null) return false;
        for (String iface : active)
            for (String regex : wifiInterfaces)
                if (iface.matches(regex)) return true;
        return false;
    }

    private SoftApConfiguration current() throws Exception {
        SoftApConfiguration cfg = (SoftApConfiguration) read(wifi, "getSoftApConfiguration");
        if (cfg == null) throw new Failure("unsupported");
        return cfg;
    }

    private static String band(SoftApConfiguration cfg) throws Exception {
        int[] bands = Build.VERSION.SDK_INT >= 31 ? (int[]) read(cfg, "getBands") :
                new int[]{(Integer) read(cfg, "getBand")};
        int mask = 0;
        for (int b : bands) mask |= b;
        if (mask < 1 || mask > 15) throw new Failure("unsupported");
        if (mask == 1) return "2.4";
        if (mask == 2) return "5";
        if (mask == 4) return "6";
        return "auto";
    }

    private static JSONObject describe(SoftApConfiguration cfg, boolean on) throws Exception {
        int sec = cfg.getSecurityType();
        String ssid = cfg.getSsid(), pass = cfg.getPassphrase();
        if (sec < 0 || sec >= SECURITIES.length || ssid == null || (sec != 0 && pass == null)) {
            throw new Failure("unsupported");
        }
        return new JSONObject().put("SSID", ssid).put("Password", pass == null ? "" : pass)
                .put("Security", SECURITIES[sec]).put("Band", band(cfg)).put("Enabled", on);
    }

    private static boolean same(JSONObject a, JSONObject b) throws Exception {
        for (String field : new String[]{"SSID", "Password", "Band", "Security"}) {
            if (!a.getString(field).equals(b.getString(field))) return false;
        }
        return true;
    }

    private SoftApConfiguration changed(SoftApConfiguration cfg, JSONObject old, JSONObject target) throws Exception {
        // 拷贝系统对象，只覆盖用户改过的字段，保留固定频道、双频、隐藏 SSID 和客户端列表等。
        Object builder = SoftApConfiguration.Builder.class.getConstructor(SoftApConfiguration.class).newInstance(cfg);
        String ssid = target.getString("SSID"), security = target.getString("Security");
        String password = target.getString("Password"), nextBand = target.getString("Band");
        if (!ssid.equals(old.getString("SSID"))) call(builder, "setSsid", new Class<?>[]{String.class}, ssid);
        if (!security.equals(old.getString("Security")) || !password.equals(old.getString("Password"))) {
            int type = java.util.Arrays.asList(SECURITIES).indexOf(security);
            if (type < 0) throw new Failure("rejected");
            call(builder, "setPassphrase", new Class<?>[]{String.class, int.class}, type == 0 ? null : password, type);
        }
        if (!nextBand.equals(old.getString("Band"))) {
            int mask;
            switch (nextBand) {
                case "2.4": mask = 1; break;
                case "5": mask = 2; break;
                case "6": mask = 4; break;
                // 普通 WPA2 不能使用 6GHz，自动优先选择设备支持的 2.4 或 5GHz。
                case "auto": mask = 3; break;
                default: throw new Failure("rejected");
            }
            call(builder, "setBand", new Class<?>[]{int.class}, mask);
        }
        return (SoftApConfiguration) read(builder, "build");
    }

    private void save(SoftApConfiguration cfg) throws Exception {
        if (!(Boolean) call(wifi, "setSoftApConfiguration", new Class<?>[]{SoftApConfiguration.class}, cfg)) {
            throw new Failure("rejected");
        }
    }

    private void switchSharing(boolean on) throws Exception {
        if (on) {
            CountDownLatch done = new CountDownLatch(1);
            AtomicInteger code = new AtomicInteger(-1);
            TetheringManager.TetheringRequest request = new TetheringManager.TetheringRequest.Builder(
                    TetheringManager.TETHERING_WIFI).build();
            tether.startTethering(request, Runnable::run, new TetheringManager.StartTetheringCallback() {
                public void onTetheringStarted() { code.set(0); done.countDown(); }
                public void onTetheringFailed(int reason) { code.set(reason); done.countDown(); }
            });
            if (!done.await(5, TimeUnit.SECONDS)) throw new Failure("state");
            if (code.get() == TetheringManager.TETHER_ERROR_NO_CHANGE_TETHERING_PERMISSION ||
                    code.get() == TetheringManager.TETHER_ERROR_NO_ACCESS_TETHERING_PERMISSION) throw new Failure("permission");
            if (code.get() != 0) throw new Failure("rejected");
        } else {
            call(tether, "stopTethering", new Class<?>[]{int.class}, TetheringManager.TETHERING_WIFI);
        }
        long deadline = SystemClock.elapsedRealtime() + 4500;
        while (enabled() != on) {
            if (SystemClock.elapsedRealtime() > deadline) throw new Failure("state");
            SystemClock.sleep(100);
        }
    }

    JSONObject run(JSONObject req) throws Exception {
        SoftApConfiguration before = current();
        boolean wasOn = enabled();
        JSONObject initial = describe(before, wasOn), target = req.optJSONObject("Config");
        if (target == null) return initial;
        JSONObject expected = req.optJSONObject("Expected");
        if (expected != null && (!same(initial, expected) || expected.getBoolean("Enabled") != wasOn)) {
            throw new Failure("conflict");
        }
        boolean dirty = !same(initial, target), on = req.getBoolean("On");
        SoftApConfiguration after = dirty ? changed(before, initial, target) : before;
        boolean saved = false, stopped = false;
        try {
            if (dirty) { save(after); saved = true; }
            if (wasOn && (dirty || !on)) { switchSharing(false); stopped = true; }
            if (on && (dirty || !wasOn)) switchSharing(true);
            JSONObject actual = describe(current(), enabled());
            if (!same(actual, target) || on != actual.getBoolean("Enabled")) throw new Failure("state");
            return actual;
        } catch (Exception err) {
            // 仅撤回本次仍在生效的设置，其他进程在期间改写配置时不覆盖。
            if (saved) {
                if (!Objects.equals(current(), after)) throw new Failure("state");
                save(before);
            }
            if (stopped && wasOn && !enabled()) switchSharing(true);
            throw err;
        }
    }

    private static void reply(JSONObject result) {
        System.out.println(result.toString());
        System.out.flush();
        System.exit(0);
    }

    private static void fail(Throwable err) {
        while (err instanceof InvocationTargetException && err.getCause() != null) err = err.getCause();
        String kind = err instanceof Failure ? ((Failure) err).kind :
                err instanceof SecurityException ? "permission" :
                err instanceof IllegalArgumentException ? "rejected" : "unsupported";
        // 系统异常文本可能含 SSID 或密码，只返回固定原因。
        try { reply(new JSONObject().put("Error", kind)); } catch (Exception ignored) { System.exit(1); }
    }

    public static void main(String[] args) {
        try {
            if (Looper.myLooper() == null) Looper.prepareMainLooper();
            Context context = shellContext();
            new Thread(() -> {
                try {
                    BufferedReader in = new BufferedReader(new InputStreamReader(System.in, StandardCharsets.UTF_8));
                    JSONObject req = new JSONObject(in.readLine());
                    reply(new JSONObject().put("Config", new Hotspot(context).run(req)));
                } catch (Throwable err) { fail(err); }
            }).start();
            Looper.loop();
        } catch (Throwable err) { fail(err); }
    }
}
