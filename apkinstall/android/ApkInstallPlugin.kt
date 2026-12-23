package dev.mygo

import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.pm.PackageInstaller
import android.net.Uri
import android.os.Build
import android.provider.Settings
import org.json.JSONObject
import java.io.File

// Hands a downloaded APK to the system installer. The same package name
// and signing key make Android treat it as an update, so local data stays.
// A normal app cannot install silently: the system still asks the user.
class ApkInstallPlugin : MyGoPlugin {
    override fun call(method: String, args: JSONObject, reply: PluginReply) {
        when (method) {
            "install" -> install(args, reply)
            else -> reply.failure(PluginFailure("NoMethod", method))
        }
    }

    private fun install(args: JSONObject, reply: PluginReply) {
        val file = File(args.optString("path"))
        if (!file.isFile || file.length() < 4L) {
            reply.failure(PluginFailure("BadFile", "安装包不在"))
            return
        }
        askInstallPermission { granted ->
            if (!granted) {
                reply.failure(PluginFailure("NeedPermission", "请允许 NanPlayer 安装应用后再试"))
                return@askInstallPermission
            }
            Thread { commitInstall(file, reply) }.start()
        }
    }

    private fun askInstallPermission(done: (Boolean) -> Unit) {
        val ctx = PluginHost.context
        if (Build.VERSION.SDK_INT < 26 || ctx.packageManager.canRequestPackageInstalls()) {
            done(true)
            return
        }
        val intent = Intent(
            Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
            Uri.parse("package:" + ctx.packageName)
        )
        try {
            PluginHost.startForResult(intent) { _, _ ->
                done(ctx.packageManager.canRequestPackageInstalls())
            }
        } catch (e: Exception) {
            done(false)
        }
    }

    private fun commitInstall(file: File, reply: PluginReply) {
        val ctx = PluginHost.context
        var sessionId = -1
        try {
            val installer = ctx.packageManager.packageInstaller
            val params = PackageInstaller.SessionParams(PackageInstaller.SessionParams.MODE_FULL_INSTALL)
            params.setSize(file.length())
            sessionId = installer.createSession(params)
            installer.openSession(sessionId).use { session ->
                session.openWrite("base.apk", 0, file.length()).use { out ->
                    file.inputStream().use { input -> input.copyTo(out) }
                    session.fsync(out)
                }
                val callback = Intent(ctx, ApkInstallReceiver::class.java)
                var flags = PendingIntent.FLAG_UPDATE_CURRENT
                if (Build.VERSION.SDK_INT >= 31) {
                    flags = flags or PendingIntent.FLAG_MUTABLE
                }
                val pending = PendingIntent.getBroadcast(ctx, sessionId, callback, flags)
                session.commit(pending.intentSender)
            }
            reply.success(JSONObject().put("opened", true))
        } catch (e: Exception) {
            if (sessionId >= 0) {
                runCatching { ctx.packageManager.packageInstaller.abandonSession(sessionId) }
            }
            reply.failure(PluginFailure("Failed", "打不开系统安装"))
        }
    }
}

// Opens the system confirm screen once the install session is ready.
class ApkInstallReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.getIntExtra(PackageInstaller.EXTRA_STATUS, -1) != PackageInstaller.STATUS_PENDING_USER_ACTION) {
            return
        }
        val confirm = if (Build.VERSION.SDK_INT >= 33) {
            intent.getParcelableExtra(Intent.EXTRA_INTENT, Intent::class.java)
        } else {
            @Suppress("DEPRECATION")
            intent.getParcelableExtra(Intent.EXTRA_INTENT)
        } ?: return
        val activity = PluginHost.activity
        if (activity != null) {
            activity.startActivity(confirm)
            return
        }
        confirm.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        context.startActivity(confirm)
    }
}
