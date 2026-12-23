package com.github.arixbit.xiaomu_mobile.internal.jarspider;

import android.app.Application;
import android.content.Context;
import android.content.SharedPreferences;
import com.github.catvod.crawler.Spider;
import com.github.catvod.crawler.SpiderNull;
import com.github.catvod.net.OkHttp;
import com.github.catvod.net.OkHttpKt;
import com.google.gson.JsonParser;
import okhttp3.Headers;
import okhttp3.HttpUrl;
import okhttp3.MediaType;
import okhttp3.OkHttpClient;
import okhttp3.Protocol;
import okhttp3.Request;
import okhttp3.Response;
import okhttp3.ResponseBody;
import okio.Buffer;

import java.io.*;
import java.lang.reflect.InvocationTargetException;
import java.lang.reflect.Modifier;
import java.net.HttpURLConnection;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.net.Proxy;
import java.net.URL;
import java.net.URLStreamHandler;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Base64;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicReference;
import java.util.zip.ZipEntry;
import java.util.zip.ZipOutputStream;
import javax.net.ssl.HttpsURLConnection;

// Standalone JVM checks with the release AAR classes, SDK stubs and module dependencies.
// No Android runtime, fixture dex, live server or external network needed.
public final class HostChecks {
    interface Operation { void run() throws Exception; }

    static void rejects(Class<?> expected, Operation op) throws Exception {
        try {
            op.run();
        } catch (Exception e) {
            if (expected.isInstance(e)) return;
            throw e;
        }
        throw new AssertionError("Expected rejection: " + expected);
    }

    static void check(boolean ok) {
        if (!ok) throw new AssertionError();
    }

    public static void failingInit() {
        throw new UnsatisfiedLinkError("fixture");
    }

    static void bridgeErrors() throws Exception {
        try {
            HostChecks.class.getMethod("failingInit").invoke(null);
            throw new AssertionError("expected reflected failure");
        } catch (InvocationTargetException e) {
            check(SpiderServiceKt.spiderErrorCode(e) == 7);
        }
        var nativeError = new UnsatisfiedLinkError("fixture");
        check(SpiderServiceKt.spiderErrorCode(nativeError) == 7);
        check(SpiderServiceKt.spiderErrorCode(new InvocationTargetException(
                new ExceptionInInitializerError(nativeError))) == 7);
        check(SpiderServiceKt.spiderErrorCode(new InvocationTargetException(new ClassNotFoundException())) == 1);
        check(SpiderServiceKt.spiderErrorCode(new InvocationTargetException(new NoSuchMethodError())) == 1);
        check(SpiderServiceKt.spiderErrorCode(new InvocationTargetException(new NoClassDefFoundError())) == 1);
        check(SpiderServiceKt.spiderErrorCode(new IOException()) == 5);
        check(SpiderServiceKt.spiderErrorCode(new InvocationTargetException(
                new RuntimeException("UnsatisfiedLinkError", nativeError))) == 6);
        check(SpiderServiceKt.spiderErrorCode(new InvocationTargetException(null) {
            public Throwable getCause() { throw new AssertionError("custom accessor"); }
            public String getMessage() { throw new AssertionError("private message"); }
        }) == 6);
        Throwable deep = nativeError;
        for (int i = 0; i < 10; i++) deep = new InvocationTargetException(deep);
        check(SpiderServiceKt.spiderErrorCode(deep) == 6);
    }

    static void hostNetworkAbi() throws Exception {
        var dns = Spider.class.getMethod("safeDns");
        var client = Spider.class.getMethod("client");
        check(Modifier.isStatic(dns.getModifiers()) && dns.getReturnType() == okhttp3.Dns.class);
        check(Modifier.isStatic(client.getModifiers()) && client.getReturnType() == okhttp3.OkHttpClient.class);
        var resolver = (okhttp3.Dns) dns.invoke(null);
        check(resolver != okhttp3.Dns.SYSTEM);
        for (var host : new String[]{"127.0.0.1", "::1", "10.0.0.1", "example.com"}) {
            rejects(java.net.UnknownHostException.class, () -> resolver.lookup(host));
        }
    }

    static void dispatch() throws Exception {
        var old = new Spider() {
            public String homeVideoContent() { return "raw"; }
            public String searchContent(String key, boolean quick) { return key + quick; }
            public Object[] proxy(Map<String, String> params) {
                check("part".equals(params.get("do")));
                check("bytes=0-1".equals(params.get("Range")));
                return new Object[]{206, "video/mp4", new ByteArrayInputStream(new byte[]{-1, 0}),
                        Map.of("Content-Range", "bytes 0-1/3")};
            }
        };
        check(DispatchKt.dispatch(old, "homeVideo", "{}").equals("raw"));
        check(DispatchKt.dispatch(old, "search", "{\"key\":\"x\",\"quick\":true}").equals("xtrue"));
        check(DispatchKt.dispatch(old, "search", "{\"pg\":\"2\"}").equals("{\"list\":[]}"));
        var modern = new Spider() {
            public String searchContent(String key, boolean quick, String page) { return page; }
        };
        check(DispatchKt.dispatch(modern, "search", "{\"pg\":\"7\"}").equals("7"));
        var proxy = JsonParser.parseString(DispatchKt.dispatch(old, "proxy",
                "{\"params\":{\"do\":\"part\"},\"headers\":{\"Range\":\"bytes=0-1\"}}")).getAsJsonObject();
        check(proxy.get("status").getAsInt() == 206 && proxy.get("mime").getAsString().equals("video/mp4"));
        check(proxy.get("body").getAsString().equals("/wA="));
        check(proxy.getAsJsonObject("headers").get("Content-Range").getAsString().equals("bytes 0-1/3"));

        var bytes = new byte[WireKt.BODY_LIMIT];
        Arrays.fill(bytes, (byte) 255);
        var large = DispatchKt.proxyResponse(new Object[]{200, "", new ByteArrayInputStream(bytes)});
        check(large.length() <= WireKt.RESULT_LIMIT);
        check(Base64.getDecoder().decode(JsonParser.parseString(large).getAsJsonObject()
                .get("body").getAsString()).length == bytes.length);
        var oversized = new ByteArrayInputStream(new byte[bytes.length + 1]) {
            boolean closed;
            public void close() { closed = true; }
        };
        rejects(TooLarge.class, () -> DispatchKt.proxyResponse(new Object[]{200, "", oversized}));
        check(oversized.closed);
        rejects(BadProxy.class, () -> DispatchKt.proxyResponse(
                new Object[]{200, "bad\r\n", new ByteArrayInputStream(bytes)}));
        var redir = JsonParser.parseString(DispatchKt.proxyResponse(
                new Object[]{302, "text/plain", null, Map.of("Location", "https://example.com/media.mp4")})).getAsJsonObject();
        check(redir.get("status").getAsInt() == 302 && redir.get("body").getAsString().isEmpty());
        check("https://example.com/media.mp4".equals(redir.getAsJsonObject("headers").get("Location").getAsString()));
        rejects(BadProxy.class, () -> DispatchKt.proxyResponse(new Object[]{200, "text/plain", null}));
    }

