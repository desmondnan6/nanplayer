package com.github.arixbit.xiaomu_mobile.internal.jarspider

import okhttp3.Call
import okhttp3.Headers
import okhttp3.MediaType.Companion.toMediaTypeOrNull
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.Closeable
import java.io.FileNotFoundException
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.net.HttpURLConnection
import java.net.InetAddress
import java.net.ProtocolException
import java.net.Proxy
import java.net.URL
import java.net.URLConnection
import java.net.URLStreamHandler
import java.net.URLStreamHandlerFactory
import java.security.cert.Certificate
import java.util.Collections
import java.util.Locale
import javax.net.ssl.HostnameVerifier
import javax.net.ssl.HttpsURLConnection
import javax.net.ssl.SSLSocketFactory

// Route HttpURLConnection / HttpsURLConnection (including Jsoup.connect) in the
// isolated spider process through the same broker-backed OkHttpClient instances.
internal fun installUrlStreamHandler(
    client: () -> OkHttpClient,
    noRedirectClient: () -> OkHttpClient
) {
    // Keep Jsoup on HttpURLConnection so it cannot bypass the URLStreamHandlerFactory
    // on JDK 11+ or future Android runtimes exposing java.net.http.HttpClient.
    runCatching { System.setProperty("jsoup.useHttpClient", "false") }
    runCatching {
        URL.setURLStreamHandlerFactory(brokerUrlStreamHandlerFactory(client, noRedirectClient))
    }
}

internal fun brokerUrlStreamHandlerFactory(
    client: () -> OkHttpClient,
    noRedirectClient: () -> OkHttpClient
): URLStreamHandlerFactory = URLStreamHandlerFactory { protocol ->
    when (protocol?.lowercase(Locale.ROOT)) {
        "http" -> BrokerStreamHandler(https = false, client, noRedirectClient)
        "https" -> BrokerStreamHandler(https = true, client, noRedirectClient)
        else -> null
    }
}

internal fun openBrokerConnection(
    url: URL,
    client: () -> OkHttpClient,
    noRedirectClient: () -> OkHttpClient
): HttpURLConnection = if (url.protocol.equals("https", ignoreCase = true)) {
    BrokerHttpsURLConnection(url, client, noRedirectClient)
} else {
    BrokerHttpURLConnection(url, client, noRedirectClient)
}

internal fun handlerHostAddress(handler: URLStreamHandler, url: URL): InetAddress? =
    (handler as BrokerStreamHandler).hostAddress(url)

private class BrokerStreamHandler(
    private val https: Boolean,
    private val client: () -> OkHttpClient,
    private val noRedirectClient: () -> OkHttpClient
) : URLStreamHandler() {
    override fun openConnection(u: URL): URLConnection =
        openBrokerConnection(u, client, noRedirectClient)

    override fun openConnection(u: URL, p: Proxy): URLConnection {
        if (p.type() != Proxy.Type.DIRECT) throw IOException("proxy not supported")
        return openBrokerConnection(u, client, noRedirectClient)
    }

    override fun getDefaultPort(): Int = if (https) 443 else 80

    // Never resolve DNS inside the isolated process during URL.equals/hashCode.
    override fun getHostAddress(u: URL): InetAddress? = null

    fun hostAddress(u: URL): InetAddress? = getHostAddress(u)
}

private class BoundedByteArrayOutputStream(private val limit: Int) : OutputStream() {
    val buffer = ByteArrayOutputStream()

    override fun write(b: Int) {
        if (1 > limit - buffer.size()) throw TooLarge()
        buffer.write(b)
    }

    override fun write(b: ByteArray, off: Int, len: Int) {
        if (off < 0 || len < 0 || off > b.size - len) throw IndexOutOfBoundsException()
        if (len == 0) return
        if (len > limit - buffer.size()) throw TooLarge()
        buffer.write(b, off, len)
    }
}

