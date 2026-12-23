package com.github.catvod.crawler;

import android.content.Context;

import com.github.catvod.net.OkHttp;

import java.io.ByteArrayInputStream;
import java.net.UnknownHostException;
import java.util.HashMap;
import java.util.List;
import java.util.Map;

import okhttp3.Dns;
import okhttp3.OkHttpClient;

/**
 * Xiaomu's own compatibility base class for TVBox/CatVod jar spiders.
 *
 * Spider jars are compiled against a host-provided class with this exact
 * name and method set; the signatures below are the public Spider API
 * surface those jars link against. The implementation is written for
 * Xiaomu (no third-party code): defaults return empty TVBox JSON so a
 * spider that overrides nothing still behaves.
 */
public abstract class Spider {

    public String siteKey;

    // Only the host HTTPS broker resolves names. Never expose a resolver to the jar.
    public static Dns safeDns() {
        return hostname -> { throw new UnknownHostException(); };
    }

    public static OkHttpClient client() {
        return OkHttp.client();
    }

    public void setSiteKey(String key) {
        siteKey = key;
    }

    public String getSiteKey() {
        return siteKey;
    }

    public void init(Context context) throws Exception {
    }

    public void init(Context context, String extend) throws Exception {
        init(context);
    }

    public String homeContent(boolean filter) throws Exception {
        return "{\"class\":[]}";
    }

    public String homeVideoContent() throws Exception {
        return "{\"list\":[]}";
    }

    public String categoryContent(String tid, String pg, boolean filter, HashMap<String, String> extend) throws Exception {
        return "{\"list\":[]}";
    }

    public String detailContent(List<String> ids) throws Exception {
        return "{\"list\":[]}";
    }

    public String searchContent(String key, boolean quick) throws Exception {
        return searchContent(key, quick, "1");
    }

    public String searchContent(String key, boolean quick, String pg) throws Exception {
        return "{\"list\":[]}";
    }

    public String playerContent(String flag, String id, List<String> vipFlags) throws Exception {
        return "{}";
    }

    public String liveContent(String url) throws Exception {
        return "";
    }

    public boolean manualVideoCheck() throws Exception {
        return false;
    }

    public boolean isVideoFormat(String url) throws Exception {
        return false;
    }

    public Object[] proxyLocal(Map<String, String> params) throws Exception {
        return new Object[]{404, "text/plain", new ByteArrayInputStream(new byte[0])};
    }

    public Object[] proxy(Map<String, String> params) throws Exception {
        return proxyLocal(params);
    }

    public Object[] proxy(Map<String, String> params, Map<String, String> headers) throws Exception {
        // Older spiders receive a single map. Headers win over query parameters.
        params.putAll(headers);
        return proxy(params);
    }

    public String action(String action) throws Exception {
        return "{}";
    }

    public void destroy() {
    }
}
