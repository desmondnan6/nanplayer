package dev.mygo

import android.app.Activity
import android.app.Application
import android.content.Intent
import android.graphics.Color
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.view.Gravity
import android.view.WindowManager
import android.webkit.CookieManager
import android.webkit.WebResourceRequest
import android.webkit.WebSettings
import android.webkit.WebStorage
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Button
import android.widget.LinearLayout
import android.widget.TextView
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import org.json.JSONObject

private const val drive = "https://pan.quark.cn/"
private const val unsupported = Activity.RESULT_FIRST_USER
private const val timedOut = Activity.RESULT_FIRST_USER + 1

class QuarkLoginPlugin : MyGoPlugin {
    override fun call(method: String, args: JSONObject, reply: PluginReply) {
        val host = PluginHost.activity
        if (method != "login" || host == null || host.isFinishing || host.isDestroyed) {
            reply.failure(PluginFailure("Unavailable", "无法打开登录窗口"))
            return
        }
        if (Build.VERSION.SDK_INT < 28) {
            reply.failure(PluginFailure("Unsupported", "WebView 不支持独立登录"))
            return
        }
        PluginHost.startForResult(Intent(host, QuarkLoginActivity::class.java)) { result, data ->
            when (result) {
                Activity.RESULT_OK -> {
                    val session = data?.getStringExtra("session")
                    if (session.isNullOrBlank()) reply.failure(PluginFailure("Missing", "未收到授权结果"))
                    else reply.success(session)
                }
                timedOut -> reply.failure(PluginFailure("Timeout", "登录超时"))
                unsupported -> reply.failure(PluginFailure("Unsupported", "无法隔离登录窗口"))
                else -> reply.success(null)
            }
        }
    }
}

// A private process and its own WebView data directory isolate login from
// every other page. Never fall back to the application's default cookie jar.
class QuarkLoginActivity : Activity() {
    companion object {
        private var isolated = false
    }
    private val timeout = Handler(Looper.getMainLooper())
    private var browser: WebView? = null

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        if (Build.VERSION.SDK_INT >= 28 && Application.getProcessName() == "${packageName}:quark_login" && !isolated) {
            isolated = runCatching { WebView.setDataDirectorySuffix("xiaomu-quark-login") }.isSuccess
        }
        if (!isolated) {
            setResult(unsupported)
            finish()
            return
        }
        val host = this
        WindowCompat.setDecorFitsSystemWindows(window, false)
        window.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
        val root = LinearLayout(host).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundColor(Color.rgb(11, 21, 48))
        }
        ViewCompat.setOnApplyWindowInsetsListener(root) { view, insets ->
            val types = WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.displayCutout() or WindowInsetsCompat.Type.ime()
            val safe = insets.getInsets(types)
            view.setPadding(safe.left, safe.top, safe.right, safe.bottom)
            insets
        }
        val web = WebView(host)
        browser = web
        web.isSaveEnabled = false
        web.settings.apply {
            javaScriptEnabled = true
            domStorageEnabled = true
            allowFileAccess = false
            allowContentAccess = false
            mixedContentMode = WebSettings.MIXED_CONTENT_NEVER_ALLOW
            cacheMode = WebSettings.LOAD_NO_CACHE
            builtInZoomControls = true
            displayZoomControls = false
            useWideViewPort = true
            loadWithOverviewMode = true
            // Desktop layout, keeping this WebView's own engine version.
            userAgentString = userAgentString.replace(Regex("\\(Linux;[^)]*\\)"), "(X11; Linux x86_64)")
                .replace(" Mobile ", " ")
        }
        val heading = TextView(host).apply {
            text = "夸克网盘 · 正在打开官网…"
            setTextColor(Color.WHITE)
            gravity = Gravity.CENTER
            minHeight = (44 * resources.displayMetrics.density).toInt()
        }
        web.webViewClient = object : WebViewClient() {
            override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean {
                val uri = request.url
                if (uri.scheme != "https") return true
                return request.isForMainFrame && !official(uri)
            }
            override fun onPageFinished(view: WebView, url: String) {
                val uri = Uri.parse(url)
                if (official(uri)) heading.text = "夸克网盘 · ${uri.host}"
            }
        }
        root.addView(heading)
        root.addView(web, LinearLayout.LayoutParams(-1, 0, 1f))
        root.addView(TextView(host).apply {
            text = "请在官网登录。确认后，NanPlayer 在本机保存登录状态，播放时会临时转存所选文件到你的网盘。"
            setTextColor(Color.WHITE)
            val pad = (12 * resources.displayMetrics.density).toInt()
            setPadding(pad, pad, pad, pad)
        })
        val actions = LinearLayout(host)
        actions.addView(Button(host).apply {
            text = "取消"
            setOnClickListener { finish() }
        })
        actions.addView(Button(host).apply {
            text = "授权 NanPlayer 并继续"
            setOnClickListener {
                val current = Uri.parse(web.url.orEmpty())
                val approved = if (official(current) && current.host == "pan.quark.cn") {
                    CookieManager.getInstance().getCookie("https://drive-pc.quark.cn/1/clouddrive/").orEmpty()
                } else ""
                if (approved.isBlank()) {
                    heading.text = "请先在夸克官网完成登录"
                } else {
                    setResult(RESULT_OK, Intent().putExtra("session", approved))
                    finish()
                }
            }
        }, LinearLayout.LayoutParams(0, -2, 1f))
        root.addView(actions, LinearLayout.LayoutParams(-1, (52 * resources.displayMetrics.density).toInt()))
        setContentView(root)
        timeout.postDelayed({
            if (!isFinishing) {
                setResult(timedOut)
                finish()
            }
        }, 290_000L)
        // Also discard data left by an interrupted or force-stopped sign-in.
        WebStorage.getInstance().deleteAllData()
        CookieManager.getInstance().removeAllCookies {
            if (!isFinishing && !isDestroyed) web.loadUrl(drive)
        }
    }

    override fun onDestroy() {
        timeout.removeCallbacksAndMessages(null)
        browser?.let { web ->
            (web.parent as? LinearLayout)?.removeView(web)
            web.stopLoading()
            web.clearCache(true)
            web.destroy()
            WebStorage.getInstance().deleteAllData()
            val jar = CookieManager.getInstance()
            jar.removeAllCookies { jar.flush() }
        }
        super.onDestroy()
    }

    private fun official(uri: Uri) = uri.scheme == "https" && uri.port in listOf(-1, 443) &&
        uri.userInfo == null && uri.host in setOf("pan.quark.cn", "passport.quark.cn")
}
