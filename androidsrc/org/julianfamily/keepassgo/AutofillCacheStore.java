package org.julianfamily.keepassgo;

import android.content.Context;
import android.util.JsonReader;
import android.util.Log;

import java.io.File;
import java.io.FileInputStream;
import java.io.IOException;
import java.io.InputStreamReader;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;

final class AutofillCacheStore {
    private static final String TAG = "KeePassGOAutofill";

    private AutofillCacheStore() {
    }

    static Entry findBestMatch(Context context, String webDomain) {
        File cacheFile = findCacheFile(context);
        if (cacheFile == null) {
            Log.i(TAG, "autofill cache file not found");
            return null;
        }
        List<Entry> entries;
        try {
            entries = readEntries(cacheFile);
        } catch (IOException err) {
            Log.e(TAG, "failed to read autofill cache", err);
            return null;
        }
        if (entries.isEmpty()) {
            return null;
        }
        NormalizedTarget target = normalizeURL(webDomain);
        if (target.host.isEmpty()) {
            return null;
        }
        List<Entry> exactHost = new ArrayList<>();
        List<Entry> parentHost = new ArrayList<>();
        for (Entry entry : entries) {
            if (entry.host.equals(target.host)) {
                exactHost.add(entry);
                continue;
            }
            if (!entry.host.isEmpty() && target.host.endsWith("." + entry.host)) {
                parentHost.add(entry);
            }
        }
        Entry matched = chooseEntry(target, exactHost);
        if (matched != null) {
            return matched;
        }
        return chooseEntry(target, parentHost);
    }

    private static File findCacheFile(Context context) {
        List<File> candidates = new ArrayList<>();
        File filesDir = context.getFilesDir();
        if (filesDir != null) {
            candidates.add(new File(filesDir, "keepassgo/autofill-cache.json"));
            candidates.add(new File(filesDir, ".config/keepassgo/autofill-cache.json"));
            candidates.add(new File(filesDir, "config/keepassgo/autofill-cache.json"));
        }
        File baseDir = context.getDataDir();
        if (baseDir != null) {
            candidates.add(new File(baseDir, "files/keepassgo/autofill-cache.json"));
            candidates.add(new File(baseDir, "files/.config/keepassgo/autofill-cache.json"));
            candidates.add(new File(baseDir, "files/config/keepassgo/autofill-cache.json"));
        }
        for (File candidate : candidates) {
            if (candidate.isFile()) {
                Log.i(TAG, "using autofill cache " + candidate.getAbsolutePath());
                return candidate;
            }
        }
        Log.i(TAG, "no autofill cache file in " + candidates);
        return null;
    }

    private static List<Entry> readEntries(File cacheFile) throws IOException {
        List<Entry> entries = new ArrayList<>();
        try (JsonReader reader = new JsonReader(new InputStreamReader(new FileInputStream(cacheFile), StandardCharsets.UTF_8))) {
            reader.beginObject();
            while (reader.hasNext()) {
                String name = reader.nextName();
                if ("entries".equals(name)) {
                    reader.beginArray();
                    while (reader.hasNext()) {
                        entries.add(readEntry(reader));
                    }
                    reader.endArray();
                } else {
                    reader.skipValue();
                }
            }
            reader.endObject();
        }
        return entries;
    }

    private static Entry readEntry(JsonReader reader) throws IOException {
        String title = "";
        String username = "";
        String password = "";
        String host = "";
        String url = "";
        reader.beginObject();
        while (reader.hasNext()) {
            String name = reader.nextName();
            switch (name) {
                case "title":
                    title = nextString(reader);
                    break;
                case "username":
                    username = nextString(reader);
                    break;
                case "password":
                    password = nextString(reader);
                    break;
                case "url":
                    url = nextString(reader);
                    break;
                case "host":
                    host = normalizeHost(nextString(reader));
                    break;
                default:
                    reader.skipValue();
                    break;
            }
        }
        reader.endObject();
        return new Entry(title, username, password, host, url);
    }

    private static String nextString(JsonReader reader) throws IOException {
        if (reader.peek() == android.util.JsonToken.NULL) {
            reader.nextNull();
            return "";
        }
        return reader.nextString();
    }

    private static String normalizeHost(String raw) {
        return normalizeURL(raw).host;
    }

    private static NormalizedTarget normalizeURL(String raw) {
        if (raw == null) {
            return new NormalizedTarget("", "", "");
        }
        String value = raw.trim().toLowerCase(Locale.US);
        if (value.startsWith("http://")) {
            value = value.substring("http://".length());
        } else if (value.startsWith("https://")) {
            value = value.substring("https://".length());
        }
        int slash = value.indexOf('/');
        if (slash >= 0) {
            value = value.substring(0, slash);
        }
        int colon = value.indexOf(':');
        if (colon >= 0) {
            value = value.substring(0, colon);
        }
        String host = value;
        String path = "/";
        int schemeSep = raw.indexOf("://");
        String original = raw.trim();
        if (schemeSep < 0) {
            original = "https://" + original;
        }
        try {
            java.net.URI uri = java.net.URI.create(original);
            if (uri.getHost() != null) {
                host = uri.getHost().toLowerCase(Locale.US);
            }
            path = cleanPath(uri.getPath());
        } catch (IllegalArgumentException ignored) {
            path = "/";
        }
        return new NormalizedTarget(host, path, host + path);
    }

    private static String cleanPath(String raw) {
        if (raw == null || raw.trim().isEmpty() || "/".equals(raw.trim())) {
            return "/";
        }
        String value = raw.trim();
        while (value.endsWith("/") && value.length() > 1) {
            value = value.substring(0, value.length() - 1);
        }
        if (!value.startsWith("/")) {
            value = "/" + value;
        }
        return value;
    }

    private static Entry chooseEntry(NormalizedTarget target, List<Entry> entries) {
        if (entries.isEmpty()) {
            return null;
        }
        if (entries.size() == 1) {
            return entries.get(0);
        }

        List<Entry> exact = new ArrayList<>();
        List<Entry> prefix = new ArrayList<>();
        for (Entry entry : entries) {
            NormalizedTarget entryTarget = normalizeURL(entry.url);
            if (entryTarget.host.isEmpty()) {
                continue;
            }
            if (entryTarget.url.equals(target.url)) {
                exact.add(entry);
                continue;
            }
            if (!"/".equals(entryTarget.path) && target.path.startsWith(entryTarget.path)) {
                prefix.add(entry);
            }
        }
        if (exact.size() == 1) {
            return exact.get(0);
        }
        if (exact.size() > 1 || prefix.isEmpty()) {
            return null;
        }

        Entry best = null;
        int bestLen = -1;
        boolean ambiguous = false;
        for (Entry entry : prefix) {
            int pathLen = normalizeURL(entry.url).path.length();
            if (pathLen > bestLen) {
                best = entry;
                bestLen = pathLen;
                ambiguous = false;
            } else if (pathLen == bestLen) {
                ambiguous = true;
            }
        }
        if (ambiguous) {
            return null;
        }
        return best;
    }

    static final class Entry {
        final String title;
        final String username;
        final String password;
        final String host;
        final String url;

        Entry(String title, String username, String password, String host, String url) {
            this.title = title;
            this.username = username;
            this.password = password;
            this.host = host;
            this.url = url;
        }
    }

    private static final class NormalizedTarget {
        final String host;
        final String path;
        final String url;

        NormalizedTarget(String host, String path, String url) {
            this.host = host;
            this.path = path;
            this.url = url;
        }
    }
}
