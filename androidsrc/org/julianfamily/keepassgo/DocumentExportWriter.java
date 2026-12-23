package org.julianfamily.keepassgo;

import java.io.IOException;
import java.io.OutputStream;
import java.util.Arrays;

/** Provider I/O only: the active source is granted by the Go caller's acknowledgement. */
final class DocumentExportWriter {
    static final int CHUNK_BYTES = 32 * 1024;
    static final int MAX_BYTES = 10 * 1024 * 1024;

    interface Source {
        boolean active();
        int next(byte[] chunk);
    }

    interface Destination {
        OutputStream open() throws IOException;
    }

    private DocumentExportWriter() {}

    // Success means all writes and close returned successfully.
    static void write(Source source, Destination destination) throws IOException {
        byte[] chunk = new byte[CHUNK_BYTES];
        int remaining = MAX_BYTES;
        checkActive(source);
        try (OutputStream output = destination.open()) {
            while (true) {
                checkActive(source);
                try {
                    int size = source.next(chunk);
                    if (size < 0 || size > chunk.length || size > remaining) {
                        throw new IOException();
                    }
                    checkActive(source);
                    if (size == 0) {
                        break;
                    }
                    output.write(chunk, 0, size);
                    remaining -= size;
                } finally {
                    Arrays.fill(chunk, (byte) 0);
                }
            }
        }
    }

    private static void checkActive(Source source) throws IOException {
        if (!source.active()) {
            throw new IOException();
        }
    }
}
