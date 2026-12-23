package org.julianfamily.keepassgo;

import android.app.Activity;
import android.content.ComponentName;
import android.content.ContentResolver;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.content.pm.ResolveInfo;
import android.net.Uri;
import android.os.Bundle;
import android.os.CancellationSignal;
import android.os.Handler;
import android.os.Looper;
import android.os.ParcelFileDescriptor;
import android.os.Process;
import android.provider.DocumentsContract;

import java.io.IOException;
import java.io.OutputStream;
import java.util.List;
import java.util.concurrent.RejectedExecutionException;
import java.util.concurrent.SynchronousQueue;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicLong;

/** Private trampoline; only its own system create-document result can reach the writer. */
public final class DocumentExportPickerActivity extends Activity {
    private static final String REQUEST_ID = "document-export-request";
    private static final int CREATE_DOCUMENT = 1;
    private static final String MIME = "application/octet-stream";
    private static final int WRITE_GRANT = Intent.FLAG_GRANT_WRITE_URI_PERMISSION;
    // Values shared with documentExportReport in Go.
    private static final int BUSY = 0;
    private static final int LAUNCH_FAILED = 1;
    private static final int PICKER_CANCELLED = 2;
    private static final int INTERRUPTED = 3;
    private static final int CLOSED = 4;
    private static final long RESULT_RECOVERY_MS = 2_000;
    private static final long PRE_WRITE_CHECK_MS = 1_000;
    private static final Handler MAIN = new Handler(Looper.getMainLooper());
    private static final ThreadPoolExecutor WRITER = worker("document-export");
    private static final ThreadPoolExecutor CANCEL = worker("document-export-cancel");
    // Reserve before even posting a launch. Keep admission closed through UI
    // cleanup and until the provider has returned from open/write/close.
    private static final AtomicLong ADMITTED = new AtomicLong();

    // The activity, active request, and picker state belong to MAIN.
    private static Request active;
    private Request request;
    private final DocumentExportPickerState pickerState = new DocumentExportPickerState();
    private final Runnable recoverMissingResult = () -> {
        if (request != null && request == active && pickerState.awaitingReturnResult()) {
            finishRequest(request, INTERRUPTED, true);
        }
    };

    private static final class Request {
        final long id;
        final CancellationSignal signal = new CancellationSignal();
        final DocumentExportPreWriteWatch preWriteWatch;
        String title;
        Uri target;
        DocumentExportPickerActivity activity;
        boolean submitted;
        volatile boolean retired;

        Request(long id, String title) {
            this.id = id;
            this.title = title;
            preWriteWatch = new DocumentExportPreWriteWatch(
                    check -> MAIN.postDelayed(check, PRE_WRITE_CHECK_MS), MAIN::removeCallbacks,
                    () -> requestActive(id), () -> finishRequest(this, INTERRUPTED, true));
        }

        boolean providerActive() {
            return !retired && nativeProviderActive(id);
        }
    }

    private static native boolean nativeLaunchActive(long id);
    private static native boolean nativeRequestActive(long id);
    private static native boolean nativePickerStarting(long id);
    private static native boolean nativePickerReady(long id);
    private static native boolean nativeProviderActive(long id);
    private static native int nativeChunk(long id, byte[] target);
    private static native void nativeReport(long id, int report);

