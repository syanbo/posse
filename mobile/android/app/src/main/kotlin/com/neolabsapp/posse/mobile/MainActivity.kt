package com.neolabsapp.posse.mobile

import android.Manifest
import android.content.ContentValues
import android.content.Context
import android.content.pm.PackageManager
import android.graphics.Color
import android.media.MediaScannerConnection
import android.net.ConnectivityManager
import android.net.Network
import android.net.NetworkCapabilities
import android.os.Build
import android.os.Bundle
import android.os.Environment
import android.os.ParcelFileDescriptor
import android.provider.MediaStore
import android.view.View
import android.view.WindowManager
import android.webkit.MimeTypeMap
import androidx.core.view.WindowCompat
import io.flutter.embedding.android.FlutterActivity
import io.flutter.embedding.engine.FlutterEngine
import io.flutter.embedding.engine.FlutterShellArgs
import io.flutter.plugin.common.MethodChannel
import java.io.File

class MainActivity : FlutterActivity() {
    // 安卓 9 及以下等写存储权限的那次调用
    private var pending: (() -> Unit)? = null
    private var pendingResult: MethodChannel.Result? = null
    // 等相机权限的那次 authorize
    private var cameraResult: MethodChannel.Result? = null
    // 等麦克风权限的回调队列：合并同一轮并发请求，不覆盖前者
    private val micCallbacks = mutableListOf<(Boolean) -> Unit>()
    private var micRequestInFlight = false
    private var update: AppUpdate? = null
    private var desk: DeskPlugin? = null
    private var voice: VoicePlugin? = null
    private var initialEdgeToEdgeApplied = false

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        applyEdgeToEdgeWindow()
    }

    @Suppress("DEPRECATION")
    override fun getFlutterShellArgs(): FlutterShellArgs {
        val args = super.getFlutterShellArgs()
        val explicitImpeller = args.toArray().any {
            it.startsWith("--${FlutterShellArgs.ARG_KEY_TOGGLE_IMPELLER}")
        }
        if (!explicitImpeller && shouldDisableImpeller()) {
            args.add(FlutterShellArgs.ARG_DISABLE_IMPELLER)
        }
        return args
    }

    // Flutter Impeller 在 OpenGLES 后端下存在上游缺陷（flutter/flutter#195424）：
    // 退出 SurfaceView 混合合成（如远程桌面退页、收折/关闭小窗或关闭视频）后，下一次退后台再回前台
    // 会触发 EGL_BAD_ACCESS，导致整个界面永久黑屏。
    // 低于 Android 10、缺少 Vulkan 1.1 或海思麒麟（Impeller 拒绝其 Vulkan 驱动并回退到 OpenGLES）
    // 设备回退到 Skia，保留现代 Vulkan 机型的 Impeller 渲染。
    private fun shouldDisableImpeller(): Boolean {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return true
        if (!packageManager.hasSystemFeature(PackageManager.FEATURE_VULKAN_HARDWARE_VERSION, VULKAN_VERSION_1_1)) {
            return true
        }
        return isHisiDevice()
    }

    private fun isHisiDevice(): Boolean {
        val hw = Build.HARDWARE.lowercase()
        val board = Build.BOARD.lowercase()
        if (hw.contains("kirin") || hw.contains("hisi") || hw.startsWith("hi36") || hw.startsWith("hi62") ||
            board.contains("kirin") || board.contains("hisi")
        ) {
            return true
        }
        return deskIsHisiDecoder(deskHevcDecoder())
    }

    override fun onPostResume() {
        super.onPostResume()
        // FlutterActivity.onPostResume -> PlatformPlugin.updateSystemUiOverlays 会在首帧到达前
        // 重置回旧版 LAYOUT_FULLSCREEN（缺少底部边到边），首次冷启动时同步覆盖一次避免闪屏底部出黑条；
        // API < 29 下 Flutter 的 SystemUiMode.edgeToEdge 为空操作，回前台时需保留底部边到边标志。
        if (!initialEdgeToEdgeApplied) {
            initialEdgeToEdgeApplied = true
            applyEdgeToEdgeWindow()
        } else if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) {
            @Suppress("DEPRECATION")
            window.decorView.systemUiVisibility =
                window.decorView.systemUiVisibility or
                    View.SYSTEM_UI_FLAG_LAYOUT_STABLE or
                    View.SYSTEM_UI_FLAG_LAYOUT_FULLSCREEN or
                    View.SYSTEM_UI_FLAG_LAYOUT_HIDE_NAVIGATION
        }
    }

    private fun applyEdgeToEdgeWindow() {
        // 先清掉旧版 systemUiVisibility 再调用 setDecorFitsSystemWindows(false)，
        // 避免 Android 11/12 兼容桥接层在旧标志写入后重新给底部导航栏留黑边。
        @Suppress("DEPRECATION")
        window.statusBarColor = Color.TRANSPARENT
        @Suppress("DEPRECATION")
        window.navigationBarColor = Color.TRANSPARENT
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            window.isStatusBarContrastEnforced = false
            window.isNavigationBarContrastEnforced = false
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            @Suppress("DEPRECATION")
            window.decorView.systemUiVisibility = View.SYSTEM_UI_FLAG_LAYOUT_STABLE
            window.attributes = window.attributes.apply {
                layoutInDisplayCutoutMode =
                    WindowManager.LayoutParams.LAYOUT_IN_DISPLAY_CUTOUT_MODE_ALWAYS
            }
        } else {
            @Suppress("DEPRECATION")
            window.decorView.systemUiVisibility =
                View.SYSTEM_UI_FLAG_LAYOUT_STABLE or
                    View.SYSTEM_UI_FLAG_LAYOUT_FULLSCREEN or
                    View.SYSTEM_UI_FLAG_LAYOUT_HIDE_NAVIGATION
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                window.attributes = window.attributes.apply {
                    layoutInDisplayCutoutMode =
                        WindowManager.LayoutParams.LAYOUT_IN_DISPLAY_CUTOUT_MODE_SHORT_EDGES
                }
            }
        }
        WindowCompat.setDecorFitsSystemWindows(window, false)
    }

    override fun configureFlutterEngine(flutterEngine: FlutterEngine) {
        super.configureFlutterEngine(flutterEngine)
        appContext = applicationContext
        tsInit()
        val messenger = flutterEngine.dartExecutor.binaryMessenger
        flutterEngine.platformViewsController.registry
            .registerViewFactory("posse/qr", QrScanViewFactory(messenger, this))
        val desk = DeskPlugin(this, flutterEngine.renderer, messenger)
        this.desk = desk
        flutterEngine.platformViewsController.registry.registerViewFactory("posse/desk/view", desk.viewFactory)
        voice = VoicePlugin(this, messenger) { cb ->
            micCallbacks.add(cb)
            if (!micRequestInFlight) {
                micRequestInFlight = true
                requestPermissions(arrayOf(Manifest.permission.RECORD_AUDIO), REQUEST_RECORD_AUDIO)
            }
        }
        update = AppUpdate(this, messenger)
        MethodChannel(messenger, "posse/qr").setMethodCallHandler { call, result ->
            if (call.method != "authorize") {
                result.notImplemented()
                return@setMethodCallHandler
            }
            if (checkSelfPermission(Manifest.permission.CAMERA) == PackageManager.PERMISSION_GRANTED) {
                result.success(true)
                return@setMethodCallHandler
            }
            cameraResult?.success(false)
            cameraResult = result
            requestPermissions(arrayOf(Manifest.permission.CAMERA), REQUEST_CAMERA)
        }
        MethodChannel(messenger, "posse/tailscale").setMethodCallHandler { call, result ->
            if (call.method != "stateDir") {
                result.notImplemented()
                return@setMethodCallHandler
            }
            try {
                val dir = File(noBackupFilesDir, "tailscale")
                if (!dir.exists() && !dir.mkdirs()) {
                    result.error("failed", "failed to create tailscale state directory", null)
                    return@setMethodCallHandler
                }
                result.success(dir.absolutePath)
            } catch (e: Exception) {
                result.error("failed", e.message ?: "failed to prepare tailscale state directory", null)
            }
        }
        MethodChannel(flutterEngine.dartExecutor.binaryMessenger, "posse/downloads")
            .setMethodCallHandler { call, result ->
                if (call.method != "save") {
                    result.notImplemented()
                    return@setMethodCallHandler
                }
                val path = call.argument<String>("path")!!
                val name = call.argument<String>("name")!!
                val run = { saveInBackground(File(path), name, result) }
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q ||
                    checkSelfPermission(Manifest.permission.WRITE_EXTERNAL_STORAGE) ==
                    PackageManager.PERMISSION_GRANTED
                ) {
                    run()
                } else {
                    pending = run
                    pendingResult = result
                    requestPermissions(arrayOf(Manifest.permission.WRITE_EXTERNAL_STORAGE), REQUEST_WRITE)
                }
            }
    }

    // 首页按返回只退到后台、不关 Activity，和 iOS 一样连接留着。安卓 16 的预测性返回不经过这里，
    // Activity 照样被关掉，靠下面 onDestroy 断开连接
    override fun popSystemNavigator(): Boolean {
        moveTaskToBack(true)
        return true
    }

    // Activity 关掉时 Flutter 引擎跟着销毁、进程还在：先让 Go 断开 QUIC 连接、不再回调，
    // 否则之后的连接事件调到失效的 Dart 回调上，进程崩溃（小米上进程被冻住，回到前台解冻时必现）
    override fun onStop() {
        desk?.onAppBackgrounded()
        voice?.onAppBackgrounded()
        super.onStop()
    }

    override fun onDestroy() {
        micRequestInFlight = false
        val pendingMic = micCallbacks.toList()
        micCallbacks.clear()
        pendingMic.forEach { it(false) }
        quicReset()
        desk?.dispose()
        voice?.dispose()
        super.onDestroy()
    }

    override fun onResume() {
        super.onResume()
        desk?.onAppForegrounded()
        update?.resumed()
    }

    override fun onRequestPermissionsResult(requestCode: Int, permissions: Array<out String>, grantResults: IntArray) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults)
        if (requestCode == REQUEST_CAMERA) {
            cameraResult?.success(grantResults.firstOrNull() == PackageManager.PERMISSION_GRANTED)
            cameraResult = null
            return
        }
        if (requestCode == REQUEST_RECORD_AUDIO) {
            micRequestInFlight = false
            val granted = grantResults.firstOrNull() == PackageManager.PERMISSION_GRANTED
            val callbacks = micCallbacks.toList()
            micCallbacks.clear()
            callbacks.forEach { it(granted) }
            return
        }
        if (requestCode != REQUEST_WRITE) return
        val run = pending
        val result = pendingResult
        pending = null
        pendingResult = null
        if (grantResults.firstOrNull() == PackageManager.PERMISSION_GRANTED) {
            run?.invoke()
        } else {
            result?.error("denied", "storage permission denied", null)
        }
    }

    // 复制可能有几百 MB，不放在主线程；回复要回到主线程。
    private fun saveInBackground(src: File, name: String, result: MethodChannel.Result) {
        Thread {
            try {
                val saved = save(src, name)
                runOnUiThread { result.success(saved) }
            } catch (e: Exception) {
                runOnUiThread { result.error("failed", e.message, null) }
            }
        }.start()
    }

    // 存进"下载/Posse"，返回实际的文件名（重名时系统或这里会改成 "x (1).md"）。
    private fun save(src: File, name: String): String {
        val ext = name.substringAfterLast('.', "").lowercase()
        val mime = MimeTypeMap.getSingleton().getMimeTypeFromExtension(ext) ?: "application/octet-stream"
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            val values = ContentValues().apply {
                put(MediaStore.Downloads.DISPLAY_NAME, name)
                put(MediaStore.Downloads.MIME_TYPE, mime)
                put(MediaStore.Downloads.RELATIVE_PATH, "${Environment.DIRECTORY_DOWNLOADS}/Posse")
                put(MediaStore.Downloads.IS_PENDING, 1)
            }
            val uri = contentResolver.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, values)
                ?: throw IllegalStateException("MediaStore insert failed")
            try {
                contentResolver.openOutputStream(uri)!!.use { out -> src.inputStream().use { it.copyTo(out) } }
                contentResolver.update(uri, ContentValues().apply { put(MediaStore.Downloads.IS_PENDING, 0) }, null, null)
            } catch (e: Exception) {
                contentResolver.delete(uri, null, null)
                throw e
            }
            contentResolver.query(uri, arrayOf(MediaStore.Downloads.DISPLAY_NAME), null, null, null)?.use {
                if (it.moveToFirst()) return it.getString(0)
            }
            return name
        }
        @Suppress("DEPRECATION")
        val dir = File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), "Posse")
        dir.mkdirs()
        val base = name.substringBeforeLast('.')
        val dot = if (ext.isEmpty()) "" else ".$ext"
        var dest = File(dir, name)
        var n = 1
        while (dest.exists()) dest = File(dir, "$base (${n++})$dot")
        src.copyTo(dest)
        MediaScannerConnection.scanFile(this, arrayOf(dest.path), arrayOf(mime), null)
        return dest.name
    }

    companion object {
        init {
            System.loadLibrary("posse_quic")
        }

        @Volatile
        private var appContext: Context? = null

        // 在 packages/posse_quic/go/jni_android.go
        @JvmStatic
        private external fun quicReset()

        // 在 packages/posse_quic/go/jni_android.go：注册底层物理网络绑定回调
        @JvmStatic
        private external fun tsInit()

        // 由 Go (tsnet netns) 通过 JNI 调用：把 socket 绑定到底层非 VPN 物理网络，避免与系统 VPN 环路。
        // 使用 ParcelFileDescriptor.fromFd 拷贝 fd 后绑定，关闭拷贝不影响 Go 持有的原始 fd。
        @JvmStatic
        fun bindSocketToActiveNetwork(fd: Int): Int {
            val ctx = appContext ?: return 0
            val cm = ctx.getSystemService(ConnectivityManager::class.java) ?: return 0
            val net = pickUnderlyingNetwork(cm)
            if (net == null) {
                // 若存在活跃 VPN 但找不到底层物理网络，返回错误避免发包回环进 VPN；否则放行默认路由。
                return if (hasActiveVpn(cm)) -2 else 0
            }
            return try {
                ParcelFileDescriptor.fromFd(fd).use { pfd ->
                    net.bindSocket(pfd.fileDescriptor)
                }
                0
            } catch (_: Exception) {
                -1
            }
        }

        private fun pickUnderlyingNetwork(cm: ConnectivityManager): Network? {
            val active = cm.activeNetwork
            if (active != null && isUnderlyingNetwork(cm, active, requireValidated = true)) {
                return active
            }
            @Suppress("DEPRECATION")
            val all = cm.allNetworks
            for (net in all) {
                if (isUnderlyingNetwork(cm, net, requireValidated = true)) {
                    return net
                }
            }
            if (active != null && isUnderlyingNetwork(cm, active, requireValidated = false)) {
                return active
            }
            for (net in all) {
                if (isUnderlyingNetwork(cm, net, requireValidated = false)) {
                    return net
                }
            }
            return null
        }

        private fun isUnderlyingNetwork(
            cm: ConnectivityManager,
            net: Network,
            requireValidated: Boolean,
        ): Boolean {
            val caps = cm.getNetworkCapabilities(net) ?: return false
            if (!caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)) return false
            if (!caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)) return false
            if (requireValidated && !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED)) {
                return false
            }
            return true
        }

        private fun hasActiveVpn(cm: ConnectivityManager): Boolean {
            val active = cm.activeNetwork ?: return false
            val caps = cm.getNetworkCapabilities(active) ?: return false
            return caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN) ||
                !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)
        }

        private const val VULKAN_VERSION_1_1 = 0x401000
        private const val REQUEST_WRITE = 7301
        private const val REQUEST_CAMERA = 7302
        private const val REQUEST_RECORD_AUDIO = 7303
    }
}
