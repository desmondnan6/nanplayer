package com.github.arixbit.xiaomu_mobile.internal.jarspider

import android.app.Service
import android.content.Context
import android.content.Intent
import android.os.Binder
import android.os.Build
import android.os.IBinder
import android.os.Parcel
import android.os.ParcelFileDescriptor
import android.os.Process
import android.system.ErrnoException
import android.system.Os
import android.system.OsConstants
import android.system.StructPollfd
import com.github.catvod.crawler.Spider
import com.github.catvod.net.OkHttp
import com.google.gson.JsonObject
import com.google.gson.JsonParser
import dalvik.system.InMemoryDexClassLoader
import okio.ByteString.Companion.toByteString
import java.io.DataInputStream
import java.io.OutputStream
import java.io.PrintStream
import java.lang.reflect.InvocationTargetException
import java.nio.ByteBuffer
import java.security.MessageDigest
import java.util.concurrent.atomic.AtomicBoolean
import java.util.zip.ZipInputStream
import kotlin.concurrent.thread

class SpiderService2 : SpiderService()
class SpiderService3 : SpiderService()
class SpiderService4 : SpiderService()

// One bootstrap per process. No MyGo Native.context or Go runtime in this process.
open class SpiderService : Service() {
    private companion object {
        val started = AtomicBoolean()
    }
    private val endpoint = object : Binder() {
        override fun onTransact(code: Int, data: Parcel, reply: Parcel?, flags: Int): Boolean {
            if (code != FIRST_CALL_TRANSACTION) return super.onTransact(code, data, reply, flags)
            if (getCallingUid() == Process.myUid() ||
                (Build.VERSION.SDK_INT >= 28 && !Process.isIsolated()) ||
                !started.compareAndSet(false, true)) return false

            val control = ParcelFileDescriptor.CREATOR.createFromParcel(data)
            val rpc = Channel(control)
            val http = Channel(ParcelFileDescriptor.CREATOR.createFromParcel(data))
            // POLLHUP/ERR is reported even with no requested events. This never
            // consumes RPC bytes and works when plugin code blocks the main looper
            // or never returns from init, a call or destroy.
            thread(name = "jar-lifetime") {
                val watch = arrayOf(StructPollfd().apply { fd = control.fileDescriptor })
                try {
                    while (true) {
                        try {
                            if (Os.poll(watch, -1) > 0) break
                        } catch (e: ErrnoException) {
                            if (e.errno != OsConstants.EINTR) break
                        }
                    }
                } finally {
                    terminate()
                }
            }
            thread(name = "jar-session") {
                try {
                    val sink = PrintStream(object : OutputStream() {
                        override fun write(b: Int) {}
                        override fun write(b: ByteArray, off: Int, len: Int) {}
                    })
                    System.setOut(sink)
                    System.setErr(sink)
                    Thread.setDefaultUncaughtExceptionHandler { _, _ -> }
                    OkHttp.attach(http)
                    installUrlStreamHandler(OkHttp::client, OkHttp::noRedirect)
                    serve(rpc)
                } catch (_: Throwable) {
                    // Never send plugin stack traces to Android's uncaught exception logger.
                } finally {
                    terminate()
                }
            }
            return true
        }
    }

    override fun onBind(intent: Intent): IBinder = endpoint

    override fun onDestroy() {
        super.onDestroy()
        if (started.get()) terminate()
    }

    private fun terminate() = Process.killProcess(Process.myPid())

    private fun serve(rpc: Channel) {
        var spider: Spider? = null
        while (true) {
            val op = rpc.input.text(16)
            val first = rpc.input.text(HEADER_LIMIT)
            val second = rpc.input.text(BODY_LIMIT)
            val bytes = try {
                val result = when (op) {
                    "create" -> {
                        check(spider == null)
                        spider = load(rpc.input, JsonParser.parseString(first).asJsonObject, second)
                        ""
                    }
                    "call" -> dispatch(checkNotNull(spider), first, second)
                    "destroy" -> {
                        spider?.destroy()
                        ""
                    }
                    else -> return
                }
                result.encodeToByteArray().also { if (it.size > RESULT_LIMIT) throw TooLarge() }
            } catch (e: Throwable) {
                rpc.output.writeInt(spiderErrorCode(e))
                if (op != "call") {
                    rpc.input.read() // Wait for peer close after it consumed the status.
                    return
                }
                continue
            }
            rpc.output.writeInt(0)
            rpc.output.frame(bytes, RESULT_LIMIT)
            if (op == "destroy") {
                rpc.input.read()
                return
            }
        }
    }

