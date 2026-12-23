package com.github.arixbit.xiaomu_mobile.internal.jarspider

import android.os.ParcelFileDescriptor
import android.system.Os
import android.system.OsConstants
import java.io.ByteArrayOutputStream
import java.io.Closeable
import java.io.DataInputStream
import java.io.DataOutputStream
import java.io.FileInputStream
import java.io.FileOutputStream
import java.io.IOException
import java.io.InputStream

internal const val MIB = 1024 * 1024
internal const val BODY_LIMIT = 8 * MIB
internal const val JAR_LIMIT = 64 * MIB
internal const val RESULT_LIMIT = 12 * MIB // base64 plus JSON envelope
internal const val HEADER_LIMIT = 64 * 1024

internal class TooLarge : IOException()

internal fun InputStream.bounded(limit: Int): ByteArray {
    val bytes = ByteArrayOutputStream()
    val buf = ByteArray(8192)
    while (true) {
        val n = read(buf, 0, minOf(buf.size, limit - bytes.size() + 1))
        if (n == -1) return bytes.toByteArray()
        if (bytes.size() + n > limit) throw TooLarge()
        bytes.write(buf, 0, n)
    }
}

// Neither Binder nor Java object deserialization carries untrusted payloads.
internal fun DataInputStream.frame(limit: Int): ByteArray {
    val size = readInt()
    if (size !in 0..limit) throw TooLarge()
    return ByteArray(size).also { readFully(it) }
}

internal fun DataOutputStream.frame(value: ByteArray, limit: Int) {
    if (value.size > limit) throw TooLarge()
    writeInt(value.size)
    write(value)
}

internal fun DataInputStream.text(limit: Int) = frame(limit).decodeToString()
internal fun DataOutputStream.text(value: String, limit: Int) = frame(value.encodeToByteArray(), limit)

internal class Channel(private val fd: ParcelFileDescriptor) : Closeable {
    val input = DataInputStream(FileInputStream(fd.fileDescriptor))
    val output = DataOutputStream(FileOutputStream(fd.fileDescriptor))

    @Synchronized
    override fun close() {
        if (!fd.fileDescriptor.valid()) return
        // Wake readers and writers even if the peer is wedged.
        runCatching { Os.shutdown(fd.fileDescriptor, OsConstants.SHUT_RDWR) }
        fd.close()
    }
}
