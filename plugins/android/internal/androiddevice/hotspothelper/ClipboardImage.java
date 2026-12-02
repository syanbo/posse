package com.posse.device;

import android.app.ActivityManager;
import android.content.ClipData;
import android.content.ClipDescription;
import android.content.ClipboardManager;
import android.content.ContentUris;
import android.content.Context;
import android.content.SharedPreferences;
import android.net.Uri;
import android.os.Environment;
import android.os.Looper;
import android.os.PersistableBundle;
import android.provider.MediaStore;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.io.RandomAccessFile;
import java.nio.channels.FileLock;
import java.nio.file.Files;
import java.nio.file.StandardOpenOption;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Map;
import java.util.regex.Matcher;
import java.util.regex.Pattern;
import java.util.UUID;

public final class ClipboardImage {
    private static final int LIMIT = 20 << 20;
    private static final String DIRECTORY = "Download/Posse Clipboard/";
    private static final String TAG = "com.posse.clipboard.image";
    private static final String MIME = "image/png";

    private static boolean shellUserIsActive() throws Exception {
        // shellContext 使用系统用户的 shell 包。切换到其他用户时不可把图片发给后台用户。
        return (Integer) ActivityManager.class.getMethod("getCurrentUser").invoke(null) == 0;
    }

    private static void writeImage(OutputStream out, int length) throws IOException {
        byte[] buf = new byte[64 << 10];
        for (int left = length; left > 0;) {
            int n = System.in.read(buf, 0, Math.min(buf.length, left));
            if (n < 1) throw new IOException();
            out.write(buf, 0, n);
            left -= n;
        }
        if (System.in.read() != -1) throw new IOException();
    }

    // app_process 并非已安装的应用进程；使用系统的 content 命令按 shell 自身权限访问 MediaStore。
    private static String content(String... args) throws Exception {
        ArrayList<String> command = new ArrayList<>();
        command.add("/system/bin/content");
        command.addAll(Arrays.asList(args));
        Process process = new ProcessBuilder(command).redirectErrorStream(true).start();
        try {
            process.getOutputStream().close();
            ByteArrayOutputStream result = new ByteArrayOutputStream();
            try (InputStream in = process.getInputStream()) {
                byte[] buf = new byte[1024];
                int n;
                while ((n = in.read(buf)) != -1) {
                    if (result.size() + n > 65536) throw new IOException();
                    result.write(buf, 0, n);
                }
            }
            String output = result.toString("UTF-8").trim();
            if (output.contains("SecurityException") || output.contains("Permission Denial")) throw new SecurityException();
            if (process.waitFor() != 0 || output.contains("Error") || output.contains("Exception")) throw new IOException();
            return output;
        } finally {
            process.destroy();
        }
    }

    private static String owned(String filename) {
        if (!filename.matches("Posse-[0-9a-f-]{36}\\.png")) throw new IllegalArgumentException();
        return "_display_name='" + filename + "' AND relative_path='" + DIRECTORY + "' AND (owner_package_name IS NULL OR owner_package_name='com.android.shell')";
    }