    private fun load(input: DataInputStream, spec: JsonObject, ext: String): Spider {
        val api = spec.get("api").asString
        require(api.isNotEmpty() && Character.isJavaIdentifierStart(api.first()) &&
            api.all(Character::isJavaIdentifierPart))
        val loader = try {
            val expected = input.text(64)
            val jar = input.frame(JAR_LIMIT)
            require(cacheKey(jar) == expected)
            val dex = extractDex(jar)
            if (Build.VERSION.SDK_INT >= 27) InMemoryDexClassLoader(dex, classLoader)
            else InMemoryDexClassLoader(dex.single(), classLoader)
        } catch (_: Exception) {
            throw InvalidDex()
        }
        Thread.currentThread().contextClassLoader = loader
        val appContext = SpiderApplication(applicationContext)
        val prefix = "com.github.catvod.spider."
        val init = try {
            loader.loadClass(prefix + "Init")
        } catch (_: ClassNotFoundException) {
            null
        }
        init?.methods?.firstOrNull {
            it.name == "init" && java.lang.reflect.Modifier.isStatic(it.modifiers) &&
                it.parameterTypes.contentEquals(arrayOf(Context::class.java))
        }?.invoke(null, appContext)

        val spider = loader.loadClass(prefix + api).asSubclass(Spider::class.java)
            .getDeclaredConstructor().newInstance()
        spider.siteKey = spec.get("key").asString
        try {
            spider.init(appContext, ext)
        } catch (e: Throwable) {
            runCatching { spider.destroy() }
            throw e
        }
        return spider
    }
}

private class InvalidDex : Exception()

internal const val NATIVE_LOAD_FAILED = 7

internal fun spiderErrorCode(error: Throwable): Int {
    var e = error
    // Only inspect known platform wrappers. Plugin subclasses can override getCause().
    for (depth in 0 until 4) {
        if (e.javaClass != InvocationTargetException::class.java &&
            e.javaClass != ExceptionInInitializerError::class.java) break
        e = e.cause ?: break
    }
    return when {
        e.javaClass == UnsatisfiedLinkError::class.java -> NATIVE_LOAD_FAILED
        e is ClassNotFoundException || e is LinkageError -> 1
        e is InvalidDex -> 2
        e is TooLarge -> 3
        e is BadProxy -> 4
        e is java.io.IOException -> 5
        else -> 6
    }
}

// Match jarRef.path in cache.go. Check the exact in-memory bytes before any
// plugin code runs, including if the file changed after Go verified it.
internal fun cacheKey(jar: ByteArray): String {
    val sha = MessageDigest.getInstance("SHA-256")
    val digest = sha.digest(jar).toByteString().hex()
    return sha.digest("jar:$digest".encodeToByteArray()).toByteString().hex()
}

// No path crosses the process boundary. Even on Android 14+ only read-only
// in-memory buffers are loaded, never a writable file or a native library.
internal fun extractDex(jar: ByteArray): Array<ByteBuffer> {
    val dex = sortedMapOf<Int, ByteBuffer>()
    var remaining = JAR_LIMIT
    ZipInputStream(jar.inputStream()).use { zip ->
        while (true) {
            val entry = zip.nextEntry ?: break
            val index = when {
                entry.name == "classes.dex" -> 1
                entry.name.startsWith("classes") && entry.name.endsWith(".dex") ->
                    entry.name.removePrefix("classes").removeSuffix(".dex").toIntOrNull()
                else -> null
            }
            val bytes = zip.bounded(remaining)
            remaining -= bytes.size
            if (index != null) {
                require(index in 1..64 && !dex.containsKey(index) && bytes.isNotEmpty())
                require(index != 1 || entry.name == "classes.dex")
                dex[index] = ByteBuffer.allocateDirect(bytes.size).apply { put(bytes); flip() }.asReadOnlyBuffer()
            }
        }
    }
    require(dex.containsKey(1))
    return dex.values.toTypedArray()
}