private class ResponseState(
    val code: Int,
    val message: String,
    val finalUrl: URL,
    val headers: Headers,
    val body: ByteArray
) {
    val statusLine: String = if (message.isEmpty()) "HTTP/1.1 $code" else "HTTP/1.1 $code $message"
    val headerMap: Map<String?, List<String>> = buildHeaderMap()

    private fun buildHeaderMap(): Map<String?, List<String>> {
        val grouped = LinkedHashMap<String?, MutableList<String>>()
        val canonicalNames = HashMap<String, String>()
        grouped[null] = mutableListOf(statusLine)
        for (i in 0 until headers.size) {
            val rawName = headers.name(i)
            val key = canonicalNames.getOrPut(rawName.lowercase(Locale.ROOT)) { rawName }
            grouped.getOrPut(key) { mutableListOf() }.add(headers.value(i))
        }
        val immutable = LinkedHashMap<String?, List<String>>(grouped.size)
        for ((k, v) in grouped) immutable[k] = Collections.unmodifiableList(v)
        return Collections.unmodifiableMap(immutable)
    }
}

private class BrokerConnectionCore(
    private val initialUrl: URL,
    private val client: () -> OkHttpClient,
    private val noRedirectClient: () -> OkHttpClient,
    private val methodProvider: () -> String,
    private val methodUpdater: (String) -> Unit,
    private val doOutputProvider: () -> Boolean,
    private val followRedirectsProvider: () -> Boolean,
    private val markConnected: () -> Unit,
    private val onResponse: (Int, String) -> Unit
) {
    private val executeLock = Any()
    private val lock = Any()
    private val requestHeaders = mutableListOf<Pair<String, String>>()
    private var outputStream: BoundedByteArrayOutputStream? = null
    private var executed = false
    private var disconnected = false
    private var activeCall: Call? = null
    private var state: ResponseState? = null
    private var failure: IOException? = null
    private var inputStream: InputStream? = null
    private var errorStream: InputStream? = null

    fun setRequestProperty(key: String?, value: String?) {
        if (key == null) throw NullPointerException("key is null")
        synchronized(lock) {
            if (executed) throw IllegalStateException("Already connected")
            requestHeaders.removeAll { it.first.equals(key, ignoreCase = true) }
            if (value != null) requestHeaders.add(key to value)
        }
    }

    fun addRequestProperty(key: String?, value: String?) {
        if (key == null) throw NullPointerException("key is null")
        synchronized(lock) {
            if (executed) throw IllegalStateException("Already connected")
            if (value != null) requestHeaders.add(key to value)
        }
    }

    fun getRequestProperty(key: String?): String? {
        if (key == null) return null
        synchronized(lock) {
            return requestHeaders.lastOrNull { it.first.equals(key, ignoreCase = true) }?.second
        }
    }

    fun getRequestProperties(): Map<String, List<String>> = synchronized(lock) {
        val grouped = LinkedHashMap<String, MutableList<String>>()
        val canonicalNames = HashMap<String, String>()
        for ((rawName, value) in requestHeaders) {
            val key = canonicalNames.getOrPut(rawName.lowercase(Locale.ROOT)) { rawName }
            grouped.getOrPut(key) { mutableListOf() }.add(value)
        }
        val immutable = LinkedHashMap<String, List<String>>(grouped.size)
        for ((k, v) in grouped) immutable[k] = Collections.unmodifiableList(v)
        Collections.unmodifiableMap(immutable)
    }

    fun connect() {
        // Defer the IPC request until a response method is called so Jsoup can write
        // to getOutputStream() after connect().
        synchronized(lock) {
            markConnected()
        }
    }

    fun disconnect() {
        val toCancel: Call?
        val streams = mutableListOf<Closeable>()
        synchronized(lock) {
            disconnected = true
            toCancel = activeCall
            activeCall = null
            inputStream?.let { streams.add(it) }
            errorStream?.let { streams.add(it) }
            outputStream?.let { streams.add(it) }
            inputStream = null
            errorStream = null
            outputStream = null
            state = null
        }
        toCancel?.cancel()
        for (stream in streams) runCatching { stream.close() }
    }

    fun getOutputStream(): OutputStream = synchronized(lock) {
        if (executed || disconnected) throw ProtocolException("Cannot write output after reading input")
        if (!doOutputProvider()) {
            throw ProtocolException("cannot write to a URLConnection if doOutput=false - call setDoOutput(true)")
        }
        if (methodProvider() == "GET") methodUpdater("POST")
        markConnected()
        outputStream ?: BoundedByteArrayOutputStream(POST_LIMIT).also { outputStream = it }
    }

    fun currentUrl(): URL = synchronized(lock) { state?.finalUrl ?: initialUrl }

    private fun execute(): ResponseState = synchronized(executeLock) {
        try {
            val call = synchronized(lock) {
                state?.let { return it }
                failure?.let { throw it }
                if (disconnected) throw IOException("connection disconnected")
                executed = true
                markConnected()
                val rawMethod = methodProvider()
                val method = if (doOutputProvider() && rawMethod == "GET") {
                    methodUpdater("POST")
                    "POST"
                } else {
                    rawMethod
                }
                val builder = Request.Builder().url(initialUrl)
                var contentTypeHeader: String? = null
                for ((k, v) in requestHeaders) {
                    builder.addHeader(k, v)
                    if (k.equals("Content-Type", ignoreCase = true)) contentTypeHeader = v
                }
                val contentType = contentTypeHeader?.toMediaTypeOrNull()
                val body = when {
                    method == "POST" -> (outputStream?.buffer?.toByteArray() ?: ByteArray(0)).toRequestBody(contentType)
                    outputStream != null && method != "GET" && method != "HEAD" ->
                        outputStream!!.buffer.toByteArray().toRequestBody(contentType)
                    else -> null
                }
                val request = builder.method(method, body).build()
                val okClient = if (followRedirectsProvider()) client() else noRedirectClient()
                okClient.newCall(request).also { activeCall = it }
            }
            val loaded = call.execute().use { resp ->
                ResponseState(
                    code = resp.code,
                    message = resp.message,
                    finalUrl = resp.request.url.toUrl(),
                    headers = resp.headers,
                    body = resp.body?.bytes() ?: ByteArray(0)
                )
            }
            synchronized(lock) {
                activeCall = null
                if (disconnected) throw IOException("connection disconnected")
                state = loaded
                onResponse(loaded.code, loaded.message)
                return loaded
            }
        } catch (e: IOException) {
            synchronized(lock) {
                activeCall = null
                if (failure == null) failure = e
            }
            throw e
        } catch (e: Exception) {
            val wrapped = IOException(e.message, e)
            synchronized(lock) {
                activeCall = null
                if (failure == null) failure = wrapped
            }
            throw wrapped
        }
    }

    private fun executeQuietly(): ResponseState? = try {
        execute()
    } catch (_: IOException) {
        null
    }

    fun getResponseCode(): Int = execute().code

    fun getResponseMessage(): String = execute().message

    fun getInputStream(): InputStream {
        val loaded = execute()
        if (loaded.code >= 400) {
            if (loaded.code == 404 || loaded.code == 410) {
                throw FileNotFoundException(loaded.finalUrl.toString())
            }
            throw IOException("HTTP error ${loaded.code}")
        }
        synchronized(lock) {
            if (disconnected) throw IOException("connection disconnected")
            return inputStream ?: ByteArrayInputStream(loaded.body).also { inputStream = it }
        }
    }

    // Per HttpURLConnection contract, never trigger a network request here; only
    // expose the error body after a response with status >= 400 has been received.
    fun getErrorStream(): InputStream? = synchronized(lock) {
        val loaded = state ?: return null
        if (loaded.code < 400) return null
        errorStream ?: ByteArrayInputStream(loaded.body).also { errorStream = it }
    }

    fun getHeaderFields(): Map<String?, List<String>> =
        executeQuietly()?.headerMap ?: emptyMap()

    fun getHeaderField(name: String?): String? {
        val loaded = executeQuietly() ?: return null
        return if (name == null) loaded.statusLine else loaded.headers[name]
    }

    fun getHeaderFieldKey(n: Int): String? {
        val loaded = executeQuietly() ?: return null
        if (n <= 0 || n > loaded.headers.size) return null
        return loaded.headers.name(n - 1)
    }

    fun getHeaderField(n: Int): String? {
        val loaded = executeQuietly() ?: return null
        if (n == 0) return loaded.statusLine
        if (n < 0 || n > loaded.headers.size) return null
        return loaded.headers.value(n - 1)
    }
}

