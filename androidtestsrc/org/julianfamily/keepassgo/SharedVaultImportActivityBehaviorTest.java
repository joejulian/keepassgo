package org.julianfamily.keepassgo;

import android.content.ClipData;
import android.content.Intent;
import android.net.Uri;

import java.util.ArrayList;
import java.util.Arrays;

/** Run runAll() from Android instrumentation; the SDK stub jar cannot run Intents. */
public final class SharedVaultImportActivityBehaviorTest {
    private static final Uri FIRST = Uri.parse("content://example.invalid/bellagio.kdbx");
    private static final Uri SECOND = Uri.parse("content://example.invalid/mirage.kdbx");

    public static void runAll() {
        Intent mirrored = send(FIRST);
        mirrored.setClipData(clip(FIRST));
        expect(FIRST, mirrored);

        Intent clipOnly = new Intent(Intent.ACTION_SEND);
        clipOnly.setClipData(clip(FIRST));
        expect(FIRST, clipOnly);

        Intent view = new Intent(Intent.ACTION_VIEW, FIRST);
        expect(FIRST, view);
        view.setClipData(clip(SECOND));
        expectRejected(view);

        Intent conflict = send(FIRST);
        conflict.setClipData(clip(SECOND));
        expectRejected(conflict);

        Intent multiClip = send(FIRST);
        ClipData twoItems = clip(FIRST);
        twoItems.addItem(new ClipData.Item(FIRST));
        multiClip.setClipData(twoItems);
        expectRejected(multiClip);

        Intent multiStream = new Intent(Intent.ACTION_SEND_MULTIPLE);
        multiStream.putParcelableArrayListExtra(Intent.EXTRA_STREAM,
                new ArrayList<>(Arrays.asList(FIRST, FIRST)));
        multiStream.setClipData(clip(FIRST));
        expectRejected(multiStream);
        multiStream.putParcelableArrayListExtra(Intent.EXTRA_STREAM,
                new ArrayList<>(Arrays.asList(FIRST)));
        expect(FIRST, multiStream);

        Intent nested = send(FIRST);
        nested.setClipData(ClipData.newIntent("Ocean's crew", new Intent(Intent.ACTION_VIEW, SECOND)));
        expectRejected(nested);
    }

    private static Intent send(Uri uri) {
        return new Intent(Intent.ACTION_SEND).putExtra(Intent.EXTRA_STREAM, uri);
    }

    private static ClipData clip(Uri uri) {
        return ClipData.newRawUri("Ocean's vault", uri);
    }

    private static void expect(Uri expected, Intent intent) {
        if (!expected.equals(SharedVaultImportActivity.resolveSharedUri(intent))) {
            throw new AssertionError("expected the single shared item");
        }
    }

    private static void expectRejected(Intent intent) {
        try {
            SharedVaultImportActivity.resolveSharedUri(intent);
        } catch (SharedVaultImportActivity.MultipleShareItems expected) {
            return;
        }
        throw new AssertionError("accepted an ambiguous share");
    }

    /*
     * Integration harness (isolated app state, different-UID fixture sender):
     * Use an unexported grantUriPermissions provider and explicitly send
     * ACTION_SEND with EXTRA_STREAM, mirrored ClipData and READ_URI_PERMISSION
     * only. Return a temporary file or a pipe with synthetic payload. Gate
     * query, openTypedAssetFile and pipe EOF independently with latches.
     *
     * 1. Hold query, then force a receiver configuration recreation (e.g.
     *    change locale; orientation is handled in the manifest). Release
     *    query and finish the stream within 45 s. Open must still have the
     *    read grant; assert one query/open, one .item and one notification.
     * 2. For each of query, open and read, stall past 45 s. Expect the timeout
     *    and receiver finish before releasing the latch. For query/open observe
     *    cancellation on the provider's signal. For read leave the pipe open:
     *    timeout must not require the blocked read to return. Repeat a share
     *    while stalled; expect busy and no second provider call. Release the
     *    original stall; assert no .item, no notification, and partial cleanup.
     * 3. To test a blocked cancellation call deterministically, in an
     *    instrumented build gate the cancellation runnable immediately before
     *    signal.cancel(). Release the copy latch first; shares must still fail
     *    busy until the cancellation latch is released. Neither lane should
     *    spawn a second thread. Repeat with receiver finish instead of
     *    deadline; assert no late publication or result on a later receiver.
     * 4. Use distinct canaries in URI paths, metadata and provider exceptions;
     *    inspect the app's import logs for none of them. Check that no
     *    persistable grants were taken and the temporary read grant disappears
     *    when the activity grant lifetime ends.
     */
}