    public static void launch(Context context, long id, String title) {
        if (!nativeLaunchActive(id)) {
            return;
        }
        if (!ADMITTED.compareAndSet(0L, id)) {
            report(id, BUSY);
            return;
        }
        if (!MAIN.post(() -> {
            if (!nativeLaunchActive(id)) {
                ADMITTED.compareAndSet(id, 0L);
                return;
            }
            Request next = new Request(id, title);
            active = next;
            // Track this request from startup, including while the picker is
            // foregrounded and while its result waits for Go's acknowledgement.
            if (!next.preWriteWatch.start()) {
                return;
            }
            try {
                Intent intent = new Intent(context, DocumentExportPickerActivity.class)
                        .putExtra(REQUEST_ID, id)
                        .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_NO_ANIMATION);
                context.startActivity(intent);
            } catch (RuntimeException failure) {
                finishRequest(next, LAUNCH_FAILED, true);
            }
        })) {
            ADMITTED.compareAndSet(id, 0L);
            report(id, LAUNCH_FAILED);
        }
    }

    public static void ack(long id) {
        MAIN.post(() -> {
            Request writing = active;
            if (writing == null || writing.id != id || writing.target == null || writing.submitted) {
                return;
            }
            if (!writing.providerActive()) {
                finishRequest(writing, INTERRUPTED, true);
                return;
            }
            Uri target = writing.target;
            writing.target = null;
            Context context = writing.activity.getApplicationContext();
            try {
                WRITER.execute(() -> writeDocument(writing, context, target));
                writing.submitted = true;
                // A submitted worker owns admission until it returns, even
                // if Go retires the request or cancellation reaches Java.
                writing.preWriteWatch.stop();
            } catch (RejectedExecutionException busy) {
                finishRequest(writing, INTERRUPTED, true);
            }
        });
    }

    public static void cancel(long id) {
        if (ADMITTED.get() != id) {
            return;
        }
        MAIN.post(() -> {
            if (active != null && active.id == id) {
                finishRequest(active, INTERRUPTED, true);
            }
        });
    }

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        long id = getIntent().getLongExtra(REQUEST_ID, 0L);
        if (active == null || active.id != id) {
            finish();
            return;
        }
        if (savedInstanceState != null || active.activity != null) {
            finishRequest(active, INTERRUPTED, true);
            finish();
            return;
        }
        request = active;
        request.activity = this;
    }

    @Override
    protected void onResume() {
        super.onResume();
        if (request == null || request != active) {
            return;
        }
        if (!pickerState.needsLaunch()) {
            if (pickerState.awaitingReturnResult()) {
                // Result delivery around resume is not proof of cancellation.
                MAIN.removeCallbacks(recoverMissingResult);
                MAIN.postDelayed(recoverMissingResult, RESULT_RECOVERY_MS);
            }
            return;
        }
        try {
            Intent picker = new Intent(Intent.ACTION_CREATE_DOCUMENT)
                    .addCategory(Intent.CATEGORY_OPENABLE)
                    .setType(MIME)
                    .putExtra(Intent.EXTRA_TITLE, request.title)
                    .addFlags(WRITE_GRANT);
            request.title = null;
            // Do not dispatch the export to a third-party intent handler.
            List<ResolveInfo> handlers = getPackageManager().queryIntentActivities(picker,
                    PackageManager.MATCH_DEFAULT_ONLY | PackageManager.MATCH_SYSTEM_ONLY);
            if (handlers.size() != 1 || handlers.get(0).activityInfo == null) {
                finishRequest(request, LAUNCH_FAILED, true);
                return;
            }
            ResolveInfo handler = handlers.get(0);
            picker.setComponent(new ComponentName(handler.activityInfo.packageName, handler.activityInfo.name));
            if (!nativePickerStarting(request.id)) {
                finishRequest(request, INTERRUPTED, true);
                return;
            }
            startActivityForResult(picker, CREATE_DOCUMENT);
            pickerState.launched();
        } catch (RuntimeException | LinkageError failure) {
            finishRequest(request, LAUNCH_FAILED, true);
        }
    }

    @Override
    protected void onPause() {
        super.onPause();
        MAIN.removeCallbacks(recoverMissingResult);
        // Expected while the system picker is foregrounded, or on Home.
        pickerState.paused();
    }

    @Override
    protected void onActivityResult(int code, int result, Intent data) {
        super.onActivityResult(code, result, data);
        if (code != CREATE_DOCUMENT || request == null || request != active || !pickerState.receiveResult()) {
            return;
        }
        MAIN.removeCallbacks(recoverMissingResult);
        if (result == RESULT_CANCELED) {
            finishRequest(request, PICKER_CANCELLED, true);
            return;
        }
        try {
            Uri target = data == null ? null : data.getData();
            if (result != RESULT_OK || target == null || !ContentResolver.SCHEME_CONTENT.equals(target.getScheme())
                    || target.getAuthority() == null || (data.getFlags() & WRITE_GRANT) == 0
                    || DocumentsContract.isTreeUri(target) || !DocumentsContract.isDocumentUri(this, target)
                    || !hasCurrentWriteGrant(this, target)) {
                finishRequest(request, INTERRUPTED, true);
                return;
            }
            request.target = target;
            if (!nativePickerReady(request.id)) {
                finishRequest(request, INTERRUPTED, true);
            }
        } catch (RuntimeException | LinkageError failure) {
            finishRequest(request, INTERRUPTED, true);
        }
    }

    @Override
    protected void onDestroy() {
        MAIN.removeCallbacks(recoverMissingResult);
        if (request != null && request == active) {
            // Neither recreation nor a late callback may resume a retired export.
            finishRequest(request, INTERRUPTED, true);
        }
        super.onDestroy();
    }

    private static void writeDocument(Request writing, Context context, Uri target) {
        int result = INTERRUPTED;
        try {
            DocumentExportWriter.write(new DocumentExportWriter.Source() {
                @Override public boolean active() {
                    return writing.providerActive();
                }

                @Override public int next(byte[] chunk) {
                    return nativeChunk(writing.id, chunk);
                }
            }, () -> openForWrite(writing, context, target));
            if (writing.providerActive()) {
                result = CLOSED;
            }
        } catch (IOException | RuntimeException | LinkageError failure) {
            // Provider exceptions may contain the URI or other private metadata.
        } finally {
            int outcome = result;
            MAIN.post(() -> {
                try {
                    finishRequest(writing, outcome, false);
                } finally {
                    ADMITTED.compareAndSet(writing.id, 0L);
                }
            });
        }
    }

    private static boolean hasCurrentWriteGrant(Context context, Uri target) {
        // A result flag alone does not grant access. Android can confirm the
        // current UID's grant, but not which operation originally supplied it.
        return context.checkUriPermission(target, Process.myPid(), Process.myUid(), WRITE_GRANT)
                == PackageManager.PERMISSION_GRANTED;
    }

    private static OutputStream openForWrite(Request writing, Context context, Uri target) throws IOException {
        if (!hasCurrentWriteGrant(context, target) || !writing.providerActive()) {
            throw new IOException();
        }
        // The trusted system CREATE_DOCUMENT flow supplies a new document.
        // SAF offers no exclusive-create flag or proof of provider-side novelty.
        ParcelFileDescriptor descriptor = context.getContentResolver().openFileDescriptor(target, "w", writing.signal);
        if (descriptor == null) {
            throw new IOException();
        }
        return new ParcelFileDescriptor.AutoCloseOutputStream(descriptor);
    }

    private static void finishRequest(Request finished, int outcome, boolean cancelProvider) {
        if (active != finished) {
            return;
        }
        active = null;
        finished.retired = true;
        finished.preWriteWatch.stop();
        finished.title = null;
        finished.target = null;
        if (finished.submitted && cancelProvider) {
            cancelSignal(finished.signal);
        }
        report(finished.id, outcome);
        DocumentExportPickerActivity activity = finished.activity;
        finished.activity = null;
        if (activity != null) {
            MAIN.removeCallbacks(activity.recoverMissingResult);
            if (!activity.isFinishing() && !activity.isDestroyed()) {
                if (activity.pickerState.childPending()) {
                    try {
                        activity.finishActivity(CREATE_DOCUMENT);
                    } catch (RuntimeException ignored) {
                        // The picker may already be gone.
                    }
                }
                activity.finish();
            }
        }
        if (!finished.submitted) {
            ADMITTED.compareAndSet(finished.id, 0L);
        }
    }

    private static boolean requestActive(long id) {
        try {
            return nativeRequestActive(id);
        } catch (LinkageError ignored) {
            // This probe can retire a request, but cannot authorize a write.
            return false;
        }
    }

    private static void report(long id, int result) {
        try {
            nativeReport(id, result);
        } catch (LinkageError ignored) {
            // Go can still retire the request via its deadline.
        }
    }

    private static ThreadPoolExecutor worker(String name) {
        return new ThreadPoolExecutor(0, 1, 30, TimeUnit.SECONDS, new SynchronousQueue<>(),
                task -> new Thread(task, name));
    }

    private static void cancelSignal(CancellationSignal signal) {
        try {
            CANCEL.execute(() -> {
                try {
                    signal.cancel();
                } catch (RuntimeException ignored) {
                    // No provider diagnostic crosses the boundary.
                }
            });
        } catch (RejectedExecutionException ignored) {
            // A blocked Binder cancellation is not allowed to build a queue.
        }
    }
}
