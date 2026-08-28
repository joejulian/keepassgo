package org.julianfamily.keepassgo;

import java.util.List;

final class KeyboardFillSession {
    static final String OWN_PACKAGE = "org.julianfamily.keepassgo";

    enum Field {
        USERNAME,
        PASSWORD
    }

    private String targetPackage = "";
    private String selectedEntryID = "";

    void startInput(String rawPackageName) {
        String packageName = normalize(rawPackageName);
        if (!packageName.equals(targetPackage)) {
            selectedEntryID = "";
        }
        targetPackage = packageName;
        if (!hasExternalTarget()) {
            selectedEntryID = "";
        }
    }

    boolean select(String rawEntryID) {
        String entryID = normalize(rawEntryID);
        if (!hasExternalTarget() || entryID.isEmpty()) {
            selectedEntryID = "";
            return false;
        }
        selectedEntryID = entryID;
        return true;
    }

    String targetPackage() {
        return targetPackage;
    }

    String selectedEntryIDFor(String rawCurrentPackage) {
        return canUseTarget(rawCurrentPackage) ? selectedEntryID : "";
    }

    boolean canFill(String rawCurrentPackage, String rawEntryID, String value) {
        return canUseTarget(rawCurrentPackage)
                && selectedEntryID.equals(normalize(rawEntryID))
                && value != null
                && !value.isEmpty();
    }

    void entryUnavailable(String rawEntryID) {
        if (selectedEntryID.equals(normalize(rawEntryID))) {
            selectedEntryID = "";
        }
    }

    boolean hasExternalTarget() {
        return !targetPackage.isEmpty() && !OWN_PACKAGE.equals(targetPackage);
    }

    static String matchTarget(String rawPackageName) {
        String packageName = normalize(rawPackageName);
        if (packageName.isEmpty() || OWN_PACKAGE.equals(packageName)) {
            return "";
        }
        return "androidapp://" + packageName;
    }

    static String verifiedPackage(String rawReportedPackage, String[] packagesForUID) {
        String reportedPackage = normalize(rawReportedPackage);
        if (reportedPackage.isEmpty() || packagesForUID == null) {
            return "";
        }
        for (String packageName : packagesForUID) {
            if (reportedPackage.equals(packageName)) {
                return reportedPackage;
            }
        }
        return "";
    }

    static String valueFor(Field field, String username, String password) {
        if (field == Field.USERNAME) {
            return normalize(username).isEmpty() ? "" : username;
        }
        if (field == Field.PASSWORD) {
            return password == null ? "" : password;
        }
        return "";
    }

    static String fieldLabel(Field field) {
        return field == Field.PASSWORD ? "Password" : "Username";
    }

    static String entryLabel(String rawTitle, String rawUsername, List<String> path) {
        StringBuilder label = new StringBuilder();
        String title = normalizedLabelPart(rawTitle, 80);
        label.append(title.isEmpty() ? "Untitled entry" : title);

        String username = normalizedLabelPart(rawUsername, 64);
        if (!username.isEmpty()) {
            label.append(" (").append(username).append(")");
        }
        if (path != null && !path.isEmpty()) {
            label.append(" • ").append(normalizedLabelPart(String.join(" / ", path), 80));
        }
        return normalizedLabelPart(label.toString(), 180);
    }

    private boolean canUseTarget(String rawCurrentPackage) {
        return hasExternalTarget()
                && targetPackage.equals(normalize(rawCurrentPackage))
                && !selectedEntryID.isEmpty();
    }

    private static String normalize(String value) {
        return value == null ? "" : value.trim();
    }

    private static String normalizedLabelPart(String raw, int maximumLength) {
        String value = raw == null ? "" : raw.trim().replaceAll("\\s+", " ");
        if (value.length() <= maximumLength) {
            return value;
        }
        return value.substring(0, maximumLength - 1).trim() + "…";
    }
}