    static void network() throws Exception {
        for (var ip : new String[]{"0.0.0.0", "127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.0.1",
                "100.64.1.1", "169.254.169.254", "198.18.0.1", "224.0.0.1", "::1", "fe80::1",
                "fc00::1", "::ffff:127.0.0.1", "64:ff9b::a00:1", "2002:7f00:1::1"}) {
            check(!NetworkKt.isPublic(InetAddress.getByName(ip)));
        }
        NetworkKt.checkTarget(HttpUrl.get("https://example.com/"));
        NetworkKt.checkTarget(HttpUrl.get("http://example.com/"));
        NetworkKt.checkTarget(HttpUrl.get("http://1.1.1.1/"));
        for (var host : new String[]{"localhost", "device.local", "127.0.0.1", "[::1]", "user@example.com"}) {
            rejects(IllegalArgumentException.class, () -> NetworkKt.checkTarget(HttpUrl.get("https://" + host)));
            rejects(IllegalArgumentException.class, () -> NetworkKt.checkTarget(HttpUrl.get("http://" + host)));
        }
        var origin = HttpUrl.get("https://example.com/");
        NetworkKt.checkTarget(origin.resolve("http://example.com/next"));
        rejects(IllegalArgumentException.class, () -> NetworkKt.checkTarget(origin.resolve("//127.0.0.1/next")));
        rejects(IllegalArgumentException.class, () -> NetworkKt.checkTarget(HttpUrl.get("http://10.1.2.3/")));
        rejects(IllegalArgumentException.class, () -> NetworkKt.checkTarget(HttpUrl.get("http://169.254.169.254/")));
    }

    static void consecutiveRequests() throws Exception {
        var replies = new ByteArrayOutputStream();
        var out = new DataOutputStream(replies);
        out.writeInt(200);
        WireKt.text(out, "https://example.com/nonascii", WireKt.HEADER_LIMIT);
        WireKt.text(out, "Content-Disposition:attachment; filename=影片.mp4\n", WireKt.HEADER_LIMIT);
        WireKt.frame(out, new byte[]{1, 2, 3, 4}, WireKt.BODY_LIMIT);
        out.writeInt(200);
        WireKt.text(out, "https://example.com/first", WireKt.HEADER_LIMIT);
        WireKt.text(out, "X-Bad:\u0007control\n", WireKt.HEADER_LIMIT);
        WireKt.frame(out, new byte[]{1, 2, 3, 4}, WireKt.BODY_LIMIT);
        out.writeInt(206);
        WireKt.text(out, "https://example.com/second", WireKt.HEADER_LIMIT);
        WireKt.text(out, "Content-Type:video/mp4\n", WireKt.HEADER_LIMIT);
        WireKt.frame(out, new byte[]{5, 6}, WireKt.BODY_LIMIT);
        out.writeInt(0);
        out.writeInt(-1);

        var input = new DataInputStream(new ByteArrayInputStream(replies.toByteArray()));
        var output = new DataOutputStream(OutputStream.nullOutputStream());
        var closed = new AtomicBoolean();
        Closeable channel = () -> closed.set(true);
        var nonAscii = new okhttp3.Request.Builder().url("https://example.com/nonascii").build();
        var first = new okhttp3.Request.Builder().url("https://example.com/first").build();
        var second = first.newBuilder().url("https://example.com/second").build();
        try (var response = NetworkKt.exchange(input, output, channel, nonAscii)) {
            check(response.code() == 200);
            check("attachment; filename=影片.mp4".equals(response.header("Content-Disposition")));
            check(Arrays.equals(response.body().bytes(), new byte[]{1, 2, 3, 4}));
        }
        check(!closed.get());
        rejects(IllegalArgumentException.class, () -> NetworkKt.exchange(input, output, channel, first));
        check(!closed.get());
        try (var response = NetworkKt.exchange(input, output, channel, second)) {
            check(response.code() == 206 && response.request().url().equals(second.url()));
            check("video/mp4".equals(response.header("Content-Type")));
            check(Arrays.equals(response.body().bytes(), new byte[]{5, 6}));
        }
        rejects(IOException.class, () -> NetworkKt.exchange(input, output, channel, first));
        rejects(TooLarge.class, () -> NetworkKt.exchange(input, output, channel, first));
        check(input.available() == 0 && !closed.get());

        var incomplete = new ByteArrayOutputStream();
        var partial = new DataOutputStream(incomplete);
        partial.writeInt(200);
        WireKt.text(partial, first.url().toString(), WireKt.HEADER_LIMIT);
        WireKt.text(partial, "", WireKt.HEADER_LIMIT);
        partial.writeInt(2);
        partial.writeByte(1);
        var broken = new DataInputStream(new ByteArrayInputStream(incomplete.toByteArray()));
        rejects(EOFException.class, () -> NetworkKt.exchange(broken, output, channel, first));
        check(closed.get());
    }

