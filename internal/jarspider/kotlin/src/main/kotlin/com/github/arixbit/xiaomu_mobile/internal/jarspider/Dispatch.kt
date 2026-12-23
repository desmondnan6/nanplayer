package com.github.arixbit.xiaomu_mobile.internal.jarspider

import com.github.catvod.crawler.Spider
import com.google.gson.JsonObject
import com.google.gson.JsonParser
import java.io.InputStream
import java.util.Base64

internal fun dispatch(spider: Spider, method: String, raw: String): String {
    val args = JsonParser.parseString(raw.ifBlank { "{}" }).asJsonObject
    fun str(key: String, fallback: String = "") = args.get(key)?.asString ?: fallback
    fun strings(key: String) = args.get(key)?.takeUnless { it.isJsonNull }?.asJsonArray?.map { it.asString }.orEmpty()
    fun fields(key: String) = HashMap<String, String>().apply {
        args.get(key)?.takeUnless { it.isJsonNull }?.asJsonObject?.entrySet()?.forEach { put(it.key, it.value.asString) }
    }
    return when (method) {
        "home" -> spider.homeContent(args.get("filter")?.asBoolean ?: true)
        "homeVideo" -> spider.homeVideoContent()
        "category" -> spider.categoryContent(
            str("tid"), str("pg", "1"),
            args.get("filter")?.asBoolean ?: false, fields("extend")
        )
        "detail" -> spider.detailContent(strings("ids"))
        "search" -> search(spider, str("key"), args.get("quick")?.asBoolean ?: false,
            str("pg", "1"))
        "player" -> spider.playerContent(
            str("flag"), str("id"), strings("vipFlags")
        )
        "live" -> spider.liveContent(str("url"))
        "proxy" -> {
            val headers = fields("headers")
            val params = fields("params")
            proxyResponse(spider.proxy(params, headers))
        }
        else -> error("unknown spider method")
    }
}

internal fun search(spider: Spider, key: String, quick: Boolean, page: String): String {
    val paged = spider.javaClass.getMethod("searchContent", String::class.java,
        Boolean::class.javaPrimitiveType, String::class.java).declaringClass != Spider::class.java
    return when {
        paged -> spider.searchContent(key, quick, page)
        page == "1" -> spider.searchContent(key, quick)
        else -> "{\"list\":[]}"
    }
}

internal class BadProxy : Exception()

internal fun proxyResponse(parts: Array<out Any?>?): String {
    val rawBody = parts?.getOrNull(2)
    val stream = rawBody as? InputStream
    try {
        val status = parts?.getOrNull(0) as? Int ?: throw BadProxy()
        val mime = parts.getOrNull(1) as? String ?: throw BadProxy()
        if (status !in 200..599 || !safeValue(mime) || mime.length > 1024) throw BadProxy()
        if (stream == null && (rawBody != null ||
                status !in setOf(204, 301, 302, 303, 304, 307, 308))) throw BadProxy()
        val headers = JsonObject()
        var remaining = HEADER_LIMIT
        val extra = parts.getOrNull(3)
        if (extra != null) {
            if (extra !is Map<*, *>) throw BadProxy()
            for ((key, value) in extra) {
                if (key !is String || value !is String || key.isEmpty() ||
                    !key.all { c -> c in '!'..'~' && c.isLetterOrDigit() || c == '-' || c == '_' } ||
                    !safeValue(value)) throw BadProxy()
                remaining -= key.length + value.length + 4
                if (remaining < 0) throw TooLarge()
                headers.addProperty(key, value)
            }
        }
        val data = stream?.bounded(BODY_LIMIT) ?: ByteArray(0)
        return JsonObject().apply {
            addProperty("status", status)
            addProperty("mime", mime)
            add("headers", headers)
            addProperty("body", Base64.getEncoder().encodeToString(data))
        }.toString()
    } finally {
        runCatching { stream?.close() }
    }
}

private fun safeValue(s: String) = s.all { it in ' '..'~' }
