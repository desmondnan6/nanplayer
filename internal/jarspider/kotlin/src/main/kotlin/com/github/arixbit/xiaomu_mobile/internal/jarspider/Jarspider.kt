package com.github.arixbit.xiaomu_mobile.internal.jarspider

import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.ServiceConnection
import android.os.Build
import android.os.IBinder
import android.os.Parcel
import android.os.ParcelFileDescriptor
import android.system.Os
import android.system.OsConstants
import dev.mygo.Native
import java.io.File
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CountDownLatch
import java.util.concurrent.ScheduledThreadPoolExecutor
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import kotlin.concurrent.thread

fun makeBridge(): Bridge = AndroidBridge()

private class AndroidBridge : Bridge {
    private val sessions = ConcurrentHashMap<String, Connection>()

    override fun create(jarPath: String, apiClass: String, ext: String): String {
        val context = Native.context.applicationContext
        val jar = try {
            val file = File(jarPath).canonicalFile
            require(file.parentFile?.name == "jars" && file.name.matches(Regex("[a-f0-9]{64}\\.jar")))
            require(listOf(context.filesDir, context.cacheDir).any {
                file.toPath().startsWith(it.canonicalFile.toPath())
            })
            require(file.isFile && file.length() in 1..JAR_LIMIT.toLong())
            file
        } catch (_: Exception) {
            error("无效的蜘蛛缓存文件或文件超过 64 MiB")
        }
        val handle = UUID.randomUUID().toString().replace("-", "")
        val connection = Connection(context) { sessions.remove(handle) }
        sessions[handle] = connection
        try {
            connection.start(handle, jar, apiClass, ext)
            return handle
        } catch (e: Exception) {
            connection.close()
            throw e
        }
    }

    override fun call(handle: String, method: String, argsJSON: String): String {
        val session = sessions[handle] ?: error("蜘蛛服务已断开")
        return session.exchange("call", method, argsJSON)
    }

    override fun destroy(handle: String) {
        val session = sessions.remove(handle) ?: return
        try {
            session.exchange("destroy", "", "")
        } finally {
            session.close()
        }
    }
}

private val deadlines = ScheduledThreadPoolExecutor(1).apply { removeOnCancelPolicy = true }
private val legacySlots = ConcurrentHashMap.newKeySet<Class<out SpiderService>>()
private val components = listOf(SpiderService::class.java, SpiderService2::class.java,
    SpiderService3::class.java, SpiderService4::class.java)

internal fun awaitConnection(ready: CountDownLatch, closed: AtomicBoolean, bind: () -> Boolean) {
    val connected = try {
        check(bind())
        ready.await(8, TimeUnit.SECONDS)
    } catch (_: InterruptedException) {
        Thread.currentThread().interrupt()
        error("蜘蛛初始化失败")
    } catch (_: Exception) {
        error("蜘蛛初始化失败")
    }
    // close() also releases ready. Only an expired wait is a deadline in worker.go.
    check(!closed.get()) { "蜘蛛隔离服务已断开" }
    check(connected) { "蜘蛛调用超时" }
}

private class Connection(private val context: Context, val detached: () -> Unit) : ServiceConnection {
    private val ready = CountDownLatch(1)
    private val closed = AtomicBoolean()
    private val network = NetworkBroker()
    private var slot: Class<out SpiderService>? = null
    private var binding = false
    private lateinit var rpc: Channel
    private lateinit var http: Channel

    fun start(handle: String, jar: File, spec: String, ext: String) {
        val started = android.os.SystemClock.elapsedRealtime()
        awaitConnection(ready, closed) { bind(handle) }
        exchange("create", spec, ext, jar, 30000 - (android.os.SystemClock.elapsedRealtime() - started))
    }

    @Synchronized
    private fun bind(handle: String): Boolean {
        binding = true
        return if (Build.VERSION.SDK_INT >= 29) {
            context.bindIsolatedService(Intent(context, SpiderService::class.java),
                Context.BIND_AUTO_CREATE, "s$handle", context.mainExecutor, this)
        } else {
            val component = components.first { legacySlots.add(it) }
            slot = component
            context.bindService(Intent(context, component), this, Context.BIND_AUTO_CREATE)
        }
    }