    static void invalidUpstreamStatus() throws Exception {
        var headers = new okhttp3.Headers.Builder().add("Content-Type", "video/mp4").build();
        var request = new okhttp3.Request.Builder().url("https://example.com/next").build();
        for (int code : new int[]{0, -1, 199, 600}) {
            var replies = new ByteArrayOutputStream();
            var out = new DataOutputStream(replies);
            NetworkKt.writeReply(out, "https://example.com/invalid", new Reply(code, headers, new byte[]{9}));
            NetworkKt.writeReply(out, request.url().toString(), new Reply(200, headers, new byte[]{1, 2}));
            var in = new DataInputStream(new ByteArrayInputStream(replies.toByteArray()));
            var sink = new DataOutputStream(OutputStream.nullOutputStream());
            var closed = new AtomicBoolean();
            Closeable channel = () -> closed.set(true);
            try {
                NetworkKt.exchange(in, sink, channel, request);
                throw new AssertionError("accepted invalid status");
            } catch (Exception e) {
                check("spider network request rejected".equals(e.getMessage()));
            }
            try (var response = NetworkKt.exchange(in, sink, channel, request)) {
                check(response.code() == 200 && Arrays.equals(response.body().bytes(), new byte[]{1, 2}));
            }
            check(in.available() == 0 && !closed.get());
        }
    }

    static void bindingError(String expected, Operation op) throws Exception {
        try {
            op.run();
            throw new AssertionError("expected binding error");
        } catch (IllegalStateException e) {
            if (!expected.equals(e.getMessage())) throw new AssertionError(e.getMessage());
        }
    }

    static void binding() throws Exception {
        var ready = new CountDownLatch(0);
        var open = new AtomicBoolean(false);
        JarspiderKt.awaitConnection(ready, open, () -> true);
        bindingError("蜘蛛初始化失败", () -> JarspiderKt.awaitConnection(ready, open, () -> false));
        bindingError("蜘蛛初始化失败", () -> JarspiderKt.awaitConnection(ready, open,
                () -> { throw new SecurityException(); }));
        bindingError("蜘蛛隔离服务已断开", () ->
                JarspiderKt.awaitConnection(ready, new AtomicBoolean(true), () -> true));
        var expired = new CountDownLatch(1) {
            public boolean await(long timeout, TimeUnit unit) { return false; }
        };
        bindingError("蜘蛛调用超时", () -> JarspiderKt.awaitConnection(expired, open, () -> true));
    }

    static byte[] archive(String... names) throws Exception {
        var bytes = new ByteArrayOutputStream();
        try (var zip = new ZipOutputStream(bytes)) {
            for (var name : names) {
                zip.putNextEntry(new ZipEntry(name));
                zip.write(name.length());
                zip.closeEntry();
            }
        }
        return bytes.toByteArray();
    }

    static void followRedirectsProtocol() throws Exception {
        // Wire format: default 4-arg exchange writes followRedirects=true, 5-arg writes false.
        var sent = new ByteArrayOutputStream();
        var replies = new ByteArrayOutputStream();
        var replyOut = new DataOutputStream(replies);
        var okHeaders = new Headers.Builder().add("Content-Type", "text/plain").build();
        NetworkKt.writeReply(replyOut, "https://example.com/a", new Reply(200, okHeaders, "ok".getBytes(StandardCharsets.UTF_8)));
        NetworkKt.writeReply(replyOut, "https://example.com/b", new Reply(302,
                new Headers.Builder().add("Location", "/next").build(), new byte[0]));
        var in = new DataInputStream(new ByteArrayInputStream(replies.toByteArray()));
        var out = new DataOutputStream(sent);
        Closeable noop = () -> {};
        var reqA = new Request.Builder().url("https://example.com/a").build();
        var reqB = new Request.Builder().url("https://example.com/b").build();
        try (var r1 = NetworkKt.exchange(in, out, noop, reqA)) {
            check(r1.code() == 200);
        }
        try (var r2 = NetworkKt.exchange(in, out, noop, reqB, false)) {
            check(r2.code() == 302 && "/next".equals(r2.header("Location")));
        }
        var wireIn = new DataInputStream(new ByteArrayInputStream(sent.toByteArray()));
        check("GET".equals(WireKt.text(wireIn, 16)));
        check("https://example.com/a".equals(WireKt.text(wireIn, WireKt.HEADER_LIMIT)));
        WireKt.text(wireIn, WireKt.HEADER_LIMIT);
        WireKt.frame(wireIn, NetworkKt.POST_LIMIT);
        check(wireIn.readBoolean());
        check("GET".equals(WireKt.text(wireIn, 16)));
        check("https://example.com/b".equals(WireKt.text(wireIn, WireKt.HEADER_LIMIT)));
        WireKt.text(wireIn, WireKt.HEADER_LIMIT);
        WireKt.frame(wireIn, NetworkKt.POST_LIMIT);
        check(!wireIn.readBoolean());
        check(wireIn.available() == 0);

        // End-to-end IPC pipe with NetworkBroker.serve: followRedirects=false vs true + security checks.
        var calls = new ArrayList<Request>();
        var broker = new NetworkBroker(req -> {
            calls.add(req);
            if ("https://example.com/redirect".equals(req.url().toString())) {
                return new Reply(302, new Headers.Builder()
                        .add("Location", "https://cdn.example.com/final").build(), new byte[0]);
            }
            if ("https://example.com/down".equals(req.url().toString())) {
                return new Reply(302, new Headers.Builder()
                        .add("Location", "http://cdn.example.com/final").build(), new byte[0]);
            }
            if ("https://example.com/keepost".equals(req.url().toString())) {
                return new Reply(307, new Headers.Builder()
                        .add("Location", "http://cdn.example.com/final").build(), new byte[0]);
            }
            return new Reply(200, new Headers.Builder().add("Content-Type", "text/plain").build(),
                    "arrived".getBytes(StandardCharsets.UTF_8));
        });
        broker.setEnabled(true);
        var c2sIn = new PipedInputStream(65536);
        var c2sOut = new PipedOutputStream(c2sIn);
        var s2cIn = new PipedInputStream(65536);
        var s2cOut = new PipedOutputStream(s2cIn);
        var serverThread = new Thread(() -> broker.serve(new DataInputStream(c2sIn), new DataOutputStream(s2cOut)));
        serverThread.start();
        var clientIn = new DataInputStream(s2cIn);
        var clientOut = new DataOutputStream(c2sOut);
        try {
            var redirReq = new Request.Builder().url("https://example.com/redirect")
                    .header("Authorization", "Bearer secret")
                    .header("User-Agent", "TestUA").build();
            try (var r = NetworkKt.exchange(clientIn, clientOut, noop, redirReq, false)) {
                check(r.code() == 302);
                check("https://example.com/redirect".equals(r.request().url().toString()));
                check("https://cdn.example.com/final".equals(r.header("Location")));
                check(calls.size() == 1);
            }
            calls.clear();
            try (var r = NetworkKt.exchange(clientIn, clientOut, noop, redirReq, true)) {
                check(r.code() == 200);
                check("https://cdn.example.com/final".equals(r.request().url().toString()));
                check("arrived".equals(r.body().string()));
                check(calls.size() == 2);
                check(calls.get(1).header("Authorization") == null);
                check("TestUA".equals(calls.get(1).header("User-Agent")));
            }
            calls.clear();
            var down = new Request.Builder().url("https://example.com/down")
                    .header("Authorization", "Bearer secret")
                    .header("Cookie", "sid=1")
                    .header("Referer", "https://example.com/watch")
                    .header("User-Agent", "TestUA").build();
            try (var r = NetworkKt.exchange(clientIn, clientOut, noop, down, true)) {
                check(r.code() == 200);
                check("http://cdn.example.com/final".equals(r.request().url().toString()));
                check(calls.size() == 2);
                check(calls.get(1).header("Authorization") == null);
                check(calls.get(1).header("Cookie") == null);
                check(calls.get(1).header("Referer") == null);
                check("TestUA".equals(calls.get(1).header("User-Agent")));
            }
            calls.clear();
            var post = new Request.Builder().url("https://example.com/keepost")
                    .post(okhttp3.RequestBody.create("secret", MediaType.get("text/plain"))).build();
            rejects(IOException.class, () -> NetworkKt.exchange(clientIn, clientOut, noop, post, true));
            check(calls.size() == 1);

            // Public cleartext is allowed. Private cleartext and other methods stay rejected.
            calls.clear();
            var httpReq = new Request.Builder().url("http://example.com/plain").build();
            try (var r = NetworkKt.exchange(clientIn, clientOut, noop, httpReq, false)) {
                check(r.code() == 200);
                check("http://example.com/plain".equals(r.request().url().toString()));
                check(calls.size() == 1);
            }
            var privateReq = new Request.Builder().url("http://127.0.0.1/secret").build();
            rejects(IOException.class, () -> NetworkKt.exchange(clientIn, clientOut, noop, privateReq, false));
            var putReq = new Request.Builder().url("https://example.com/put")
                    .put(okhttp3.RequestBody.create("x", MediaType.get("text/plain"))).build();
            rejects(IOException.class, () -> NetworkKt.exchange(clientIn, clientOut, noop, putReq, false));
        } finally {
            broker.cancel();
            c2sOut.close();
            serverThread.join(5000);
            check(!serverThread.isAlive());
        }
    }

