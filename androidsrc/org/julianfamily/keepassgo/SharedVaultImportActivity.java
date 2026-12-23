package org.julianfamily.keepassgo;

import android.app.Activity;
import android.content.ClipData;
import android.content.Intent;
import android.database.Cursor;
import android.net.Uri;
import android.os.Bundle;
import android.provider.OpenableColumns;
import android.util.Log;
import android.widget.Toast;

import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.concurrent.ArrayBlockingQueue;
import java.util.concurrent.RejectedExecutionException;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;

public final class SharedVaultImportActivity extends Activity {
    private static final String TAG = "KeePassGOImport";
    private static final String DEFAULT_NAME = "shared-vault.kdbx";
    private static final String PENDING_SHARED_LOOKUP = "pending-shared-lookup.txt";
    // Wire format shared with shared_vault_inbox.go: one byte of name length,
    // UTF-8 name, then KDBX bytes. Only .item files have been published.
    private static final String INBOX = "shared-vault-inbox";
    private static final int MAX_ITEMS = 4;
    private static final long MAX_BYTES = 64L * 1024 * 1024;
    private static final ThreadPoolExecutor COPIER = new ThreadPoolExecutor(
            0, 1, 15, TimeUnit.SECONDS, new ArrayBlockingQueue<>(MAX_ITEMS));
    private volatile boolean abandoned;
    private int pendingCopies; // Main thread only.

    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        if (state == null) {
            handleIntent(getIntent());
        } else {
            finish();
        }
    }

    @Override
    protected void onNewIntent(Intent intent) {
        super.onNewIntent(intent);
        handleIntent(intent);
    }

    @Override
    protected void onDestroy() {
        abandoned = true;
        super.onDestroy();
    }

    private void handleIntent(Intent intent) {
        String sharedLookup;
        Uri uri;
        try {
            sharedLookup = resolveSharedLookup(intent);
            uri = sharedLookup.isEmpty() ? resolveSharedUri(intent) : null;
        } catch (RuntimeException err) {
            complete("Could not read the shared item.");
            return;
        }
        if (!sharedLookup.isEmpty()) {
            try {
                persistPendingLookup(sharedLookup);
                Log.i(TAG, "queued shared lookup target");
            } catch (IOException | RuntimeException err) {
                Log.e(TAG, "failed to queue shared lookup target");
            }
            complete(null);
            return;
        }
        // This activity is exported. Never open a caller-supplied file path
        // with our own filesystem privileges.
        if (uri == null || !"content".equals(uri.getScheme())) {
            complete("Share a vault using an Android document provider.");
            return;
        }
        pendingCopies++;
        try {
            // Keep the receiving activity alive until the copy is done so its
            // temporary read grant is not dropped before the worker opens it.
            COPIER.execute(() -> {
                String message;
                try {
                    message = persistPendingImport(uri);
                } catch (IOException | RuntimeException err) {
                    message = "Could not receive the vault. Share it again to retry.";
                }
                String result = message;
                runOnUiThread(() -> {
                    pendingCopies--;
                    finishReceiving(result);
                });
            });
            // Gio is singleInstance and lives in its own task. Foreground it
            // now, but don't finish this activity (and revoke its read grant)
            // until the worker has finished. Completion requests a Gio frame.
            launchMainActivity();
        } catch (RejectedExecutionException err) {
            pendingCopies--;
            complete("Vault shares are busy. Try sharing again.");
        }
    }

    private void complete(String message) {
        launchMainActivity();
        finishReceiving(message);
    }

    private void finishReceiving(String message) {
        if (isFinishing() || isDestroyed()) {
            return;
        }
        if (message != null) {
            Toast.makeText(this, message, Toast.LENGTH_LONG).show();
        }
        if (pendingCopies == 0) {
            finish();
        }
    }

    private Uri resolveSharedUri(Intent intent) {
        if (intent == null) {
            return null;
        }
        String action = intent.getAction();
        if (Intent.ACTION_SEND.equals(action)) {
            Uri extraStream = intent.getParcelableExtra(Intent.EXTRA_STREAM);
            if (extraStream != null) {
                return extraStream;
            }
        }
        if (Intent.ACTION_SEND_MULTIPLE.equals(action)) {
            ArrayList<Uri> streams = intent.getParcelableArrayListExtra(Intent.EXTRA_STREAM);
            if (streams != null && !streams.isEmpty()) {
                return streams.get(0);
            }
        }
        if (Intent.ACTION_VIEW.equals(action)) {
            Uri data = intent.getData();
            if (data != null) {
                return data;
            }
        }
        ClipData clipData = intent.getClipData();
        if (clipData != null && clipData.getItemCount() > 0) {
            Uri clipUri = clipData.getItemAt(0).getUri();
            if (clipUri != null) {
                return clipUri;
            }
        }
        return null;
    }

    private String resolveSharedLookup(Intent intent) {
        if (intent == null) {
            return "";
        }
        String action = intent.getAction();
        if (Intent.ACTION_SEND.equals(action) && "text/plain".equalsIgnoreCase(intent.getType())) {
            CharSequence extraText = intent.getCharSequenceExtra(Intent.EXTRA_TEXT);
            if (extraText != null) {
                return extraText.toString().trim();
            }
        }
        if (Intent.ACTION_VIEW.equals(action)) {
            Uri data = intent.getData();
            if (data != null) {
                String scheme = data.getScheme();
                if ("http".equalsIgnoreCase(scheme) || "https".equalsIgnoreCase(scheme)) {
                    return data.toString();
                }
            }
        }
        return "";
    }

    private String persistPendingImport(Uri uri) throws IOException {
        if (abandoned) {
            return null;
        }
        File dir = new File(new File(getFilesDir(), "keepassgo"), INBOX);
        if (!dir.isDirectory() && !dir.mkdirs()) {
            throw new IOException("could not create inbox");
        }
        File[] files = dir.listFiles();
        if (files == null) {
            throw new IOException("could not list inbox");
        }
        int slotsUsed = 0;
        for (File file : files) {
            // The single copier owns all partials. Any found here are from
            // an interrupted prior copy and must never be offered to Go.
            if (!file.getName().endsWith(".partial") || !file.delete()) {
                slotsUsed++;
            }
        }
        if (slotsUsed >= MAX_ITEMS) {
            return "Shared Vault Inbox is full. Import or discard a vault, then share again.";
        }
        byte[] name = resolveDisplayName(uri).getBytes(StandardCharsets.UTF_8);
        if (name.length == 0 || name.length > 240) {
            name = DEFAULT_NAME.getBytes(StandardCharsets.UTF_8);
        }
        File partial = File.createTempFile("vault-", ".partial", dir);
        try {
            try (InputStream in = getContentResolver().openInputStream(uri);
                 FileOutputStream out = new FileOutputStream(partial)) {
                if (in == null) {
                    throw new IOException("could not open vault stream");
                }
                out.write(name.length);
                out.write(name);
                long total = 0;
                byte[] buffer = new byte[8192];
                int count;
                while ((count = in.read(buffer)) != -1) {
                    if (abandoned) {
                        return null;
                    }
                    total += count;
                    if (total > MAX_BYTES) {
                        return "Shared vault exceeds the 64 MiB limit.";
                    }
                    out.write(buffer, 0, count);
                }
                if (total == 0) {
                    return "The shared vault is empty.";
                }
                out.getFD().sync();
            }
            if (abandoned) {
                return null;
            }
            // The name and contents become visible together after close.
            File ready = new File(dir, partial.getName().replace(".partial", ".item"));
            if (ready.exists() || !partial.renameTo(ready)) {
                throw new IOException("could not publish vault share");
            }
            Log.i(TAG, "queued shared vault import");
            try {
                nativeInboxChanged();
            } catch (UnsatisfiedLinkError ignored) {
                // Cold launch: Gio scans the durable inbox on its first frame.
            }
            return null;
        } finally {
            if (partial.exists() && !partial.delete()) {
                Log.w(TAG, "could not remove incomplete vault share");
            }
        }
    }

    private void persistPendingLookup(String lookup) throws IOException {
        File dir = new File(getFilesDir(), "keepassgo");
        if (!dir.exists() && !dir.mkdirs()) {
            throw new IOException("failed to create " + dir.getAbsolutePath());
        }
        File pendingFile = new File(dir, PENDING_SHARED_LOOKUP);
        try (FileOutputStream out = new FileOutputStream(pendingFile, false)) {
            out.write(lookup.getBytes(StandardCharsets.UTF_8));
        }
    }

    private String resolveDisplayName(Uri uri) {
        String displayName = queryDisplayName(uri);
        if (!displayName.isEmpty()) {
            return displayName;
        }
        return DEFAULT_NAME;
    }

    private String queryDisplayName(Uri uri) {
        Cursor cursor = null;
        try {
            cursor = getContentResolver().query(uri, new String[]{OpenableColumns.DISPLAY_NAME}, null, null, null);
            if (cursor != null && cursor.moveToFirst()) {
                int index = cursor.getColumnIndex(OpenableColumns.DISPLAY_NAME);
                if (index >= 0) {
                    String value = cursor.getString(index);
                    if (value != null) {
                        return value.trim();
                    }
                }
            }
        } catch (RuntimeException err) {
            Log.w(TAG, "failed to query display name");
        } finally {
            if (cursor != null) {
                cursor.close();
            }
        }
        return "";
    }

    private void launchMainActivity() {
        Intent launch = new Intent();
        launch.setClassName(this, "org.gioui.GioActivity");
        startActivity(launch);
    }

    private static native void nativeInboxChanged();
}
