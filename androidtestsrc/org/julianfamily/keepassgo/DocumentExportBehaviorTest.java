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
