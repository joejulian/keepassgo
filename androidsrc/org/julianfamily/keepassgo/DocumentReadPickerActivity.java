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
import android.os.ParcelFileDescriptor;
import android.os.Process;
import android.provider.OpenableColumns;

import java.io.IOException;

/** Non-exported trampoline for a single transient document read. */
public final class DocumentReadPickerActivity extends Activity {
    private static final String REQUEST_ID = "document-read-request";
    private static final int PICK_DOCUMENT = 1;
    // Values shared with documentReadPhase in the Go broker.
    private static final int PICKER_LAUNCHED = 1;
    private static final int PROVIDER_OPENING = 2;
    private static final Handler MAIN = new Handler(Looper.getMainLooper());

    // This state, including Request.activity, belongs only to the main thread.
    private static Request active;
    private Request request;
    private boolean launched;
    private boolean pausedAfterLaunch;

    private static final class Request {
        final long id;
        final String mime;
        final CancellationSignal signal = new CancellationSignal();
        DocumentReadPickerActivity activity;
        boolean opening;

        Request(long id, String mime) {
            this.id = id;
            this.mime = mime;
        }
    }

    private static native void nativeProgress(long id, int phase);
    private static native void nativeFailure(long id, boolean cancelled);
    private static native boolean nativeDocument(long id, ParcelFileDescriptor descriptor, int fd, String name);

    public static void launch(Context context, long id, String mime) {
        MAIN.post(() -> {
            if (active != null) {
                fail(active, true);
            }
            Request next = new Request(id, mime);
            active = next;
            Intent intent = new Intent(context, DocumentReadPickerActivity.class);
            intent.putExtra(REQUEST_ID, id);
            intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_NO_ANIMATION);
            try {
                context.startActivity(intent);
            } catch (RuntimeException failure) {
                fail(next, false);
            }
        });
    }

    public static void cancel(long id) {
        MAIN.post(() -> {
            if (active != null && active.id == id) {
                fail(active, true);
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
            fail(active, true);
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
            // Android dispatches a normal activity result before resuming
            // this trampoline. Resuming it without a result after a pause
            // means the picker is gone, not that the caller merely hit Home.
            if (pausedAfterLaunch) {
                fail(request, true);
            }
            return;
        }
        Intent pick = new Intent(Intent.ACTION_GET_CONTENT)
                .setType(request.mime)
                .addCategory(Intent.CATEGORY_OPENABLE);
        try {
            startActivityForResult(Intent.createChooser(pick, null), PICK_DOCUMENT);
            launched = true;
            nativeProgress(request.id, PICKER_LAUNCHED);
        } catch (RuntimeException | LinkageError failure) {
            fail(request, false);
        }
    }

    @Override
    protected void onPause() {
        super.onPause();
        pausedAfterLaunch |= launched;
    }

    @Override
    protected void onActivityResult(int code, int result, Intent data) {
        super.onActivityResult(code, result, data);
        Request reading = request;
        if (code != PICK_DOCUMENT || reading == null || reading != active || reading.opening) {
            return;
        }
        if (result != RESULT_OK) {
            fail(reading, true);
            return;
        }
        Uri uri = data == null ? null : data.getData();
        if (!hasReadGrant(data, uri)) {
            fail(reading, false);
            return;
        }
        reading.opening = true;
        // Keep the trampoline alive while the provider opens so its
        // temporary grant is still held. No URI is sent to Go or saved.
        ContentResolver resolver = getApplicationContext().getContentResolver();
        try {
            nativeProgress(reading.id, PROVIDER_OPENING);
            new Thread(() -> openDocument(reading, resolver, uri), "document-provider").start();
        } catch (RuntimeException | LinkageError failure) {
            fail(reading, false);
        }
    }

    private boolean hasReadGrant(Intent result, Uri uri) {
        int read = Intent.FLAG_GRANT_READ_URI_PERMISSION;
        if (uri == null || !ContentResolver.SCHEME_CONTENT.equals(uri.getScheme())
                || uri.getAuthority() == null || (result.getFlags() & read) == 0) {
            return false;
        }
        // Use the selection's URI grant, not ambient access to a provider.
        try {
            return checkUriPermission(uri, Process.myPid(), Process.myUid(), read)
                    == PackageManager.PERMISSION_GRANTED;
        } catch (RuntimeException failure) {
            return false;
        }
    }

    @Override
    protected void onDestroy() {
        if (request != null && request == active) {
            fail(request, true);
        }
        super.onDestroy();
    }

    private static void openDocument(Request reading, ContentResolver resolver, Uri uri) {
        ParcelFileDescriptor descriptor = null;
        try {
            String name = displayName(resolver, uri, reading.signal);
            descriptor = resolver.openFileDescriptor(uri, "r", reading.signal);
            if (descriptor == null) {
                throw new IOException();
            }
            reading.signal.throwIfCanceled();
            if (nativeDocument(reading.id, descriptor, descriptor.getFd(), name)) {
                descriptor = null; // The Go stream now owns and closes it.
            }
            MAIN.post(() -> finishRequest(reading, false));
        } catch (IOException | RuntimeException | LinkageError failure) {
            MAIN.post(() -> fail(reading, reading.signal.isCanceled()));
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

    private static String displayName(ContentResolver resolver, Uri uri, CancellationSignal signal) {
        String column = OpenableColumns.DISPLAY_NAME;
        try (Cursor cursor = resolver.query(uri, new String[]{column}, null, null, null, signal)) {
            if (cursor != null && cursor.moveToFirst()) {
                int index = cursor.getColumnIndex(column);
                if (index >= 0) {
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

    private static void fail(Request failed, boolean cancelled) {
        if (active != failed) {
            return;
        }
        try {
            nativeFailure(failed.id, cancelled);
        } catch (LinkageError ignored) {
            // A missing bridge cannot resume the request; let Go expire it.
        } finally {
            finishRequest(failed, true);
        }
    }

    private static void finishRequest(Request finished, boolean cancelProvider) {
        if (active != finished) {
            return;
        }
        active = null;
        DocumentReadPickerActivity activity = finished.activity;
        finished.activity = null;
        if (activity != null && !activity.isFinishing() && !activity.isDestroyed()) {
            if (!finished.opening && activity.launched) {
                activity.finishActivity(PICK_DOCUMENT);
            }
            activity.finish();
        }
        if (cancelProvider && finished.opening) {
            // Binder cancellation can block; never wait for a provider on
            // the main thread, including when the originating view is gone.
            new Thread(() -> {
                try {
                    finished.signal.cancel();
                } catch (RuntimeException ignored) {
                    // The Go slot is already retired; late descriptors are closed.
                }
            }, "document-provider-cancel").start();
        }
    }
}