    private static String copy(Context c, int length) throws Exception {
        if (length < 1 || length > LIMIT || !shellUserIsActive()) return "unsupported";
        ClipboardManager clipboard = c.getSystemService(ClipboardManager.class);
        if (clipboard == null) return "unsupported";
        // 多个 Posse 进程也共用这把锁；URI 只从 shell 的私有账本回收。
        File lock = new File(c.getFilesDir(), "posse-clipboard-image.lock");
        try (RandomAccessFile f = new RandomAccessFile(lock, "rw"); FileLock hold = f.getChannel().lock()) {
            SharedPreferences records = c.getSharedPreferences(TAG, Context.MODE_PRIVATE);
            Map<String, ?> previous = records.getAll();
            Uri downloads = MediaStore.Downloads.getContentUri(MediaStore.VOLUME_EXTERNAL_PRIMARY);
            String collection = downloads.toString();
            String token = UUID.randomUUID().toString();
            String filename = "Posse-" + token + ".png";
            File dir = new File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), "Posse Clipboard");
            if (!dir.mkdirs() && !dir.isDirectory()) return "storage";
            File image = new File(dir, filename);
            File part = new File(dir, "." + filename + ".part");
            if (!records.edit().putString(filename, filename).commit()) return "storage";
            boolean published = false, handedOver = false;
            String id = null;
            try {
                try (OutputStream out = Files.newOutputStream(part.toPath(), StandardOpenOption.CREATE_NEW, StandardOpenOption.WRITE)) {
                    writeImage(out, length);
                }
                Files.move(part.toPath(), image.toPath());
                published = true;
                content("call", "--uri", "content://media", "--method", "scan_file", "--arg", image.getAbsolutePath());
                String found = content("query", "--uri", collection, "--where", owned(filename), "--projection", "_id");
                Matcher row = Pattern.compile("(?m)^Row: 0 _id=([0-9]+)$").matcher(found);
                if (!row.find()) return "storage";
                id = row.group(1);
                Uri uri = ContentUris.withAppendedId(downloads, Long.parseLong(id));
                if (!records.edit().remove(filename).putString(id, filename).commit()) return "storage";
                if (!shellUserIsActive()) return "unsupported";
                ClipData data = new ClipData("Posse", new String[]{MIME}, new ClipData.Item(uri));
                PersistableBundle extra = new PersistableBundle();
                extra.putString(TAG, token);
                data.getDescription().setExtras(extra);
                clipboard.setPrimaryClip(data);
                handedOver = true;
                ClipDescription desc = clipboard.getPrimaryClipDescription();
                if (desc == null || !desc.hasMimeType(MIME) || desc.getExtras() == null ||
                        !token.equals(desc.getExtras().getString(TAG))) return "unconfirmed";
                // 每次成功后仅删除上一次由 Posse 实际创建、且仍在原位置的资源。
                SharedPreferences.Editor cleaned = records.edit();
                for (Map.Entry<String,?> entry : previous.entrySet()) {
                    try {
                        if (!(entry.getValue() instanceof String) || id.equals(entry.getKey())) continue;
                        String oldName = (String) entry.getValue();
                        String where = owned(oldName);
                        if (entry.getKey().equals(oldName)) {
                            // 上次若中途断线，暂存文件和已发布的行都能按这次留存的名字回收。
                            Files.deleteIfExists(new File(dir, "." + oldName + ".part").toPath());
                            content("delete", "--uri", collection, "--where", where);
                        } else {
                            long old = Long.parseLong(entry.getKey());
                            content("delete", "--uri", ContentUris.withAppendedId(downloads, old).toString(), "--where", where);
                        }
                        cleaned.remove(entry.getKey());
                    } catch (Exception ignored) {
                        // 当前图片已交付，保留旧记录供下次重试清理。
                    }
                }
                cleaned.commit();
                return "ok";
            } finally {
                if (!handedOver) {
                    if (id != null) {
                        try {
                            content("delete", "--uri", ContentUris.withAppendedId(downloads, Long.parseLong(id)).toString(), "--where", owned(filename));
                        } catch (Exception ignored) {}
                    }
                    Files.deleteIfExists(part.toPath());
                    if (published) Files.deleteIfExists(image.toPath());
                    SharedPreferences.Editor cleanup = records.edit().remove(filename);
                    if (id != null) cleanup.remove(id);
                    cleanup.commit();
                }
            }
        }
    }

    public static void main(String[] args) {
        String status = "unsupported";
        try {
            if (Looper.myLooper() == null) Looper.prepareMainLooper();
            status = copy(Hotspot.shellContext(), Integer.parseInt(args[0]));
        } catch (SecurityException e) {
            status = "permission";
        } catch (IOException e) {
            status = "storage";
        } catch (Throwable ignored) {
            // 桥接错误只返回类型，避免把设备路径或剪贴板数据写进日志。
        }
        System.out.println(status);
        System.out.flush();
        System.exit(0);
    }
}
