package com.github.arixbit.xiaomu_mobile.internal.jarspider

import okhttp3.Call
import okhttp3.ConnectionPool
import okhttp3.Dns
import okhttp3.Headers
import okhttp3.HttpUrl
import okhttp3.MediaType.Companion.toMediaTypeOrNull
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Buffer
import java.io.Closeable
import java.io.DataInputStream
import java.io.DataOutputStream
import java.io.IOException
import java.net.InetAddress
import java.net.Proxy
import java.net.NetworkInterface
import java.net.UnknownHostException
import java.util.concurrent.TimeUnit

internal const val POST_LIMIT = 2 * MIB

private fun encode(headers: Headers): String = buildString {
    for ((key, value) in headers) append(key).append(':').append(value).append('\n')
}

private fun decode(raw: String): Headers = Headers.Builder().apply {
    for (line in raw.lineSequence()) {
        if (line.isEmpty()) continue
        val i = line.indexOf(':')
        require(i > 0)
        add(line.substring(0, i), line.substring(i + 1))
    }
}.build()

private fun decodeResponseHeaders(raw: String): Headers = Headers.Builder().apply {
    for (line in raw.lineSequence()) {
        if (line.isEmpty()) continue
        val i = line.indexOf(':')
        require(i > 0)
        val value = line.substring(i + 1)
        require(value.all { it == '\t' || (it >= ' ' && it != '\u007f') })
        addUnsafeNonAscii(line.substring(0, i), value)
    }
}.build()

// Isolated side: a complete application interceptor. Never chain.proceed().
internal fun forward(
    channel: Channel, request: Request, followRedirects: Boolean = true
): Response = synchronized(channel) {
    exchange(channel.input, channel.output, channel, request, followRedirects)
}

@JvmOverloads
internal fun exchange(
    input: DataInputStream, output: DataOutputStream, channel: Closeable, request: Request,
    followRedirects: Boolean = true
): Response {
    val buffer = Buffer()
    val headers = request.headers.newBuilder()
    request.body?.let {
        it.contentType()?.let { type -> headers.set("Content-Type", type.toString()) }
        it.writeTo(buffer)
    }
    val url = request.url.toString()
    val fields = encode(headers.build())
    if (buffer.size > POST_LIMIT || url.toByteArray().size > HEADER_LIMIT ||
        fields.toByteArray().size > HEADER_LIMIT || request.method.length > 16) throw TooLarge()
    val code: Int
    val target: ByteArray
    val rawHeaders: ByteArray
    val body: ByteArray
    var complete = false
    try {
        with(output) {
            text(request.method, 16)
            text(url, HEADER_LIMIT)
            text(fields, HEADER_LIMIT)
            frame(buffer.readByteArray(), POST_LIMIT)
            writeBoolean(followRedirects)
        }
        code = input.readInt()
        // Error replies consist of the status alone.
        if (code == 0 || code == -1) {
            complete = true
            if (code == -1) throw TooLarge()
            throw IOException("spider network request rejected")
        }
        target = input.frame(HEADER_LIMIT)
        rawHeaders = input.frame(HEADER_LIMIT)
        body = input.frame(BODY_LIMIT)
        complete = true
    } finally {
        if (!complete) runCatching { channel.close() }
    }
    // Strict URL/header parsing may reject a response accepted by OkHttp.
    // Consume its entire bounded payload before parsing so the next call stays aligned.
    val effective = request.newBuilder().url(target.decodeToString()).build()
    val responseHeaders = decodeResponseHeaders(rawHeaders.decodeToString())
    return Response.Builder().request(effective).protocol(Protocol.HTTP_1_1)
        .code(code).message("").headers(responseHeaders)
        .body(body.toResponseBody(responseHeaders["Content-Type"]?.toMediaTypeOrNull())).build()
}

internal fun isPublic(address: InetAddress): Boolean {
    if (address.isAnyLocalAddress || address.isLoopbackAddress || address.isLinkLocalAddress ||
        address.isSiteLocalAddress || address.isMulticastAddress) return false
    val b = address.address.map { it.toInt() and 255 }
    // Only global IPv6 unicast. Exclude transition, documentation and special-use ranges.
    if (b.size == 16) return b[0] in 32..63 &&
        !(b[0] == 32 && (b[1] == 2 || b[1] == 1 && (b[2] < 2 || b[2] == 13 && b[3] == 184))) &&
        !(b[0] == 63 && b[1] == 255 && b[2] < 16)
    return b[0] in 1..223 && !(b[0] == 100 && b[1] in 64..127) &&
        !(b[0] == 192 && (b[1] == 0 || b[1] == 88 && b[2] == 99)) &&
        !(b[0] == 198 && (b[1] in 18..19 || b[1] == 51 && b[2] == 100)) &&
        !(b[0] == 203 && b[1] == 0 && b[2] == 113)
}

internal fun checkTarget(url: HttpUrl) {
    require(url.scheme == "http" || url.scheme == "https")
    val host = url.host.trimEnd('.')
    require(url.username.isEmpty() && url.password.isEmpty())
    require('.' in host || ':' in host)
    require(listOf("local", "localhost", "internal", "arpa", "lan").none { host.endsWith(".$it") })
    // OkHttp can bypass Dns for numeric literals. Check them before route selection.
    if (':' in host || host.all { it in '0'..'9' || it == '.' }) {
        require(remote(InetAddress.getByName(host)))
    }
}

