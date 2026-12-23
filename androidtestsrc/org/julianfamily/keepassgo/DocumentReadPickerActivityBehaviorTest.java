package org.julianfamily.keepassgo;

import java.nio.file.Files;
import java.nio.file.Path;

public final class DocumentReadPickerActivityBehaviorTest {
    public static void main(String[] args) throws Exception {
        // The host Java seam has no Android lifecycle or JNI runtime. Check the
        // production call sites, including the early exit before each side effect.
        String source = Files.readString(Path.of(
                "androidsrc/org/julianfamily/keepassgo/DocumentReadPickerActivity.java"));

        String queuedLaunch = section(source, "MAIN.post(() -> {", "public static void cancel(");
        require(queuedLaunch, """
                if (!nativePickerActive(id)) {
                    finishRequest(next, true);
                    return;
                }
                context.startActivity(intent);
                """, "Ocean's retired queued request must not start the trampoline");

        String resume = section(source, "protected void onResume()", "protected void onPause()");
        require(resume, """
                if (!nativePickerActive(request.id)) {
                    finishRequest(request, true);
                    return;
                }
                startActivityForResult(chooser, PICK_DOCUMENT);
                """, "Ocean's retired trampoline must finish without starting the chooser");

        String open = section(source, "private static void openDocument(", "private static String displayName(");
        String denyWithoutGrant = """
                if (!hasCurrentReadGrant(context, uri)) {
                    MAIN.post(() -> fail(reading, NO_READ_GRANT));
                    return;
                }
                """;
        int metadata = open.indexOf("String name = displayName(resolver, uri, reading);");
        if (metadata < 0) {
            throw new AssertionError("The Bellagio display name lookup is missing");
        }
        require(open.substring(0, metadata), denyWithoutGrant,
                "The Bellagio metadata lookup must not run without a grant");
        require(open.substring(metadata), "String name = displayName(resolver, uri, reading);"
                        + " reading.checkActive(); " + denyWithoutGrant
                        + " reading.checkActive(); descriptor = resolver.openFileDescriptor(uri, \"r\", reading.signal);",
                "A grant lost during the Bellagio metadata lookup must prevent descriptor open");
    }

    private static String section(String source, String start, String end) {
        int from = source.indexOf(start);
        int to = source.indexOf(end, from + 1);
        if (from < 0 || to < 0) {
            throw new AssertionError("The Ocean crew could not find the picker path: " + start);
        }
        return source.substring(from, to);
    }

    private static void require(String source, String expected, String message) {
        if (!source.replaceAll("\\s+", " ").contains(expected.strip().replaceAll("\\s+", " "))) {
            throw new AssertionError(message);
        }
    }
}