    @Synchronized
    override fun onServiceConnected(name: ComponentName, service: IBinder) {
        if (closed.get()) return
        if (ready.count == 0L || service is android.os.Binder) return close()
        val data = Parcel.obtain()
        try {
            val (local, peer) = ParcelFileDescriptor.createSocketPair()
            rpc = Channel(local)
            peer.use {
                val (client, server) = ParcelFileDescriptor.createSocketPair()
                http = Channel(client)
                server.use {
                    peer.writeToParcel(data, 0)
                    server.writeToParcel(data, 0)
                    check(service.transact(IBinder.FIRST_CALL_TRANSACTION, data, null, IBinder.FLAG_ONEWAY))
                }
            }
            thread(name = "jar-http") {
                try {
                    network.serve(http)
                } finally {
                    close()
                }
            }
            ready.countDown()
        } catch (_: Exception) {
            close()
        } finally {
            data.recycle()
        }
    }

    override fun onNullBinding(name: ComponentName) = close()
    override fun onServiceDisconnected(name: ComponentName) = close()
    override fun onBindingDied(name: ComponentName) = close()

    // Keep close independent of the I/O lock, including during a blocked write.
    private val calls = Any()
    fun exchange(
        op: String, first: String, second: String, jar: File? = null,
        timeoutMs: Long = if (op == "destroy") 3000 else 30000
    ): String = synchronized(calls) {
        check(!closed.get()) { "蜘蛛服务已断开" }
        val timedOut = AtomicBoolean()
        val timer = deadlines.schedule({
            timedOut.set(true)
            close()
        }, timeoutMs, TimeUnit.MILLISECONDS)
        val status: Int
        val result: String
        try {
            network.enabled = true
            with(rpc.output) {
                text(op, 16)
                text(first, HEADER_LIMIT)
                text(second, BODY_LIMIT)
                jar?.inputStream()?.use { file ->
                    val stat = Os.fstat(file.fd)
                    require(OsConstants.S_ISREG(stat.st_mode) && stat.st_mode and 0x1ff == OsConstants.S_IRUSR)
                    val size = stat.st_size
                    require(size in 1..JAR_LIMIT.toLong())
                    text(jar.nameWithoutExtension, 64)
                    writeInt(size.toInt())
                    check(file.copyTo(this) == size)
                }
            }
            status = rpc.input.readInt()
            result = if (status == 0) rpc.input.text(RESULT_LIMIT) else ""
        } catch (_: TooLarge) {
            close()
            error("蜘蛛调用数据过大")
        } catch (_: Exception) {
            close()
            error(if (timedOut.get()) "蜘蛛调用超时" else "蜘蛛隔离服务已断开")
        } finally {
            network.enabled = false
            timer.cancel(false)
        }
        // Never surface an error string supplied by a compromised service.
        when (status) {
            0 -> result
            1 -> error("蜘蛛类或依赖缺失")
            2 -> error("蜘蛛 JAR 无效或不支持此 DEX")
            3 -> error("蜘蛛响应过大，代理正文上限 8 MiB")
            4 -> error("蜘蛛代理响应格式错误")
            5 -> error("蜘蛛网络请求失败或被策略拒绝")
            NATIVE_LOAD_FAILED -> error("蜘蛛原生库加载失败")
            else -> error(if (op == "create") "蜘蛛初始化失败" else "蜘蛛调用失败")
        }
    }

    @Synchronized
    fun close() {
        if (!closed.compareAndSet(false, true)) return
        detached()
        ready.countDown()
        if (::rpc.isInitialized) runCatching { rpc.close() }
        if (::http.isInitialized) runCatching { http.close() }
        network.cancel()
        if (binding) runCatching { context.unbindService(this) }
        slot?.let { legacySlots.remove(it) }
    }
}
