package org.julianfamily.keepassgo;

import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.OutputStream;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.Arrays;

public final class DocumentExportBehaviorTest {
    public static void main(String[] args) throws Exception {
        pickerPausesButDoesNotRelaunch();
        returnedResultCanPrecedePause();
        preWriteWatchRecoversWithoutCancellation();
        stoppedWatchCannotInterfereWithProviderOrReplacement();
        rejectedWatchSchedulingAbandonsPreWrite();
        neverOpensBeforeAck();
        writesChunksAndClosesOnce();
        checksRetirementAfterCopy();
        writeAndCloseFailuresAreNotSuccess();
        rejectsOverBudgetSource();
        manifestKeepsTheTrampolinePrivate();
    }

    private static void pickerPausesButDoesNotRelaunch() {
        DocumentExportPickerState picker = new DocumentExportPickerState();
        check(picker.needsLaunch() && !picker.receiveResult(), "Bellagio accepted a result before launch");
        picker.launched();
        picker.paused();
        check(!picker.needsLaunch() && picker.awaitingReturnResult() && picker.childPending(),
                "Bellagio pause must keep its one in-flight picker");
        check(picker.receiveResult() && !picker.awaitingReturnResult() && !picker.childPending(),
                "Bellagio result must end the return recovery window");
        picker.paused();
        check(!picker.receiveResult() && !picker.needsLaunch(), "Bellagio accepted a duplicate result");
    }

    private static void returnedResultCanPrecedePause() {
        DocumentExportPickerState picker = new DocumentExportPickerState();
        picker.launched();
        check(picker.receiveResult(), "Mirage lost a fast picker result");
    }

    private static void preWriteWatchRecoversWithoutCancellation() {
        WatchQueue queue = new WatchQueue();
        boolean[] goActive = {true};
        int[] abandoned = {0};
        DocumentExportPreWriteWatch watch = new DocumentExportPreWriteWatch(
                queue::post, queue::remove, () -> goActive[0], () -> abandoned[0]++);
        check(watch.start(), "Tess could not watch the pending export");
        queue.tick(); // Go has not timed out yet.
        check(abandoned[0] == 0 && queue.pending != null, "Tess abandoned a live request or stopped watching it");
        goActive[0] = false; // Go retired it, but no Java cancellation was delivered.
        queue.tick();
        check(abandoned[0] == 1 && queue.pending == null, "Tess did not recover the abandoned pre-write slot");
        watch.run();
        check(abandoned[0] == 1, "Tess ran recovery again after retirement");
    }

    private static void stoppedWatchCannotInterfereWithProviderOrReplacement() {
        WatchQueue queue = new WatchQueue();
        DocumentExportPreWriteWatch writing = new DocumentExportPreWriteWatch(
                queue::post, queue::remove, () -> false,
                () -> { throw new AssertionError("Linus tried to retire a submitted provider via pre-write recovery"); });
        check(writing.start(), "Linus could not watch the pending export");
        Runnable staleCheck = queue.pending;
        writing.stop(); // The provider is submitted; only its completion may release admission.
        check(queue.pending == null, "Linus kept a pre-write check after provider submission");
        staleCheck.run();

        DocumentExportPreWriteWatch next = new DocumentExportPreWriteWatch(
                queue::post, queue::remove, () -> true,
                () -> { throw new AssertionError("Rusty's live replacement was retired"); });
        check(next.start(), "Rusty could not watch the replacement export");
        staleCheck.run();
        check(queue.pending == next, "Linus's stale callback changed the replacement's watch");
        next.stop();
    }

    private static void rejectedWatchSchedulingAbandonsPreWrite() {
        WatchQueue queue = new WatchQueue();
        int[] abandoned = {0};
        DocumentExportPreWriteWatch watch = new DocumentExportPreWriteWatch(
                queue::post, queue::remove, () -> true, () -> abandoned[0]++);
        queue.accepting = false;
        check(!watch.start() && abandoned[0] == 1, "Saul started an activity without scheduling recovery");
    }

    private static final class WatchQueue {
        Runnable pending;
        boolean accepting = true;

        boolean post(Runnable check) {
            if (!accepting) {
                return false;
            }
            check(pending == null, "The Ocean crew queued more than one recovery check");
            pending = check;
            return true;
        }

        void remove(Runnable check) {
            if (pending == check) {
                pending = null;
            }
        }

        void tick() {
            check(pending != null, "The Ocean crew expected a recovery check");
            Runnable check = pending;
            pending = null;
            check.run();
        }
    }

    private static void neverOpensBeforeAck() throws IOException {
        Source source = new Source();
        source.active = false;
        expectIOException(() -> DocumentExportWriter.write(source, () -> {
            throw new AssertionError("Tess opened the destination before acknowledgement");
        }));
    }

