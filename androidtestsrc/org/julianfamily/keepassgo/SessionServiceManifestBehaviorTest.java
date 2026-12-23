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

        String passkeyActivity =
                "android:name=\"org.julianfamily.keepassgo.KeePassGOPasskeyActivity\"";
        int passkeyIndex = manifest.indexOf(passkeyActivity);
        if (passkeyIndex < 0) {
            throw new AssertionError("The Ocean crew could not find the passkey activity");
        }
        int passkeyStart = manifest.lastIndexOf("<activity", passkeyIndex);
        int passkeyEnd = manifest.indexOf('>', passkeyIndex);
        String passkeyDeclaration = manifest.substring(passkeyStart, passkeyEnd + 1);
        if (!passkeyDeclaration.contains("android:exported=\"false\"")
                || !passkeyDeclaration.contains("android:excludeFromRecents=\"true\"")) {
            throw new AssertionError(
                    "The Bellagio passkey activity must be private and excluded from recents"
            );
        }

        String documentActivity =
                "android:name=\"org.julianfamily.keepassgo.DocumentReadPickerActivity\"";
        int documentIndex = manifest.indexOf(documentActivity);
        if (documentIndex < 0) {
            throw new AssertionError("The Ocean crew could not find the one-shot document activity");
        }
        int documentStart = manifest.lastIndexOf("<activity", documentIndex);
        int documentEnd = manifest.indexOf('>', documentIndex);
        String documentDeclaration = manifest.substring(documentStart, documentEnd + 1);
        if (!documentDeclaration.contains("android:exported=\"false\"")
                || !documentDeclaration.contains("android:excludeFromRecents=\"true\"")
                || documentDeclaration.contains("android:noHistory")
                || !documentDeclaration.endsWith("/>")) {
            throw new AssertionError(
                    "The one-shot document activity must be private and survive until the picker returns"
            );
        }

        if (!manifest.contains("android:name=\"asset_statements\"")
                || !manifest.contains("android:resource=\"@string/keepassgo_asset_statements\"")) {
            throw new AssertionError("The passkey relying party must be declared in app metadata");
        }
        String strings = Files.readString(Path.of("android/res/values/strings.xml"));
        if (!strings.contains("https://keepassgo.com/.well-known/assetlinks.json")) {
            throw new AssertionError("The passkey asset statement must use the KeePassGO RP ID");
        }
    }
}
