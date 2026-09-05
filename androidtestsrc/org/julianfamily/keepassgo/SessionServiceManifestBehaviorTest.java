package org.julianfamily.keepassgo;

import java.nio.file.Files;
import java.nio.file.Path;

public final class SessionServiceManifestBehaviorTest {
    private static final String SERVICE_NAME =
            "android:name=\"org.julianfamily.keepassgo.KeePassGOSessionService\"";

    public static void main(String[] args) throws Exception {
        String manifest = Files.readString(Path.of("android/application_snippets.xml"));
        int nameIndex = manifest.indexOf(SERVICE_NAME);
        if (nameIndex < 0) {
            throw new AssertionError("The Ocean crew could not find the KeePassGO session service");
        }

        int declarationStart = manifest.lastIndexOf("<service", nameIndex);
        int declarationEnd = manifest.indexOf('>', nameIndex);
        if (declarationStart < 0 || declarationEnd < 0) {
            throw new AssertionError("The Bellagio session service declaration is incomplete");
        }

        String declaration = manifest.substring(declarationStart, declarationEnd + 1);
        if (!declaration.contains("android:stopWithTask=\"false\"")) {
            throw new AssertionError(
                    "The Bellagio vault session service must survive removal of the KeePassGO task"
            );
        }
    }
}
