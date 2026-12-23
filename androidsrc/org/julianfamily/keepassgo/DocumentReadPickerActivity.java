package org.julianfamily.keepassgo;

import android.app.Activity;
import android.content.ContentResolver;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.database.Cursor;
import android.net.Uri;
import android.os.Bundle;
import android.os.CancellationSignal;
import android.os.Handler;
import android.os.Looper;
import android.os.OperationCanceledException;
import android.os.ParcelFileDescriptor;
import android.os.Process;
import android.provider.OpenableColumns;

import java.io.IOException;
import java.util.concurrent.RejectedExecutionException;
import java.util.concurrent.SynchronousQueue;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;

/** Non-exported trampoline for a single transient document read. */
public final class DocumentReadPickerActivity extends Activity {
    private static final String REQUEST_ID = "document-read-request";
    private static final int PICK_DOCUMENT = 1;
    // Values shared with documentReadPhase in the Go broker.
    private static final int PICKER_TRANSITION = 1;
    private static final int PROVIDER_OPENING = 2;
    // Values shared with the Go nativeFailure callback.
    private static final int CANCELLED = 0;
    private static final int LAUNCH_FAILED = 1;
    private static final int RESULT_LOST = 2;
    private static final int NO_READ_GRANT = 3;
    private static final int PROVIDER_FAILED = 4;
    private static final int BUSY = 5;
    private static final long RESULT_RECOVERY_MS = 2_000;
    private static final Handler MAIN = new Handler(Looper.getMainLooper());
    private static final ThreadPoolExecutor OPEN = singleWorker("document-provider");
    private static final ThreadPoolExecutor CANCEL = singleWorker("document-provider-cancel");

    // This state, including Request.activity, belongs only to the main thread.
    private static Request active;
    private Request request;
    private boolean launched;
    private boolean pausedAfterLaunch;
    private final Runnable recoverMissingResult = () -> {
        if (request != null && request == active && !request.opening) {
            fail(request, RESULT_LOST);
        }
    };

    private static final class Request {
        final long id;
        final String mime;
        final CancellationSignal signal = new CancellationSignal();
        DocumentReadPickerActivity activity;
        boolean opening;
        boolean providerSubmitted;
        volatile boolean retired;

        Request(long id, String mime) {
            this.id = id;
            this.mime = mime;
        }

        void checkActive() {
            if (retired || !nativeProviderActive(id)) {
                throw new OperationCanceledException();
            }
        }
    }

    private static native boolean nativeProgress(long id, int phase);
    private static native boolean nativePickerActive(long id);
    private static native boolean nativeProviderActive(long id);
    private static native void nativeFailure(long id, int failure);
    private static native boolean nativeDocument(long id, ParcelFileDescriptor descriptor, int fd, String name);