private class BrokerHttpURLConnection(
    url: URL,
    client: () -> OkHttpClient,
    noRedirectClient: () -> OkHttpClient
) : HttpURLConnection(url) {
    private val core = BrokerConnectionCore(
        initialUrl = url,
        client = client,
        noRedirectClient = noRedirectClient,
        methodProvider = { method },
        methodUpdater = { method = it },
        doOutputProvider = { doOutput },
        followRedirectsProvider = { instanceFollowRedirects },
        markConnected = { connected = true },
        onResponse = { code, message ->
            responseCode = code
            responseMessage = message
        }
    )

    override fun connect() = core.connect()
    override fun disconnect() = core.disconnect()
    override fun usingProxy(): Boolean = false
    override fun getURL(): URL = core.currentUrl()
    override fun getOutputStream(): OutputStream = core.getOutputStream()
    override fun getInputStream(): InputStream = core.getInputStream()
    override fun getErrorStream(): InputStream? = core.getErrorStream()
    override fun getResponseCode(): Int = core.getResponseCode()
    override fun getResponseMessage(): String = core.getResponseMessage()
    override fun getHeaderFields(): Map<String?, List<String>> = core.getHeaderFields()
    override fun getHeaderField(name: String?): String? = core.getHeaderField(name)
    override fun getHeaderFieldKey(n: Int): String? = core.getHeaderFieldKey(n)
    override fun getHeaderField(n: Int): String? = core.getHeaderField(n)
    override fun setRequestProperty(key: String?, value: String?) = core.setRequestProperty(key, value)
    override fun addRequestProperty(key: String?, value: String?) = core.addRequestProperty(key, value)
    override fun getRequestProperty(key: String?): String? = core.getRequestProperty(key)
    override fun getRequestProperties(): Map<String, List<String>> = core.getRequestProperties()
}