    static OkHttpClient mockClient(okhttp3.Interceptor interceptor) {
        return new OkHttpClient.Builder().dns(Spider.safeDns()).addInterceptor(interceptor).build();
    }

    static Response mockResponse(Request req, int code, String body, Headers headers) {
        return new Response.Builder()
                .request(req)
                .protocol(Protocol.HTTP_1_1)
                .code(code)
                .message(code == 200 ? "OK" : "")
                .headers(headers)
                .body(ResponseBody.create(body, MediaType.parse("text/plain; charset=utf-8")))
                .build();
    }

    static void okHttpAbi() throws Exception {
        var followCalls = new AtomicInteger();
        var noRedirCalls = new AtomicInteger();
        var lastFollow = new AtomicReference<Request>();
        var lastNoRedir = new AtomicReference<Request>();
        var followClient = mockClient(chain -> {
            followCalls.incrementAndGet();
            var req = chain.request();
            lastFollow.set(req);
            var bodyText = req.method() + "|" + req.url();
            if (req.body() != null) {
                var buf = new Buffer();
                req.body().writeTo(buf);
                bodyText += "|" + buf.readUtf8() + "|" + req.body().contentType();
            }
            return mockResponse(req, 200, bodyText, new Headers.Builder().build());
        });
        var noRedirectClient = new OkHttpClient.Builder().dns(Spider.safeDns())
                .followRedirects(false).followSslRedirects(false)
                .addInterceptor(chain -> {
                    noRedirCalls.incrementAndGet();
                    var req = chain.request();
                    lastNoRedir.set(req);
                    if (req.url().encodedPath().equals("/rel")) {
                        return mockResponse(req, 302, "", new Headers.Builder().add("Location", "/next/play?id=1").build());
                    }
                    if (req.url().encodedPath().equals("/abs")) {
                        return mockResponse(req, 301, "", new Headers.Builder().add("Location", "https://cdn.example.com/v.m3u8").build());
                    }
                    return mockResponse(req, 200, "no-loc", new Headers.Builder().build());
                }).build();
        OkHttpKt.attachOkHttpClients(followClient, noRedirectClient);
        check(OkHttp.client() == followClient);
        check(OkHttp.noRedirect() == noRedirectClient);

        var headersWithNull = new HashMap<String, String>();
        headersWithNull.put("X-Test", "1");
        headersWithNull.put(null, "ignored");
        headersWithNull.put("X-Null", null);

        var paramsWithNull = new HashMap<String, String>();
        paramsWithNull.put("q", "hello world");
        paramsWithNull.put(null, "bad");
        paramsWithNull.put("empty", null);

        try (Response r = OkHttp.newCall("https://example.com/one")) {
            check(r.code() == 200 && "GET|https://example.com/one".equals(r.body().string()));
        }
        try (Response r = OkHttp.newCall("https://example.com/two", headersWithNull)) {
            check(r.code() == 200 && "1".equals(lastFollow.get().header("X-Test")));
        }
        try (Response r = OkHttp.newCall(noRedirectClient, "https://example.com/rel")) {
            check(r.code() == 302 && "/next/play?id=1".equals(r.header("Location")));
        }
        try (Response r = OkHttp.newCall(noRedirectClient, "https://example.com/abs", headersWithNull)) {
            check(r.code() == 301 && "1".equals(lastNoRedir.get().header("X-Test")));
        }
        try (Response r = OkHttp.newCall((OkHttpClient) null, "https://example.com/fallback", null)) {
            check(r.code() == 200 && "https://example.com/fallback".equals(lastFollow.get().url().toString()));
        }
        try (Response r = OkHttp.newCall("https://example.com/form", paramsWithNull, headersWithNull)) {
            var text = r.body().string();
            check(text.startsWith("POST|https://example.com/form|q=hello%20world|"));
            check("1".equals(lastFollow.get().header("X-Test")));
        }

        // Externally constructed and derived OkHttpClient instances must route through broker
        // and honor followRedirects && followSslRedirects.
        int fBefore = followCalls.get();
        int nrBefore = noRedirCalls.get();
        try (Response r = OkHttp.newCall(new OkHttpClient(), "https://example.com/external-default")) {
            check(r.code() == 200 && followCalls.get() == fBefore + 1 && noRedirCalls.get() == nrBefore);
            check("https://example.com/external-default".equals(lastFollow.get().url().toString()));
        }
        var externalNoRedir = new OkHttpClient.Builder().followRedirects(false).build();
        try (Response r = OkHttp.newCall(externalNoRedir, "https://example.com/rel")) {
            check(r.code() == 302 && noRedirCalls.get() == nrBefore + 1 && followCalls.get() == fBefore + 1);
        }
        var derivedNoRedir = OkHttp.client().newBuilder().followRedirects(false).build();
        try (Response r = OkHttp.newCall(derivedNoRedir, "https://example.com/rel")) {
            check(r.code() == 302 && noRedirCalls.get() == nrBefore + 2 && followCalls.get() == fBefore + 1);
        }
        var derivedFollow = OkHttp.noRedirect().newBuilder().followRedirects(true).followSslRedirects(true).build();
        try (Response r = OkHttp.newCall(derivedFollow, "https://example.com/derived-follow")) {
            check(r.code() == 200 && followCalls.get() == fBefore + 2 && noRedirCalls.get() == nrBefore + 2);
        }
        var derivedWithCustomInterceptor = OkHttp.client().newBuilder()
                .followRedirects(false)
                .addInterceptor(chain -> chain.proceed(
                        chain.request().newBuilder().header("X-Custom", "yes").build()))
                .build();
        try (Response r = OkHttp.newCall(derivedWithCustomInterceptor, "https://example.com/rel")) {
            check(r.code() == 302 && noRedirCalls.get() == nrBefore + 3 && followCalls.get() == fBefore + 2);
            check("yes".equals(lastNoRedir.get().header("X-Custom")));
        }

        check("GET|https://example.com/s1".equals(OkHttp.string("https://example.com/s1")));
        check("GET|https://example.com/s2".equals(OkHttp.string("https://example.com/s2", headersWithNull)));
        check("GET|https://example.com/s3?q=hello%20world".equals(
                OkHttp.string("https://example.com/s3", paramsWithNull, headersWithNull)));
        check("GET|https://example.com/s4".equals(OkHttp.string("https://example.com/s4", null, null)));

        check(Arrays.equals("GET|https://example.com/b1".getBytes(StandardCharsets.UTF_8),
                OkHttp.bytes("https://example.com/b1")));
        check(Arrays.equals("GET|https://example.com/b2".getBytes(StandardCharsets.UTF_8),
                OkHttp.bytes("https://example.com/b2", headersWithNull)));

        check(OkHttp.post("https://example.com/p1", paramsWithNull).startsWith("POST|https://example.com/p1|q=hello%20world|"));
        check(OkHttp.post("https://example.com/p2", null, headersWithNull).startsWith("POST|https://example.com/p2||"));

        var jsonOut = OkHttp.postJson("https://example.com/j1", "{\"a\":1}");
        check(jsonOut.startsWith("POST|https://example.com/j1|{\"a\":1}|application/json"));
        var jsonNullOut = OkHttp.postJson("https://example.com/j2", null, headersWithNull);
        check(jsonNullOut.startsWith("POST|https://example.com/j2||application/json"));
        check("1".equals(lastFollow.get().header("X-Test")));

        check("https://example.com/next/play?id=1".equals(OkHttp.getLocation("https://example.com/rel")));
        check("https://cdn.example.com/v.m3u8".equals(OkHttp.getLocation("https://example.com/abs", headersWithNull)));
        check("".equals(OkHttp.getLocation("https://example.com/none")));
    }

