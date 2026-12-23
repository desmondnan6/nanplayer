package com.github.catvod.crawler;

/** Spider messages, formatting arguments and exceptions can all contain credentials. */
public class SpiderDebug {
    public static void log(Throwable th) {}
    public static void log(String msg) {}
    public static void log(Object msg) {}
    public static void log(String tag, String msg) {}
    public static void log(String tag, String msg, Object... args) {}
}
