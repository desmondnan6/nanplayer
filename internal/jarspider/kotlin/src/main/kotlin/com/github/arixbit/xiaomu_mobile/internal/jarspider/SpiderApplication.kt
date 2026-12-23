package com.github.arixbit.xiaomu_mobile.internal.jarspider

import android.app.Application
import android.content.Context
import android.content.SharedPreferences
import java.io.File
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CopyOnWriteArraySet

internal const val PREFS_LIMIT: Long = 1L * MIB

// Isolated-process Application wrapper: keeps SharedPreferences in memory with a
// bounded total budget and avoids external storage IPC that fails under isolatedProcess.
internal class SpiderApplication @JvmOverloads constructor(
    base: Context,
    prefsLimit: Long = PREFS_LIMIT
) : Application() {
    private val store = MemoryPrefsStore(prefsLimit)

    init {
        attachBaseContext(base)
    }

    override fun getApplicationContext(): Context = this

    override fun getExternalFilesDir(type: String?): File? = null
    override fun getExternalFilesDirs(type: String?): Array<File> = emptyArray()
    override fun getExternalCacheDir(): File? = null
    override fun getExternalCacheDirs(): Array<File> = emptyArray()

    override fun getSharedPreferences(name: String?, mode: Int): SharedPreferences =
        store.get(name)

    override fun deleteSharedPreferences(name: String?): Boolean =
        store.delete(name)
}

internal class MemoryPrefsStore @JvmOverloads constructor(
    prefsLimit: Long = PREFS_LIMIT
) {
    private val budget = PrefsBudget(prefsLimit)
    private val prefs = HashMap<String, MemorySharedPreferences>()

    fun get(name: String?): SharedPreferences =
        synchronized(budget) {
            prefs.getOrPut(name ?: "") { MemorySharedPreferences(budget) }
        }

    fun delete(name: String?): Boolean =
        synchronized(budget) {
            val removed = prefs.remove(name ?: "") ?: return false
            removed.clearOnDelete()
            true
        }
}

private class PrefsBudget(val limit: Long) {
    var used: Long = 0L
}

private class MemorySharedPreferences(private val budget: PrefsBudget) : SharedPreferences {
    private val data = ConcurrentHashMap<String, Any>()
    private val listeners = CopyOnWriteArraySet<SharedPreferences.OnSharedPreferenceChangeListener>()
    private var deleted = false

    fun clearOnDelete() {
        deleted = true
        var freed = 0L
        for ((k, v) in data) freed += entryBytes(k, v)
        data.clear()
        budget.used = maxOf(0L, budget.used - freed)
    }

    override fun getAll(): MutableMap<String, *> {
        val copy = HashMap<String, Any?>(data.size)
        for ((key, value) in data) {
            copy[key] = if (value is Set<*>) HashSet(value) else value
        }
        return copy
    }

    override fun getString(key: String?, defValue: String?): String? {
        if (key == null) return defValue
        val value = data[key] ?: return defValue
        return value as String
    }

    override fun getStringSet(key: String?, defValues: MutableSet<String>?): MutableSet<String>? {
        if (key == null) return defValues
        val value = data[key] ?: return defValues
        @Suppress("UNCHECKED_CAST")
        return HashSet(value as Set<String>)
    }

    override fun getInt(key: String?, defValue: Int): Int {
        if (key == null) return defValue
        val value = data[key] ?: return defValue
        return value as Int
    }

    override fun getLong(key: String?, defValue: Long): Long {
        if (key == null) return defValue
        val value = data[key] ?: return defValue
        return value as Long
    }

    override fun getFloat(key: String?, defValue: Float): Float {
        if (key == null) return defValue
        val value = data[key] ?: return defValue
        return value as Float
    }

    override fun getBoolean(key: String?, defValue: Boolean): Boolean {
        if (key == null) return defValue
        val value = data[key] ?: return defValue
        return value as Boolean
    }

    override fun contains(key: String?): Boolean = key != null && data.containsKey(key)

    override fun edit(): SharedPreferences.Editor = MemoryEditor()