    static void proxyLocalAndSpiderNull() throws Exception {
        var localSpider = new Spider() {
            @Override
            public Object[] proxyLocal(Map<String, String> params) {
                check("local".equals(params.get("do")));
                check("from-header".equals(params.get("k")));
                return new Object[]{200, "text/plain", new ByteArrayInputStream("hi".getBytes(StandardCharsets.UTF_8))};
            }
        };
        var res = JsonParser.parseString(DispatchKt.dispatch(localSpider, "proxy",
                "{\"params\":{\"do\":\"local\",\"k\":\"from-param\"},\"headers\":{\"k\":\"from-header\"}}"))
                .getAsJsonObject();
        check(res.get("status").getAsInt() == 200);
        check("hi".equals(new String(Base64.getDecoder().decode(res.get("body").getAsString()), StandardCharsets.UTF_8)));

        Spider spiderNull = new SpiderNull();
        check("{\"class\":[]}".equals(DispatchKt.dispatch(spiderNull, "home", "{}")));
        var nullProxy = JsonParser.parseString(DispatchKt.dispatch(spiderNull, "proxy",
                "{\"params\":{},\"headers\":{}}")).getAsJsonObject();
        check(nullProxy.get("status").getAsInt() == 404);
    }

    static void urlConnectionBridge() throws Exception {
        var followCalls = new AtomicInteger();
        var noRedirCalls = new AtomicInteger();
        var lastMethod = new AtomicReference<String>();
        var lastBody = new AtomicReference<String>();
        var lastContentType = new AtomicReference<String>();

        var followClient = mockClient(chain -> {
            followCalls.incrementAndGet();
            var req = chain.request();
            lastMethod.set(req.method());
            if (req.body() != null) {
                var buf = new Buffer();
                req.body().writeTo(buf);
                lastBody.set(buf.readUtf8());
                lastContentType.set(req.body().contentType() != null ? req.body().contentType().toString() : null);
            } else {
                lastBody.set(null);
                lastContentType.set(null);
            }
            if (req.url().encodedPath().equals("/err404")) {
                return mockResponse(req, 404, "not found body",
                        new Headers.Builder().add("Content-Type", "text/plain").build());
            }
            if (req.url().encodedPath().equals("/headers")) {
                var finalReq = req.newBuilder().url("https://cdn.example.com/final").build();
                return new Response.Builder()
                        .request(finalReq)
                        .protocol(Protocol.HTTP_1_1)
                        .code(200)
                        .message("OK")
                        .headers(new Headers.Builder()
                                .add("Content-Type", "text/html; charset=utf-8")
                                .add("Content-Length", "5")
                                .add("Set-Cookie", "a=1")
                                .add("Set-Cookie", "b=2")
                                .build())
                        .body(ResponseBody.create("hello", MediaType.parse("text/html; charset=utf-8")))
                        .build();
            }
            return mockResponse(req, 200, "ok", new Headers.Builder().add("Content-Type", "text/plain").build());
        });

        var noRedirClient = mockClient(chain -> {
            noRedirCalls.incrementAndGet();
            var req = chain.request();
            return mockResponse(req, 302, "", new Headers.Builder().add("Location", "https://example.com/dest").build());
        });

        // StreamHandlerFactory: protocols, default ports, null host address, proxy rejection.
        var factory = UrlConnectionBridgeKt.brokerUrlStreamHandlerFactory(() -> followClient, () -> noRedirClient);
        check(factory.createURLStreamHandler("file") == null);
        check(factory.createURLStreamHandler("ftp") == null);
        URLStreamHandler httpsHandler = factory.createURLStreamHandler("https");
        URLStreamHandler httpHandler = factory.createURLStreamHandler("http");
        check(httpsHandler != null && httpHandler != null);

        URL httpsUrl = new URL(null, "https://example.com/", httpsHandler);
        URL httpUrl = new URL(null, "http://example.com/", httpHandler);
        check(httpsUrl.getDefaultPort() == 443);
        check(httpUrl.getDefaultPort() == 80);
        check(UrlConnectionBridgeKt.handlerHostAddress(httpsHandler, httpsUrl) == null);

        var httpProxy = new Proxy(Proxy.Type.HTTP, InetSocketAddress.createUnresolved("127.0.0.1", 8080));
        rejects(IOException.class, () -> httpsUrl.openConnection(httpProxy));
        var directConn = httpsUrl.openConnection(Proxy.NO_PROXY);
        check(directConn instanceof HttpsURLConnection);

        // HTTPS cast, safe no-op TLS hooks, deferred connect() + getOutputStream() + implicit POST.
        HttpURLConnection conn = UrlConnectionBridgeKt.openBrokerConnection(
                new URL("https://example.com/submit"), () -> followClient, () -> noRedirClient);
        check(conn instanceof HttpsURLConnection);
        HttpsURLConnection httpsConn = (HttpsURLConnection) conn;
        httpsConn.setSSLSocketFactory(null);
        httpsConn.setHostnameVerifier(null);
        check("".equals(httpsConn.getCipherSuite()));
        check(httpsConn.getLocalCertificates() == null);
        check(httpsConn.getServerCertificates().length == 0);

        httpsConn.setDoOutput(true);
        httpsConn.setRequestProperty("Content-Type", "application/x-www-form-urlencoded");
        httpsConn.connect();
        check(followCalls.get() == 0); // connect() must not send IPC prematurely
        try (var os = httpsConn.getOutputStream()) {
            check("POST".equals(httpsConn.getRequestMethod())); // implicit GET->POST reflected immediately
            os.write("k=v".getBytes(StandardCharsets.UTF_8));
        }
        check(followCalls.get() == 0);
        check(httpsConn.getResponseCode() == 200);
        check(followCalls.get() == 1);
        check("POST".equals(lastMethod.get())); // implicit GET->POST when doOutput=true
        check("POST".equals(httpsConn.getRequestMethod()));
        check("k=v".equals(lastBody.get()));
        check(lastContentType.get() != null && lastContentType.get().startsWith("application/x-www-form-urlencoded"));
        check(httpsConn.getErrorStream() == null);

        // POST_LIMIT enforcement on getOutputStream(), overflow-safe bounds check, and
        // getErrorStream() must NOT trigger a network request after TooLarge.
        int callsBeforeBig = followCalls.get();
        int noRedirBeforeBig = noRedirCalls.get();
        var bigConn = UrlConnectionBridgeKt.openBrokerConnection(
                new URL("https://example.com/big"), () -> followClient, () -> noRedirClient);
        bigConn.setDoOutput(true);
        var bigOs = bigConn.getOutputStream();
        rejects(IndexOutOfBoundsException.class, () -> bigOs.write(new byte[16], Integer.MAX_VALUE, 10));
        bigOs.write(new byte[NetworkKt.POST_LIMIT]);
        rejects(TooLarge.class, () -> bigOs.write(1));
        check(bigConn.getErrorStream() == null);
        check(followCalls.get() == callsBeforeBig && noRedirCalls.get() == noRedirBeforeBig);

        // Unexecuted connection getErrorStream() returns null with 0 requests.
        var freshConn = UrlConnectionBridgeKt.openBrokerConnection(
                new URL("https://example.com/fresh"), () -> followClient, () -> noRedirClient);
        check(freshConn.getErrorStream() == null);
        check(followCalls.get() == callsBeforeBig);

        // Request-build failures (e.g. bodyless PUT or non-ASCII header) must wrap into IOException,
        // persist failure state, never leak IllegalArgumentException through getHeaderField*, and
        // leave getErrorStream() null with 0 broker calls.
        var badPutConn = UrlConnectionBridgeKt.openBrokerConnection(
                new URL("https://example.com/bad-put"), () -> followClient, () -> noRedirClient);
        badPutConn.setRequestMethod("PUT");
        check(badPutConn.getHeaderField("Content-Type") == null);
        check(badPutConn.getHeaderFields().isEmpty());
        rejects(IOException.class, badPutConn::getResponseCode);
        rejects(IOException.class, badPutConn::getInputStream);
        check(badPutConn.getErrorStream() == null);
        check(followCalls.get() == callsBeforeBig);

        var badHeaderConn = UrlConnectionBridgeKt.openBrokerConnection(
                new URL("https://example.com/bad-header"), () -> followClient, () -> noRedirClient);
        badHeaderConn.setRequestProperty("X-Bad", "中文值");
        check(badHeaderConn.getHeaderField(0) == null);
        rejects(IOException.class, badHeaderConn::getResponseCode);
        check(badHeaderConn.getErrorStream() == null);
        check(followCalls.get() == callsBeforeBig);

        // Header iteration (index 0 status line, 1..N headers), getHeaderFields(), final URL after redirect.
        var hdrConn = UrlConnectionBridgeKt.openBrokerConnection(
                new URL("https://example.com/headers"), () -> followClient, () -> noRedirClient);
        check("https://example.com/headers".equals(hdrConn.getURL().toString()));
        check(hdrConn.getResponseCode() == 200);
        check("https://cdn.example.com/final".equals(hdrConn.getURL().toString()));
        check(hdrConn.getHeaderFieldKey(0) == null);
        check("HTTP/1.1 200 OK".equals(hdrConn.getHeaderField(0)));
        var seenHeaders = new ArrayList<String>();
        for (int i = 0; ; i++) {
            var k = hdrConn.getHeaderFieldKey(i);
            var v = hdrConn.getHeaderField(i);
            if (k == null && v == null) break;
            if (k != null) seenHeaders.add(k + ":" + v);
        }
        check(seenHeaders.contains("Content-Type:text/html; charset=utf-8"));
        check(seenHeaders.contains("Set-Cookie:a=1"));
        check(seenHeaders.contains("Set-Cookie:b=2"));
        check(hdrConn.getHeaderFields().get("Set-Cookie").equals(List.of("a=1", "b=2")));
        check("text/html; charset=utf-8".equals(hdrConn.getContentType()));
        check(hdrConn.getContentLength() == 5);
        check("hello".equals(new String(hdrConn.getInputStream().readAllBytes(), StandardCharsets.UTF_8)));

        // >= 400 throws IOException on getInputStream() and exposes body on getErrorStream().
        var errConn = UrlConnectionBridgeKt.openBrokerConnection(
                new URL("https://example.com/err404"), () -> followClient, () -> noRedirClient);
        check(errConn.getResponseCode() == 404);
        rejects(IOException.class, errConn::getInputStream);
        try (var errStream = errConn.getErrorStream()) {
            check(errStream != null);
            check("not found body".equals(new String(errStream.readAllBytes(), StandardCharsets.UTF_8)));
        }
        // disconnect() clears retained response state and refuses re-fetching.
        errConn.disconnect();
        check(errConn.getErrorStream() == null);
        rejects(IOException.class, errConn::getInputStream);

        // disconnect() cancels an in-flight call.
        var started = new CountDownLatch(1);
        var sawCancel = new AtomicBoolean(false);
        var blockingClient = mockClient(chain -> {
            started.countDown();
            long deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(5);
            while (!chain.call().isCanceled() && System.nanoTime() < deadline) {
                try {
                    Thread.sleep(5);
                } catch (InterruptedException e) {
                    Thread.currentThread().interrupt();
                    break;
                }
            }
            sawCancel.set(chain.call().isCanceled());
            throw new IOException("canceled");
        });
        var cancelConn = UrlConnectionBridgeKt.openBrokerConnection(
                new URL("https://example.com/slow"), () -> blockingClient, () -> blockingClient);
        var reqError = new AtomicReference<Throwable>();
        var t = new Thread(() -> {
            try {
                cancelConn.getResponseCode();
            } catch (Throwable th) {
                reqError.set(th);
            }
        });
        t.start();
        check(started.await(5, TimeUnit.SECONDS));
        cancelConn.disconnect();
        t.join(5000);
        check(!t.isAlive() && sawCancel.get() && reqError.get() instanceof IOException);

        // instanceFollowRedirects=false routes to noRedirectClient.
        var noRedirConn = UrlConnectionBridgeKt.openBrokerConnection(
                new URL("https://example.com/redir"), () -> followClient, () -> noRedirClient);
        noRedirConn.setInstanceFollowRedirects(false);
        check(noRedirConn.getResponseCode() == 302);
        check("https://example.com/dest".equals(noRedirConn.getHeaderField("Location")));
        check(noRedirCalls.get() == 1);
    }

