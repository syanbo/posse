package com.posse.device;

import android.app.ActivityManager;
import android.content.Context;
import android.net.ConnectivityManager;
import android.net.LinkProperties;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.ProxyInfo;
import android.net.Uri;
import android.net.wifi.WifiConfiguration;
import android.net.wifi.WifiInfo;
import android.net.wifi.WifiManager;
import android.os.Looper;
import android.os.SystemClock;
import android.util.Base64;

import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.File;
import java.io.InputStreamReader;
import java.io.RandomAccessFile;
import java.lang.reflect.InvocationTargetException;
import java.nio.channels.FileLock;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.Arrays;
import java.util.Collections;
import java.util.List;

public final class WifiProxy {
    private static final class Failure extends Exception {
        final String reason;
        Failure(String reason) { this.reason = reason; }
    }

    private static final class Connected {
        final WifiConfiguration config;
        final String identity;
        final String display;
        Connected(WifiConfiguration config) throws Exception {
            this.config = config;
            identity = "N:" + config.networkId + ":" + hash(config.SSID);
            display = config.SSID.length() >= 2 && config.SSID.startsWith("\"") && config.SSID.endsWith("\"") ?
                    config.SSID.substring(1, config.SSID.length() - 1) : config.SSID;
        }
        String token() throws Exception {
            ProxyInfo p = config.getHttpProxy();
            return isPAC(p) ? identity + "/" + hash(p.getPacFileUrl().toString()) : identity;
        }
        JSONObject reply() throws Exception {
            return fields(config.getHttpProxy()).put("network", token()).put("ssid", display).put("error", "");
        }
    }

    private final WifiManager wifi;
    private final ConnectivityManager connections;

    WifiProxy(Context c) throws Failure {
        wifi = c.getSystemService(WifiManager.class);
        connections = c.getSystemService(ConnectivityManager.class);
        if (wifi == null || connections == null) throw new Failure("unsupported");
    }

    private static String hash(String value) throws Exception {
        byte[] bytes = MessageDigest.getInstance("SHA-256").digest(value.getBytes(StandardCharsets.UTF_8));
        return Base64.encodeToString(bytes, Base64.URL_SAFE | Base64.NO_WRAP | Base64.NO_PADDING);
    }

    private static boolean isPAC(ProxyInfo p) {
        return p != null && p.getPacFileUrl() != null && !Uri.EMPTY.equals(p.getPacFileUrl());
    }

    private static JSONObject fields(ProxyInfo p) throws Exception {
        boolean pac = isPAC(p);
        boolean direct = !pac && p != null && p.getHost() != null && !p.getHost().isEmpty();
        return new JSONObject().put("pac", pac).put("host", direct ? p.getHost() : "")
                .put("port", direct ? Integer.toString(p.getPort()) : "")
                .put("bypass", direct && p.getExclusionList() != null ? String.join(",", p.getExclusionList()) : "");
    }

    private static boolean matches(JSONObject a, JSONObject b) throws Exception {
        return a.getBoolean("pac") == b.getBoolean("pac") && a.getString("host").equals(b.getString("host")) &&
                a.getString("port").equals(b.getString("port")) && a.getString("bypass").equals(b.getString("bypass"));
    }

    private static ProxyInfo requested(JSONObject request) throws Exception {
        String host = request.getString("host"), port = request.getString("port"), bypass = request.getString("bypass");
        if (request.optBoolean("pac")) throw new Failure("rejected");
        if (host.isEmpty() && port.isEmpty() && bypass.isEmpty()) return null;
        int number;
        try { number = Integer.parseInt(port); } catch (NumberFormatException e) { throw new Failure("rejected"); }
        if (host.isEmpty() || number < 1 || number > 65535) throw new Failure("rejected");
        List<String> exclude = bypass.isEmpty() ? Collections.emptyList() : Arrays.asList(bypass.split(",", -1));
        return ProxyInfo.buildDirectProxy(host, number, exclude);
    }

