package com.github.catvod.net

import com.github.arixbit.xiaomu_mobile.internal.jarspider.Channel
import com.github.arixbit.xiaomu_mobile.internal.jarspider.forward
import com.github.catvod.crawler.Spider
import okhttp3.FormBody
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.Interceptor
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response

// Host-provided CatVod helpers. Clients obtained through client()/noRedirect()
// use the isolated session's broker. A jar's own sockets have no INTERNET grant.
object OkHttp {
    private val jsonMediaType = "application/json; charset=utf-8".toMediaType()
    private lateinit var transport: OkHttpClient
    private lateinit var noRedirectTransport: OkHttpClient
    private var brokerInterceptors: Set<Interceptor> = emptySet()

    private class BrokerInterceptor(
        private val channel: Channel,
        private val followRedirects: Boolean
    ) : Interceptor {
        override fun intercept(chain: Interceptor.Chain): Response =
            forward(channel, chain.request(), followRedirects)
    }

    internal fun attach(channel: Channel) {
        val follow = BrokerInterceptor(channel, followRedirects = true)
        val noRedir = BrokerInterceptor(channel, followRedirects = false)
        transport = OkHttpClient.Builder().dns(Spider.safeDns())
            .addInterceptor(follow).build()
        noRedirectTransport = OkHttpClient.Builder().dns(Spider.safeDns())
            .followRedirects(false).followSslRedirects(false)
            .addInterceptor(noRedir).build()
        brokerInterceptors = setOf(follow, noRedir)
    }

    internal fun attachClients(client: OkHttpClient, noRedirectClient: OkHttpClient) {
        transport = client
        noRedirectTransport = noRedirectClient
        brokerInterceptors = (client.interceptors + noRedirectClient.interceptors).toSet()
    }

    @JvmStatic fun client(): OkHttpClient = transport

    @JvmStatic fun noRedirect(): OkHttpClient = noRedirectTransport

    @JvmStatic
    fun newCall(url: String): Response = newCall(client(), url, null)

    @JvmStatic
    fun newCall(url: String, headers: Map<String, String>?): Response =
        newCall(client(), url, headers)

    @JvmStatic
    fun newCall(client: OkHttpClient?, url: String): Response =
        newCall(client, url, null)

    @JvmStatic
    fun newCall(client: OkHttpClient?, url: String, headers: Map<String, String>?): Response {
        val targetClient = resolveClient(client)
        val request = Request.Builder().url(url).applyHeaders(headers).build()
        return targetClient.newCall(request).execute()
    }

    @JvmStatic
    fun newCall(url: String, params: Map<String, String>?, headers: Map<String, String>?): Response {
        val request = Request.Builder().url(url).post(buildForm(params)).applyHeaders(headers).build()
        return client().newCall(request).execute()
    }

    @JvmStatic
    fun string(url: String): String = string(url, null)

    @JvmStatic
    fun string(url: String, headers: Map<String, String>?): String =
        newCall(url, headers).use { it.body?.string().orEmpty() }

    @JvmStatic
    fun string(url: String, params: Map<String, String>?, headers: Map<String, String>?): String {
        val target = appendQuery(url, params)
        return string(target, headers)
    }

    @JvmStatic @JvmOverloads
    fun bytes(url: String, headers: Map<String, String>? = null): ByteArray =
        newCall(url, headers).use { it.body?.bytes() ?: ByteArray(0) }

    @JvmStatic @JvmOverloads
    fun post(url: String, params: Map<String, String>?, headers: Map<String, String>? = null): String =
        newCall(url, params, headers).use { it.body?.string().orEmpty() }

    @JvmStatic @JvmOverloads
    fun postJson(url: String, json: String?, headers: Map<String, String>? = null): String {
        val body = (json ?: "").toRequestBody(jsonMediaType)
        val request = Request.Builder().url(url).post(body).applyHeaders(headers).build()
        return client().newCall(request).execute().use { it.body?.string().orEmpty() }
    }

    @JvmStatic @JvmOverloads
    fun getLocation(url: String, headers: Map<String, String>? = null): String {
        newCall(noRedirect(), url, headers).use { response ->
            val location = response.header("Location") ?: return ""
            return response.request.url.resolve(location)?.toString() ?: location
        }
    }

    // Route any externally constructed or derived OkHttpClient through the isolated
    // broker while honoring its followRedirects && followSslRedirects policy and
    // preserving non-broker application interceptors.
    private fun resolveClient(client: OkHttpClient?): OkHttpClient {
        if (client == null || client === transport) return client()
        if (client === noRedirectTransport) return noRedirect()
        val base = if (client.followRedirects && client.followSslRedirects) client() else noRedirect()
        val userInterceptors = client.interceptors.filter {
            it !is BrokerInterceptor && it !in brokerInterceptors
        }
        if (userInterceptors.isEmpty()) return base
        return base.newBuilder().apply {
            interceptors().addAll(0, userInterceptors)
        }.build()
    }

    private fun buildForm(params: Map<String, String>?): FormBody {
        val form = FormBody.Builder()
        if (params != null) {
            for (entry in (params as Map<*, *>).entries) {
                val key = entry.key as? String ?: continue
                val value = entry.value as? String ?: continue
                form.add(key, value)
            }
        }
        return form.build()
    }

    private fun appendQuery(url: String, params: Map<String, String>?): String {
        if (params.isNullOrEmpty()) return url
        val builder = url.toHttpUrl().newBuilder()
        for (entry in (params as Map<*, *>).entries) {
            val key = entry.key as? String ?: continue
            val value = entry.value as? String ?: continue
            builder.addQueryParameter(key, value)
        }
        return builder.build().toString()
    }

    private fun Request.Builder.applyHeaders(headers: Map<String, String>?): Request.Builder {
        if (headers == null) return this
        for (entry in (headers as Map<*, *>).entries) {
            val key = entry.key as? String ?: continue
            val value = entry.value as? String ?: continue
            header(key, value)
        }
        return this
    }
}

internal fun attachOkHttpClients(client: OkHttpClient, noRedirectClient: OkHttpClient) {
    OkHttp.attachClients(client, noRedirectClient)
}