    static void spiderApplicationAndMemoryPrefs() throws Exception {
        // Verify SpiderApplication inherits android.app.Application and directly overrides all
        // isolation-critical Context methods (without invoking android.jar Stub! constructors).
        check(Application.class.isAssignableFrom(SpiderApplication.class));
        check(SpiderApplication.class.getDeclaredMethod("getApplicationContext")
                .getReturnType() == Context.class);
        check(SpiderApplication.class.getDeclaredMethod("getSharedPreferences", String.class, int.class)
                .getReturnType() == SharedPreferences.class);
        check(SpiderApplication.class.getDeclaredMethod("deleteSharedPreferences", String.class)
                .getReturnType() == boolean.class);
        check(SpiderApplication.class.getDeclaredMethod("getExternalFilesDir", String.class)
                .getReturnType() == File.class);
        check(SpiderApplication.class.getDeclaredMethod("getExternalFilesDirs", String.class)
                .getReturnType() == File[].class);
        check(SpiderApplication.class.getDeclaredMethod("getExternalCacheDir")
                .getReturnType() == File.class);
        check(SpiderApplication.class.getDeclaredMethod("getExternalCacheDirs")
                .getReturnType() == File[].class);

        var store = new MemoryPrefsStore();

        // Same name caches the same SharedPreferences instance; null normalizes to "".
        SharedPreferences pEmpty = store.get(null);
        check(pEmpty == store.get(""));
        SharedPreferences prefs = store.get("spider");
        check(prefs == store.get("spider"));

        var events = new ArrayList<String>();
        SharedPreferences.OnSharedPreferenceChangeListener listener = (sp, key) -> events.add(key);
        prefs.registerOnSharedPreferenceChangeListener(listener);

        var inputSet = new HashSet<String>(List.of("a", "b"));
        check(prefs.edit()
                .putString("token", "abc")
                .putStringSet("tags", inputSet)
                .putInt("n", 7)
                .putLong("ts", 123456789L)
                .putFloat("ratio", 1.5f)
                .putBoolean("ok", true)
                .commit());
        inputSet.add("mutated-after-commit");

        check("abc".equals(prefs.getString("token", null)));
        check(prefs.getInt("n", 0) == 7);
        check(prefs.getLong("ts", 0L) == 123456789L);
        check(prefs.getFloat("ratio", 0f) == 1.5f);
        check(prefs.getBoolean("ok", false));
        check(prefs.contains("token"));
        check(events.contains("token") && events.contains("tags"));

        // Defensive copies on getStringSet and getAll.
        Set<String> gotSet = prefs.getStringSet("tags", null);
        check(gotSet.equals(Set.of("a", "b")));
        gotSet.add("pollute");
        check(prefs.getStringSet("tags", null).equals(Set.of("a", "b")));

        Map<String, ?> all = prefs.getAll();
        all.clear();
        check(prefs.contains("token"));

        // putString(k, null) and putStringSet(k, null) remove keys without NPE.
        check(prefs.edit().putString("token", null).putStringSet("tags", null).commit());
        check(!prefs.contains("token") && !prefs.contains("tags"));
        check("def".equals(prefs.getString("token", "def")));
        check(prefs.getStringSet("tags", null) == null);

        prefs.unregisterOnSharedPreferenceChangeListener(listener);
        events.clear();
        prefs.edit().putString("after", "1").apply();
        check(events.isEmpty() && "1".equals(prefs.getString("after", null)));

        // Cross-file total byte budget cap prevents OOM and delete reclaims budget.
        var capped = new MemoryPrefsStore(64L);
        var f1 = capped.get("f1");
        var f2 = capped.get("f2");
        check(f1.edit().putString("a", "0123456789").commit()); // 22 bytes
        check(!f2.edit().putString("b", "012345678901234567890123456789").commit()); // > 64 total
        check(!f2.contains("b"));
        check("0123456789".equals(f1.getString("a", null)));
        check(capped.delete("f1"));
        check(!capped.delete("f1"));
        check(!f1.contains("a"));
        check(!f1.edit().putString("stale", "x").commit()); // deleted instance cannot write or consume budget
        check(f2.edit().putString("b", "012345678901234567890123456789").commit()); // 62 bytes fits after delete
        check("012345678901234567890123456789".equals(f2.getString("b", null)));
        var f1Fresh = capped.get("f1");
        check(f1Fresh != f1 && !f1Fresh.contains("a"));
        check(f2.edit().clear().commit());
        check(!f2.contains("b"));
        check(f1Fresh.edit().putString("c", "0123456789").commit());

        // Regression: reusing one large String across >2048 keys would overflow 32-bit Int;
        // Long accounting with early bound check must reject cleanly without corrupting budget.
        var overflowStore = new MemoryPrefsStore(SpiderApplicationKt.PREFS_LIMIT);
        var overflowPrefs = overflowStore.get("overflow");
        var halfLimitStr = "x".repeat(256 * 1024); // 512 KiB estimated
        check(overflowPrefs.edit().putString("keep", halfLimitStr).commit());
        var hugeChunk = "y".repeat(524_288); // 1 MiB estimated; 2050 copies > 2 GiB (overflows Int)
        var evilEditor = overflowPrefs.edit();
        for (int i = 0; i < 2050; i++) {
            evilEditor.putString("k" + i, hugeChunk);
        }
        check(!evilEditor.commit());
        check(!overflowPrefs.contains("k0"));
        check(halfLimitStr.equals(overflowPrefs.getString("keep", null)));
        // Budget must NOT have drifted or reset to 0: another 600 KiB write must still be rejected.
        check(!overflowPrefs.edit().putString("extra", "z".repeat(300 * 1024)).commit());
        check(overflowStore.delete("overflow"));
        check(overflowStore.get("overflow").edit().putString("ok", halfLimitStr).commit());
    }