private fun remote(address: InetAddress) =
    isPublic(address) && NetworkInterface.getByInetAddress(address) == null

private object PublicDns : Dns {
    override fun lookup(hostname: String): List<InetAddress> {
        val addresses = Dns.SYSTEM.lookup(hostname)
        if (addresses.isEmpty() || !addresses.all(::remote)) throw UnknownHostException()
        return addresses
    }
}

internal data class Reply(val code: Int, val headers: Headers, val body: ByteArray)

internal fun DataOutputStream.writeReply(target: String, reply: Reply) {
    // 0 and -1 are status-only IPC errors, never HTTP responses with frames.
    if (reply.code !in 200..599) {
        writeInt(0)
        return
    }
    val headers = encode(reply.headers)
    if (target.toByteArray().size > HEADER_LIMIT || headers.toByteArray().size > HEADER_LIMIT) {
        writeInt(-1)
        return
    }
    writeInt(reply.code)
    text(target, HEADER_LIMIT)
    text(headers, HEADER_LIMIT)
    frame(reply.body, BODY_LIMIT)
}

// Main process. All input is hostile, even if the SDK helper normally validates it.
internal class NetworkBroker(private val transport: ((Request) -> Reply)? = null) {
    private val client = OkHttpClient.Builder().proxy(Proxy.NO_PROXY).dns(PublicDns)
        .protocols(listOf(Protocol.HTTP_1_1)).connectionPool(ConnectionPool(0, 1, TimeUnit.SECONDS))
        .followRedirects(false).followSslRedirects(false)
        .retryOnConnectionFailure(false).callTimeout(15, TimeUnit.SECONDS).build()
    @Volatile var enabled = false
    @Volatile private var active: Call? = null
    @Volatile private var closed = false

    fun cancel() {
        closed = true
        active?.cancel()
    }

    fun serve(channel: Channel) {
        serve(channel.input, channel.output)
    }

    fun serve(input: DataInputStream, output: DataOutputStream) {
        try {
            while (!closed) {
                val method = input.text(16)
                if (!enabled) return
                val raw = input.text(HEADER_LIMIT)
                val fields = input.text(HEADER_LIMIT)
                val bytes = input.frame(POST_LIMIT)
                val followRedirects = input.readBoolean()
                val result = try {
                    fetch(method, raw.toHttpUrl(), decode(fields), bytes, followRedirects)
                } catch (_: TooLarge) {
                    output.writeInt(-1)
                    continue
                } catch (_: Exception) {
                    output.writeInt(0)
                    continue
                }
                val (target, reply) = result
                output.writeReply(target, reply)
            }
        } catch (_: Exception) {
            // Invalid frames and EOF end this session only.
        }
    }

    private fun fetch(
        method: String, url: HttpUrl, headers: Headers, bytes: ByteArray, followRedirects: Boolean
    ): Pair<String, Reply> {
        require(method in setOf("GET", "HEAD", "POST"))
        val safe = Headers.Builder()
        for ((name, value) in headers) {
            require(name.all { it.isLetterOrDigit() || it == '-' || it == '_' })
            if (name.lowercase() !in setOf("host", "connection", "content-length", "transfer-encoding",
                    "upgrade", "te", "trailer", "expect", "accept-encoding") &&
                !name.startsWith("proxy-", true)) safe.add(name, value)
        }
        var request = Request.Builder().url(url).headers(safe.build())
            .method(method, if (method == "POST") bytes.toRequestBody() else null).build()
        if (!followRedirects) {
            checkTarget(request.url)
            check(!closed && enabled)
            return request.url.toString() to execute(request)
        }
        repeat(6) {
            checkTarget(request.url)
            check(!closed && enabled)
            val reply = execute(request)
            val location = reply.headers["Location"]
            if (reply.code !in listOf(301, 302, 303, 307, 308) || location == null)
                return request.url.toString() to reply
            val next = requireNotNull(request.url.resolve(location))
            val builder = request.newBuilder().url(next)
            if (request.method == "POST" && reply.code !in listOf(307, 308))
                builder.get().removeHeader("Content-Type")
            if (next.host != request.url.host || next.port != request.url.port ||
                next.scheme != request.url.scheme) {
                require(reply.code !in listOf(307, 308) || request.method != "POST")
                builder.headers(Headers.Builder().apply {
                    for (name in listOf("Range", "If-Range", "User-Agent", "Accept"))
                        request.header(name)?.let { add(name, it) }
                }.build())
            }
            request = builder.build()
        }
        throw IOException()
    }

    private fun execute(request: Request): Reply {
        transport?.let {
            check(!closed && enabled)
            return it(request)
        }
        val call = client.newCall(request)
        active = call
        try {
            check(!closed && enabled)
            return call.execute().use {
                Reply(it.code, it.headers, it.body!!.byteStream().bounded(BODY_LIMIT))
            }
        } finally {
            active = null
        }
    }
}