private class BrokerHttpsURLConnection(
    url: URL,
    client: () -> OkHttpClient,
    noRedirectClient: () -> OkHttpClient
) : HttpsURLConnection(url) {
    private val core = BrokerConnectionCore(
        initialUrl = url,
        client = client,
        noRedirectClient = noRedirectClient,
        methodProvider = { method },
        methodUpdater = { method = it },
        doOutputProvider = { doOutput },
        followRedirectsProvider = { instanceFollowRedirects },
        markConnected = { connected = true },
        onResponse = { code, message ->
            responseCode = code
            responseMessage = message
        }
    )

    override fun connect() = core.connect()
    override fun disconnect() = core.disconnect()
    override fun usingProxy(): Boolean = false
    override fun getURL(): URL = core.currentUrl()
    override fun getOutputStream(): OutputStream = core.getOutputStream()
    override fun getInputStream(): InputStream = core.getInputStream()
    override fun getErrorStream(): InputStream? = core.getErrorStream()
    override fun getResponseCode(): Int = core.getResponseCode()
    override fun getResponseMessage(): String = core.getResponseMessage()
    override fun getHeaderFields(): Map<String?, List<String>> = core.getHeaderFields()
    override fun getHeaderField(name: String?): String? = core.getHeaderField(name)
    override fun getHeaderFieldKey(n: Int): String? = core.getHeaderFieldKey(n)
    override fun getHeaderField(n: Int): String? = core.getHeaderField(n)
    override fun setRequestProperty(key: String?, value: String?) = core.setRequestProperty(key, value)
    override fun addRequestProperty(key: String?, value: String?) = core.addRequestProperty(key, value)
    override fun getRequestProperty(key: String?): String? = core.getRequestProperty(key)
    override fun getRequestProperties(): Map<String, List<String>> = core.getRequestProperties()

    // Never allow spider code to weaken TLS verification in the host broker.
    override fun setSSLSocketFactory(sf: SSLSocketFactory?) {}
    override fun setHostnameVerifier(v: HostnameVerifier?) {}
    override fun getCipherSuite(): String = ""
    override fun getLocalCertificates(): Array<Certificate>? = null
    override fun getServerCertificates(): Array<Certificate> = emptyArray()
}