    public static void main(String[] args) throws Exception {
        bridgeErrors();
        hostNetworkAbi();
        dispatch();
        network();
        consecutiveRequests();
        invalidUpstreamStatus();
        followRedirectsProtocol();
        okHttpAbi();
        proxyLocalAndSpiderNull();
        urlConnectionBridge();
        spiderApplicationAndMemoryPrefs();
        binding();
        rejects(TooLarge.class, () -> WireKt.frame(new DataInputStream(
                new ByteArrayInputStream(new byte[]{127, -1, -1, -1})), 64));
        rejects(IllegalArgumentException.class, () -> SpiderServiceKt.extractDex(archive("classes2.dex")));
        check(SpiderServiceKt.cacheKey(new byte[]{1, 2, 3}).equals(
                "11dea2daa4bb07beb43faf2d6c330f458a0c8524ace29de3e574c965eb61902e"));
        var buffers = SpiderServiceKt.extractDex(archive("classes2.dex", "classes.dex"));
        check(buffers.length == 2 && buffers[0].isDirect() && buffers[0].isReadOnly());
        check(buffers[0].get() == 11 && buffers[1].get() == 12);
        System.out.println("HostChecks OK: bridge errors, host ABI, dispatch, proxyLocal, SpiderNull, HTTPS policy, followRedirects IPC, OkHttp ABI, UrlConnectionBridge, SpiderApplication prefs, consecutive requests, invalid status, binding, IPC bounds, dex buffers");
    }
}