    private static void writesChunksAndClosesOnce() throws IOException {
        Source source = new Source();
        ByteArrayOutputStream data = new ByteArrayOutputStream();
        int[] closed = {0};
        DocumentExportWriter.write(source, () -> new OutputStream() {
            @Override public void write(int value) {
                throw new AssertionError("Rusty should write bounded chunks");
            }

            @Override public void write(byte[] chunk, int offset, int size) {
                data.write(chunk, offset, size);
            }

            @Override public void close() {
                closed[0]++;
            }
        });
        check(Arrays.equals(data.toByteArray(), new byte[] {'D', 'L'}), "Rusty lost or duplicated bytes");
        check(closed[0] == 1, "Rusty did not close exactly once");
        check(source.scratch[0] == 0, "Rusty retained bytes in scratch");
    }

    private static void checksRetirementAfterCopy() throws IOException {
        Source source = new Source();
        source.retireOnCopy = true;
        int[] closed = {0};
        expectIOException(() -> DocumentExportWriter.write(source, () -> new OutputStream() {
            @Override public void write(int value) {
                throw new AssertionError("Linus wrote after the request retired");
            }

            @Override public void close() {
                closed[0]++;
            }
        }));
        check(closed[0] == 1 && source.scratch[0] == 0, "Linus did not clean up the retired write");
    }

    private static void writeAndCloseFailuresAreNotSuccess() throws IOException {
        for (boolean failWrite : new boolean[] {true, false}) {
            Source source = new Source();
            int[] closed = {0};
            expectIOException(() -> DocumentExportWriter.write(source, () -> new OutputStream() {
                @Override public void write(int value) throws IOException {
                    if (failWrite) {
                        throw new IOException("Reuben's private provider metadata");
                    }
                }

                @Override public void close() throws IOException {
                    closed[0]++;
                    check(source.scratch[0] == 0, "Reuben retained bytes while closing");
                    if (!failWrite) {
                        throw new IOException("Reuben's private provider metadata");
                    }
                }
            }));
            check(closed[0] == 1, "Reuben did not close exactly once after failure");
            check(source.scratch[0] == 0, "Reuben retained bytes after failure");
        }
    }

    private static void rejectsOverBudgetSource() throws IOException {
        int[] written = {0};
        expectIOException(() -> DocumentExportWriter.write(new DocumentExportWriter.Source() {
            @Override public boolean active() {
                return true;
            }

            @Override public int next(byte[] chunk) {
                return chunk.length;
            }
        }, () -> new OutputStream() {
            @Override public void write(int value) {
                throw new AssertionError("Basher should write bounded chunks");
            }

            @Override public void write(byte[] chunk, int offset, int size) {
                written[0] += size;
            }
        }));
        check(written[0] == DocumentExportWriter.MAX_BYTES, "Basher exceeded the byte budget");
    }

    private static void manifestKeepsTheTrampolinePrivate() throws IOException {
        String manifest = Files.readString(Path.of("android/application_snippets.xml"));
        int name = manifest.indexOf("android:name=\"org.julianfamily.keepassgo.DocumentExportPickerActivity\"");
        check(name >= 0, "Saul could not find the export activity");
        String entry = manifest.substring(manifest.lastIndexOf("<activity", name), manifest.indexOf('>', name) + 1);
        check(entry.contains("android:exported=\"false\"") && entry.endsWith("/>"),
                "Saul exposed an entry point into the private activity");
        check(!entry.contains("android:noHistory=\"true\""),
                "Saul's activity must survive the ordinary child picker transition");
        check(Files.readString(Path.of("android/manifest_snippets.xml")).contains("android.intent.action.CREATE_DOCUMENT"),
                "Saul could not discover the system create picker");
    }

    private static final class Source implements DocumentExportWriter.Source {
        boolean active = true;
        boolean retireOnCopy;
        int reads;
        byte[] scratch;

        @Override public boolean active() {
            return active;
        }

        @Override public int next(byte[] chunk) {
            scratch = chunk;
            if (reads == 2) {
                return 0;
            }
            check(chunk[0] == 0, "Danny's prior chunk was not cleared");
            chunk[0] = reads++ == 0 ? (byte) 'D' : (byte) 'L';
            active = !retireOnCopy;
            return 1;
        }
    }

    private interface IOCall {
        void run() throws IOException;
    }

    private static void expectIOException(IOCall call) throws IOException {
        try {
            call.run();
        } catch (IOException expected) {
            return;
        }
        throw new AssertionError("The Ocean crew expected an incomplete export");
    }

    private static void check(boolean condition, String message) {
        if (!condition) {
            throw new AssertionError(message);
        }
    }
}
