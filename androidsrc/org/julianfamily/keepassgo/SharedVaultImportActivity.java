package org.julianfamily.keepassgo;

import android.app.Activity;
import android.content.ClipData;
import android.content.ContentResolver;
import android.content.Intent;
import android.content.res.AssetFileDescriptor;
import android.database.Cursor;
import android.net.Uri;
import android.os.Bundle;
import android.os.CancellationSignal;
import android.os.Handler;
import android.os.Looper;
import android.os.OperationCanceledException;
import android.os.SystemClock;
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
    private static final long COPY_DEADLINE_MS = 45_000;
    private static final String TIMED_OUT = "Receiving the vault timed out. Share it again to retry.";
    private static final String FAILED = "Could not receive the vault. Share it again to retry.";
    private static final Handler MAIN = new Handler(Looper.getMainLooper());
    private static final ThreadPoolExecutor COPIER = singleWorker("shared-vault-copy");
    private static final ThreadPoolExecutor CANCEL = singleWorker("shared-vault-cancel");

    // Main-thread ownership. No second operation is admitted while either
    // lane is still unwinding, even after the receiving activity finishes.
    private static Copy active;
    private Copy copy;

    private static ThreadPoolExecutor singleWorker(String name) {
        // The one handoff slot covers a prior task posting its exit just
        // before returning. Admission does not queue behind blocked I/O.
        return new ThreadPoolExecutor(0, 1, 15, TimeUnit.SECONDS,
                new ArrayBlockingQueue<>(1), runnable -> new Thread(runnable, name));
    }

    private static final class Copy {
        final long deadline = SystemClock.elapsedRealtime() + COPY_DEADLINE_MS;
        final CancellationSignal signal = new CancellationSignal();
        final Runnable timeout = this::checkDeadline;
        SharedVaultImportActivity owner; // main thread
        boolean workerDone; // main thread
        boolean cancelling; // main thread
        boolean completed; // main thread
        String result; // main thread
        boolean retired; // guarded by this
        boolean publishing; // guarded by this

        synchronized void checkLive() {
            if (retired || expired()) {
                throw new OperationCanceledException();
            }
        }

        boolean expired() {
            return SystemClock.elapsedRealtime() >= deadline;
        }

        void checkDeadline() {
            long remaining = deadline - SystemClock.elapsedRealtime();
            if (remaining <= 0) {
                retire(TIMED_OUT);
            } else {
                MAIN.postDelayed(timeout, remaining);
            }
        }

        synchronized void beginPublish() {
            checkLive();
            // Provider I/O (including close) is finished. Linearize success
            // against retirement before making the item visible.
            publishing = true;
        }

        void retire(String message) {
            synchronized (this) {
                if (retired || publishing) {
                    return;
                }
                retired = true;
            }
            MAIN.removeCallbacks(timeout);
            if (!workerDone) {
                cancelling = true;
                CANCEL.execute(() -> {
                    try {
                        signal.cancel();
                    } catch (RuntimeException ignored) {
                        // Provider cancellation is best effort.
                    } finally {
                        MAIN.post(() -> {
                            cancelling = false;
                            releaseIfIdle();
                        });
                    }
                });
            }
            deliver(message);
        }

        void copied(String message) {
            workerDone = true;
            if (expired()) {
                retire(TIMED_OUT);
            }
            MAIN.removeCallbacks(timeout);
            releaseIfIdle();
            deliver(message);
        }

        void releaseIfIdle() {
            if (workerDone && !cancelling && active == this) {
                active = null;
            }
        }

        void deliver(String message) {
            if (!completed) {
                completed = true;
                result = message;
            }
            SharedVaultImportActivity receiver = owner;
            owner = null;
            if (receiver != null) {
                receiver.copy = null;
                receiver.finishReceiving(result);
            }
        }
    }

    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        copy = (Copy) getLastNonConfigurationInstance();
        if (copy != null) {
            copy.owner = this;
            if (copy.completed) {
                copy.deliver(null);
            } else if (copy.expired()) {
                copy.retire(TIMED_OUT);
            }
        } else if (state == null) {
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
    protected void onResume() {
        super.onResume();
        if (copy != null) {
            // Handler delays use uptime; elapsedRealtime includes sleep.
            MAIN.removeCallbacks(copy.timeout);
            copy.checkDeadline();
        }
    }

    @Override
    public Object onRetainNonConfigurationInstance() {
        return copy;
    }

    @Override
    public void finish() {
        cancelOwnedCopy();
        super.finish();
    }

    @Override
    protected void onDestroy() {
        if (isChangingConfigurations()) {
            if (copy != null) {
                copy.owner = null;
                copy = null;
            }
        } else {
            cancelOwnedCopy();
        }
        super.onDestroy();
    }

    private void cancelOwnedCopy() {
        if (copy != null) {
            Copy owned = copy;
            copy = null;
            owned.owner = null;
            owned.retire(null);
        }
    }

    private void handleIntent(Intent intent) {
        String sharedLookup;
        Uri uri;
        try {
            uri = resolveSharedUri(intent);
            sharedLookup = resolveSharedLookup(intent);
        } catch (MultipleShareItems err) {
            complete("Share only one vault at a time.");
            return;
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
        if (active != null) {
            complete("Vault shares are busy. Try sharing again.");
            return;
        }
        Copy next = new Copy();
        ContentResolver resolver = getApplicationContext().getContentResolver();
        File filesDir = getFilesDir();
        copy = active = next;
        next.owner = this;
        try {
            // Keep the receiving activity alive until the copy is done so its
            // temporary read grant is not dropped before the worker opens it.
            COPIER.execute(() -> {
                String message;
                try {
                    message = persistPendingImport(filesDir, resolver, uri, next);
                } catch (IOException | RuntimeException err) {
                    message = FAILED;
                }
                String result = message;
                MAIN.post(() -> next.copied(result));
            });
        } catch (RejectedExecutionException err) {
            active = null;
            next.deliver("Vault shares are busy. Try sharing again.");
            return;
        }
        next.checkDeadline();
        // Gio lives in its own task. Foreground it without finishing the
        // grant-owning receiver until completion or logical retirement.
        launchMainActivity();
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
        if (copy == null) {
            finish();
        }
    }

    static final class MultipleShareItems extends RuntimeException {}

    static Uri resolveSharedUri(Intent intent) {
        if (intent == null) {
            return null;
        }
        String action = intent.getAction();
        if (!Intent.ACTION_SEND.equals(action) && !Intent.ACTION_SEND_MULTIPLE.equals(action)
                && !Intent.ACTION_VIEW.equals(action)) {
            return null;
        }
        Uri uri = intent.getData();
        Bundle extras = intent.getExtras();
        Object stream = extras == null ? null : extras.get(Intent.EXTRA_STREAM);
        if (stream instanceof ArrayList<?>) {
            ArrayList<?> streams = (ArrayList<?>) stream;
            if (streams.size() > 1) {
                throw new MultipleShareItems();
            }
            if (!Intent.ACTION_SEND_MULTIPLE.equals(action) || streams.size() != 1
                    || !(streams.get(0) instanceof Uri)) {
                throw new IllegalArgumentException();
            }
            stream = streams.get(0);
        }
        if (stream != null) {
            if (!(stream instanceof Uri)) {
                throw new IllegalArgumentException();
            }
            uri = mergeSharedUri(uri, (Uri) stream);
        }
        ClipData clipData = intent.getClipData();
        if (clipData != null) {
            if (clipData.getItemCount() > 1 || clipData.getItemAt(0).getIntent() != null) {
                throw new MultipleShareItems();
            }
            uri = mergeSharedUri(uri, clipData.getItemAt(0).getUri());
        }
        return uri;
    }

    private static Uri mergeSharedUri(Uri first, Uri next) {
        // Android may mirror EXTRA_STREAM into ClipData for the read grant.
        if (first != null && next != null && !first.equals(next)) {
            throw new MultipleShareItems();
        }
        return first != null ? first : next;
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

    private static String persistPendingImport(File filesDir, ContentResolver resolver, Uri uri,
                                               Copy copy) throws IOException {
        copy.checkLive();
        File dir = new File(new File(filesDir, "keepassgo"), INBOX);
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
        byte[] name = queryDisplayName(resolver, uri, copy).getBytes(StandardCharsets.UTF_8);
        if (name.length == 0 || name.length > 240) {
            name = DEFAULT_NAME.getBytes(StandardCharsets.UTF_8);
        }
        File partial = File.createTempFile("vault-", ".partial", dir);
        try {
            try (InputStream in = openStream(resolver, uri, copy);
                 FileOutputStream out = new FileOutputStream(partial)) {
                copy.checkLive();
                out.write(name.length);
                out.write(name);
                long total = 0;
                byte[] buffer = new byte[8192];
                while (true) {
                    copy.checkLive();
                    int count = in.read(buffer);
                    copy.checkLive();
                    if (count == -1) {
                        break;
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
            // The name and contents become visible together after close.
            File ready = new File(dir, partial.getName().replace(".partial", ".item"));
            copy.beginPublish();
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

    private static InputStream openStream(ContentResolver resolver, Uri uri, Copy copy)
            throws IOException {
        copy.checkLive();
        AssetFileDescriptor asset = resolver.openAssetFileDescriptor(uri, "r", copy.signal);
        if (asset == null) {
            throw new IOException("could not open vault stream");
        }
        try {
            copy.checkLive();
            // The stream owns the descriptor and honors asset offsets/length.
            // CancellationSignal covers the open, not arbitrary InputStream reads.
            return asset.createInputStream();
        } catch (IOException | RuntimeException failure) {
            try {
                asset.close();
            } catch (IOException | RuntimeException ignored) {
                // Keep provider exception details out of logs.
            }
            throw failure;
        }
    }

    private static String queryDisplayName(ContentResolver resolver, Uri uri, Copy copy) {
        copy.checkLive();
        try (Cursor cursor = resolver.query(uri, new String[]{OpenableColumns.DISPLAY_NAME},
                null, null, null, copy.signal)) {
            copy.checkLive();
            if (cursor != null && cursor.moveToFirst()) {
                copy.checkLive();
                int index = cursor.getColumnIndex(OpenableColumns.DISPLAY_NAME);
                if (index >= 0) {
                    copy.checkLive();
                    String value = cursor.getString(index);
                    if (value != null && value.length() <= 240 && !value.trim().isEmpty()) {
                        return value.trim();
                    }
                }
            }
        } catch (RuntimeException err) {
            // Optional metadata. Never log provider errors or URI values.
            copy.checkLive();
        }
        return DEFAULT_NAME;
    }

    private void launchMainActivity() {
        Intent launch = new Intent();
        launch.setClassName(this, "org.gioui.GioActivity");
        startActivity(launch);
    }

    private static native void nativeInboxChanged();
}