    public static void launch(Context context, long id, String mime) {
        MAIN.post(() -> {
            if (active != null) {
                reportFailure(id, BUSY);
                return;
            }
            Request next = new Request(id, mime);
            active = next;
            try {
                Intent intent = new Intent(context, DocumentReadPickerActivity.class);
                intent.putExtra(REQUEST_ID, id);
                intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_NO_ANIMATION);
                // The queued Java cancel may not have run yet.
                if (!nativePickerActive(id)) {
                    finishRequest(next, true);
                    return;
                }
                context.startActivity(intent);
            } catch (RuntimeException | LinkageError failure) {
                fail(next, LAUNCH_FAILED);
            }
        });
    }

    public static void cancel(long id) {
        MAIN.post(() -> {
            if (active != null && active.id == id) {
                fail(active, CANCELLED);
            }
        });
    }

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        long id = getIntent().getLongExtra(REQUEST_ID, 0);
        if (active == null || active.id != id) {
            finish();
            return;
        }
        if (savedInstanceState != null || active.activity != null) {
            // Never relaunch an orphaned or recreated request.
            fail(active, RESULT_LOST);
            finish();
            return;
        }
        request = active;
        request.activity = this;
    }

    @Override
    protected void onResume() {
        super.onResume();
        if (request == null || request != active || request.opening) {
            return;
        }
        if (launched) {
            // A resume after the child transition normally follows result
            // delivery. Allow a short recovery window rather than assuming
            // resume order proves either cancellation or a lost callback.
            if (pausedAfterLaunch) {
                MAIN.removeCallbacks(recoverMissingResult);
                MAIN.postDelayed(recoverMissingResult, RESULT_RECOVERY_MS);
            }
            return;
        }
        Intent pick = new Intent(Intent.ACTION_GET_CONTENT)
                .setType(request.mime)
                .addCategory(Intent.CATEGORY_OPENABLE);
        try {
            Intent chooser = Intent.createChooser(pick, null);
            if (!nativePickerActive(request.id)) {
                finishRequest(request, true);
                return;
            }
            startActivityForResult(chooser, PICK_DOCUMENT);
            launched = true;
        } catch (RuntimeException | LinkageError failure) {
            fail(request, LAUNCH_FAILED);
        }
    }

    @Override
    protected void onPause() {
        super.onPause();
        MAIN.removeCallbacks(recoverMissingResult);
        if (launched && !pausedAfterLaunch && request != null && request == active && !request.opening) {
            pausedAfterLaunch = true;
            // This acknowledges the child-activity transition, not proof
            // that a chooser became visible. Go retains a result deadline.
            try {
                nativeProgress(request.id, PICKER_TRANSITION);
            } catch (LinkageError failure) {
                fail(request, LAUNCH_FAILED);
            }
        }
    }

    @Override
    protected void onActivityResult(int code, int result, Intent data) {
        super.onActivityResult(code, result, data);
        Request reading = request;
        if (code != PICK_DOCUMENT || reading == null || reading != active || reading.opening) {
            return;
        }
        MAIN.removeCallbacks(recoverMissingResult);
        if (result != RESULT_OK) {
            fail(reading, CANCELLED);
            return;
        }
        Uri uri = data == null ? null : data.getData();
        if (uri == null || !ContentResolver.SCHEME_CONTENT.equals(uri.getScheme())
                || uri.getAuthority() == null
                || (data.getFlags() & Intent.FLAG_GRANT_READ_URI_PERMISSION) == 0) {
            fail(reading, NO_READ_GRANT);
            return;
        }
        reading.opening = true;
        // Keep the trampoline alive while the provider opens. The URI is
        // used only by the bounded provider worker; it is never sent to Go.
        Context context = getApplicationContext();
        try {
            // Go can retire the request before its posted cancel reaches MAIN.
            if (!nativeProgress(reading.id, PROVIDER_OPENING)) {
                finishRequest(reading, true);
                return;
            }
            OPEN.execute(() -> openDocument(reading, context, uri));
            reading.providerSubmitted = true;
        } catch (RejectedExecutionException busy) {
            fail(reading, BUSY);
        } catch (RuntimeException | LinkageError failure) {
            fail(reading, PROVIDER_FAILED);
        }
    }

    private static boolean hasCurrentReadGrant(Context context, Uri uri) {
        // This checks a grant currently held by our UID. Android does not
        // identify which operation supplied it; the result flag alone
        // does not prove a new grant. Do not take, release or revoke grants.
        try {
            return context.checkUriPermission(uri, Process.myPid(), Process.myUid(),
                    Intent.FLAG_GRANT_READ_URI_PERMISSION)
                    == PackageManager.PERMISSION_GRANTED;
        } catch (RuntimeException failure) {
            return false;
        }
    }

    @Override
    protected void onDestroy() {
        MAIN.removeCallbacks(recoverMissingResult);
        if (request != null && request == active) {
            fail(request, request.opening ? PROVIDER_FAILED : RESULT_LOST);
        }
        super.onDestroy();
    }

    private static void openDocument(Request reading, Context context, Uri uri) {
        ParcelFileDescriptor descriptor = null;
        try {
            reading.checkActive();
            if (!hasCurrentReadGrant(context, uri)) {
                MAIN.post(() -> fail(reading, NO_READ_GRANT));
                return;
            }
            reading.checkActive();
            ContentResolver resolver = context.getContentResolver();
            // The provider metadata call may outlast the URI grant.
            String name = displayName(resolver, uri, reading);
            reading.checkActive();
            if (!hasCurrentReadGrant(context, uri)) {
                MAIN.post(() -> fail(reading, NO_READ_GRANT));
                return;
            }
            reading.checkActive();
            descriptor = resolver.openFileDescriptor(uri, "r", reading.signal);
            if (descriptor == null) {
                throw new IOException();
            }
            reading.checkActive();
            if (nativeDocument(reading.id, descriptor, descriptor.getFd(), name)) {
                descriptor = null; // The Go stream now owns and closes it.
            }
            MAIN.post(() -> finishRequest(reading, false));
        } catch (IOException | RuntimeException | LinkageError failure) {
            MAIN.post(() -> fail(reading, reading.retired ? CANCELLED : PROVIDER_FAILED));
        } finally {
            if (descriptor != null) {
                try {
                    descriptor.close();
                } catch (IOException | RuntimeException ignored) {
                    // There is no recipient for a rejected stream.
                }
            }
        }
    }

    private static String displayName(ContentResolver resolver, Uri uri, Request reading) {
        String column = OpenableColumns.DISPLAY_NAME;
        reading.checkActive();
        try (Cursor cursor = resolver.query(uri, new String[]{column}, null, null, null, reading.signal)) {
            reading.checkActive();
            if (cursor != null && cursor.moveToFirst()) {
                reading.checkActive();
                int index = cursor.getColumnIndex(column);
                if (index >= 0) {
                    reading.checkActive();
                    String name = cursor.getString(index);
                    if (name != null && name.length() <= 255) {
                        return name;
                    }
                }
            }
        } catch (RuntimeException ignored) {
            // Metadata is optional and never substitutes for the open grant.
        }
        return "";
    }

    private static void fail(Request failed, int failure) {
        if (active != failed) {
            return;
        }
        reportFailure(failed.id, failure);
        finishRequest(failed, true);
    }

    private static void reportFailure(long id, int failure) {
        try {
            nativeFailure(id, failure);
        } catch (LinkageError ignored) {
            // A missing bridge cannot resume the request; let Go expire it.
        }
    }

    private static ThreadPoolExecutor singleWorker(String name) {
        // One running task, no queued work. A wedged provider or Binder
        // cancellation cannot create another thread in either lane.
        return new ThreadPoolExecutor(0, 1, 30, TimeUnit.SECONDS, new SynchronousQueue<>(),
                task -> new Thread(task, name));
    }

    private static void finishRequest(Request finished, boolean cancelProvider) {
        if (active != finished) {
            return;
        }
        active = null;
        if (cancelProvider) {
            finished.retired = true;
            if (finished.providerSubmitted) {
                cancelProviderSignal(finished.signal);
            }
        }
        DocumentReadPickerActivity activity = finished.activity;
        finished.activity = null;
        if (activity != null) {
            MAIN.removeCallbacks(activity.recoverMissingResult);
            if (!activity.isFinishing() && !activity.isDestroyed()) {
                if (!finished.opening && activity.launched) {
                    try {
                        activity.finishActivity(PICK_DOCUMENT);
                    } catch (RuntimeException ignored) {
                        // Retire the trampoline even if its child is gone.
                    }
                }
                activity.finish();
            }
        }
    }

    private static void cancelProviderSignal(CancellationSignal signal) {
        // Binder cancellation can block. The request is already retired.
        try {
            CANCEL.execute(() -> {
                try {
                    signal.cancel();
                } catch (RuntimeException ignored) {
                    // Late descriptors still fail the broker handoff.
                }
            });
        } catch (RejectedExecutionException ignored) {
            // The cancellation lane is occupied. Keep the queue empty.
        }
    }
}
