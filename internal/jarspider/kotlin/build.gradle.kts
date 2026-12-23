// The Kotlin of the native module jarspider: an Android library, which mygo
// build adds to the app's Gradle build. The build sets its SDK levels, Java
// and Kotlin, and its dependency on MyGo's host library (dev.mygo), which
// brings coroutines: add only what the implementation uses.
plugins {
    id("com.android.library")
    id("org.jetbrains.kotlin.android")
}

android {
    namespace = "com.github.arixbit.xiaomu_mobile.internal.jarspider"
    defaultConfig { consumerProguardFiles("consumer-rules.pro") }
}

dependencies {
    // Spider jars link against OkHttp, Gson and Jsoup at runtime (the
    // host provides them, as in TVBox). All Apache-2.0 / MIT.
    implementation("com.squareup.okhttp3:okhttp:4.12.0")
    implementation("com.google.code.gson:gson:2.15.0")
    implementation("org.jsoup:jsoup:1.24.1")
}
