package org.julianfamily.keepassgo;

import java.util.List;

final class AndroidAppAssociationRequest {
    private static final String TARGET_PREFIX = "androidapp://";

    private AndroidAppAssociationRequest() {
    }

    static boolean shouldOffer(String rawTarget, List<String> entryTargets) {
        String target = normalizeTarget(rawTarget);
        if (target.isEmpty()) {
            return false;
        }
        if (entryTargets != null) {
            for (String entryTarget : entryTargets) {
                if (target.equals(entryTarget == null ? "" : entryTarget.trim())) {
                    return false;
                }
            }
        }
        return true;
    }

    static boolean isValidTarget(String rawTarget) {
        return !normalizeTarget(rawTarget).isEmpty();
    }

    static String encode(String rawEntryID, String rawTarget) {
        String entryID = rawEntryID == null ? "" : rawEntryID.trim();
        String target = normalizeTarget(rawTarget);
        if (entryID.isEmpty() || entryID.indexOf('\n') >= 0 || entryID.indexOf('\r') >= 0) {
            throw new IllegalArgumentException("A valid entry ID is required");
        }
        if (target.isEmpty()) {
            throw new IllegalArgumentException("A valid Android app target is required");
        }
        return entryID + "\n" + target;
    }

    private static String normalizeTarget(String rawTarget) {
        String target = rawTarget == null ? "" : rawTarget.trim();
        if (!target.startsWith(TARGET_PREFIX)) {
            return "";
        }
        String packageName = target.substring(TARGET_PREFIX.length());
        return validPackageName(packageName) ? target : "";
    }

    private static boolean validPackageName(String packageName) {
        String[] parts = packageName.split("\\.", -1);
        if (parts.length < 2) {
            return false;
        }
        for (String part : parts) {
            if (part.isEmpty() || !isAsciiLetter(part.charAt(0))) {
                return false;
            }
            for (int i = 1; i < part.length(); i++) {
                char character = part.charAt(i);
                if (!isAsciiLetter(character) && (character < '0' || character > '9') && character != '_') {
                    return false;
                }
            }
        }
        return true;
    }

    private static boolean isAsciiLetter(char character) {
        return character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z';
    }
}