    override fun registerOnSharedPreferenceChangeListener(
        listener: SharedPreferences.OnSharedPreferenceChangeListener?
    ) {
        if (listener != null) listeners.add(listener)
    }

    override fun unregisterOnSharedPreferenceChangeListener(
        listener: SharedPreferences.OnSharedPreferenceChangeListener?
    ) {
        if (listener != null) listeners.remove(listener)
    }

    private fun entryBytes(key: String, value: Any): Long {
        val valueBytes = when (value) {
            is String -> value.length.toLong() * 2L
            is Set<*> -> {
                var sum = 0L
                for (item in value) {
                    val s = item as? String ?: continue
                    sum += s.length.toLong() * 2L
                }
                sum
            }
            else -> 8L
        }
        return key.length.toLong() * 2L + valueBytes
    }

    private inner class MemoryEditor : SharedPreferences.Editor {
        private val pending = LinkedHashMap<String, Any>()
        private var cleared = false

        @Synchronized
        override fun putString(key: String?, value: String?): SharedPreferences.Editor {
            if (key != null) pending[key] = value ?: REMOVED
            return this
        }

        @Synchronized
        override fun putStringSet(key: String?, values: MutableSet<String>?): SharedPreferences.Editor {
            if (key != null) {
                if (values == null) {
                    pending[key] = REMOVED
                } else {
                    val copy = HashSet<String>(values.size)
                    for (item in (values as Set<*>)) {
                        if (item is String) copy.add(item)
                    }
                    pending[key] = copy
                }
            }
            return this
        }

        @Synchronized
        override fun putInt(key: String?, value: Int): SharedPreferences.Editor {
            if (key != null) pending[key] = value
            return this
        }

        @Synchronized
        override fun putLong(key: String?, value: Long): SharedPreferences.Editor {
            if (key != null) pending[key] = value
            return this
        }

        @Synchronized
        override fun putFloat(key: String?, value: Float): SharedPreferences.Editor {
            if (key != null) pending[key] = value
            return this
        }

        @Synchronized
        override fun putBoolean(key: String?, value: Boolean): SharedPreferences.Editor {
            if (key != null) pending[key] = value
            return this
        }

        @Synchronized
        override fun remove(key: String?): SharedPreferences.Editor {
            if (key != null) pending[key] = REMOVED
            return this
        }

        @Synchronized
        override fun clear(): SharedPreferences.Editor {
            cleared = true
            return this
        }

        override fun commit(): Boolean {
            val ops: LinkedHashMap<String, Any>
            val clearAll: Boolean
            synchronized(this) {
                ops = LinkedHashMap(pending)
                clearAll = cleared
                pending.clear()
                cleared = false
            }
            val changed = LinkedHashSet<String>()
            synchronized(budget) {
                if (deleted) return false
                var freed = 0L
                if (clearAll) {
                    for ((k, v) in data) freed += entryBytes(k, v)
                } else {
                    for ((k, _) in ops) {
                        val existing = data[k]
                        if (existing != null) freed += entryBytes(k, existing)
                    }
                }
                var nextUsed = maxOf(0L, budget.used - freed)
                for ((k, v) in ops) {
                    if (v === REMOVED) continue
                    val size = entryBytes(k, v)
                    if (size < 0L || size > budget.limit - nextUsed) return false
                    nextUsed += size
                }
                if (clearAll) {
                    changed.addAll(data.keys)
                    data.clear()
                    for ((k, v) in ops) {
                        if (v !== REMOVED) {
                            data[k] = v
                            changed.add(k)
                        }
                    }
                } else {
                    for ((k, v) in ops) {
                        if (v === REMOVED) {
                            if (data.remove(k) != null) changed.add(k)
                        } else {
                            if (data.put(k, v) != v) changed.add(k)
                        }
                    }
                }
                budget.used = nextUsed
            }
            for (key in changed) {
                for (listener in listeners) {
                    listener.onSharedPreferenceChanged(this@MemorySharedPreferences, key)
                }
            }
            return true
        }

        override fun apply() {
            commit()
        }
    }

    private companion object {
        val REMOVED = Any()
    }
}