    private Connected current() throws Exception {
        if ((Integer) ActivityManager.class.getMethod("getCurrentUser").invoke(null) != 0) throw new Failure("unsupported");
        WifiInfo info = wifi.getConnectionInfo();
        if (info == null || info.getNetworkId() < 0) throw new Failure("disconnected");
        String ssid = info.getSSID();
        if (ssid == null || ssid.equals("<unknown ssid>")) throw new Failure("permission");
        List<WifiConfiguration> configs = wifi.getConfiguredNetworks();
        if (configs == null) throw new Failure("permission");
        for (WifiConfiguration config : configs) {
            if (config.networkId == info.getNetworkId() && ssid.equals(config.SSID)) return new Connected(config);
        }
        throw new Failure("permission");
    }

    private Network link(int id) {
        Network only = null;
        int count = 0;
        for (Network n : connections.getAllNetworks()) {
            NetworkCapabilities cap = connections.getNetworkCapabilities(n);
            if (cap == null || !cap.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) || cap.hasTransport(NetworkCapabilities.TRANSPORT_VPN)) continue;
            if (cap.getTransportInfo() instanceof WifiInfo && ((WifiInfo) cap.getTransportInfo()).getNetworkId() == id) return n;
            only = n;
            count++;
        }
        // 部分系统会在 capabilities 里隐去网络 ID，仅有一条物理 Wi-Fi 时仍能唯一对应。
        return count == 1 ? only : null;
    }

    private boolean stored(Connected network, JSONObject want) throws Exception {
        List<WifiConfiguration> configs = wifi.getConfiguredNetworks();
        if (configs == null) return false;
        for (WifiConfiguration cfg : configs) {
            if (cfg.networkId == network.config.networkId && network.config.SSID.equals(cfg.SSID)) {
                return matches(fields(cfg.getHttpProxy()), want);
            }
        }
        return false;
    }

    private JSONObject run(JSONObject req) throws Exception {
        Connected before = current();
        if (!req.has("network")) return before.reply();
        if (!before.token().equals(req.getString("network")) || !matches(fields(before.config.getHttpProxy()), req.getJSONObject("expected"))) throw new Failure("changed");
        ProxyInfo target = requested(req);
        JSONObject want = fields(target);
        if (!matches(fields(before.config.getHttpProxy()), want) || isPAC(before.config.getHttpProxy())) {
            // 重新取连接和配置后才复制，保留 Wi-Fi 的认证、IP、计费等其余设置。
            Connected last = current();
            if (!last.token().equals(before.token()) || !matches(fields(last.config.getHttpProxy()), req.getJSONObject("expected"))) throw new Failure("changed");
            WifiConfiguration update = new WifiConfiguration(last.config);
            update.setHttpProxy(target);
            if (wifi.updateNetwork(update) != last.config.networkId) throw new Failure("rejected");
        }
        long deadline = SystemClock.elapsedRealtime() + 2000;
        do {
            try {
                Connected after = current();
                if (!after.identity.equals(before.identity)) break;
                Network network = link(after.config.networkId);
                LinkProperties lp = network == null ? null : connections.getLinkProperties(network);
                if (lp != null && matches(fields(after.config.getHttpProxy()), want) && matches(fields(lp.getHttpProxy()), want)) return after.reply();
            } catch (Failure e) {
                if (!e.reason.equals("disconnected")) throw e;
            }
            SystemClock.sleep(150);
        } while (SystemClock.elapsedRealtime() < deadline);
        throw new Failure(stored(before, want) ? "pending" : "changed");
    }

    public static void main(String[] args) {
        JSONObject reply;
        try {
            if (Looper.myLooper() == null) Looper.prepareMainLooper();
            Context c = Hotspot.shellContext();
            BufferedReader reader = new BufferedReader(new InputStreamReader(System.in, StandardCharsets.UTF_8));
            JSONObject req = new JSONObject(reader.readLine());
            try (RandomAccessFile lock = new RandomAccessFile(new File(c.getFilesDir(), "posse-wifi-proxy.lock"), "rw");
                 FileLock hold = lock.getChannel().lock()) {
                reply = new WifiProxy(c).run(req);
            }
        } catch (Throwable err) {
            while (err instanceof InvocationTargetException && err.getCause() != null) err = err.getCause();
            String reason = err instanceof Failure ? ((Failure)err).reason : err instanceof SecurityException ? "permission" :
                    err instanceof IllegalArgumentException ? "rejected" : "unsupported";
            try { reply = new JSONObject().put("error", reason); } catch (Exception e) { return; }
        }
        System.out.println(reply.toString());
        System.out.flush();
        System.exit(0);
    }
}
