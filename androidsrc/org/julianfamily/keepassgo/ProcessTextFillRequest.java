package org.julianfamily.keepassgo;

final class ProcessTextFillRequest {
    static final String ACTION = "android.intent.action.PROCESS_TEXT";
    static final String MIME_TYPE = "text/plain";

    enum Field {
        USERNAME,
        PASSWORD
    }

    private ProcessTextFillRequest() {
    }

    static boolean isValid(
            String action,
            String mimeType,
            boolean hasSelectedText,
            boolean readOnly,
            String callingPackage,
            String ownPackage
    ) {
        return ACTION.equals(action)
                && MIME_TYPE.equals(mimeType)
                && hasSelectedText
                && !readOnly
                && !trim(callingPackage).isEmpty()
                && !trim(callingPackage).equals(trim(ownPackage));
    }

    static String targetForPackage(String callingPackage) {
        return AutofillFallbackTarget.resolve(callingPackage, "");
    }

    static String valueFor(Field field, String username, String password) {
        if (field == Field.USERNAME) {
            return trim(username).isEmpty() ? "" : username;
        }
        if (field == Field.PASSWORD) {
            return password == null ? "" : password;
        }
        return "";
    }

    static String fieldLabel(Field field) {
        return field == Field.PASSWORD ? "password" : "username";
    }

    static String callerDescription(String rawLabel, String rawPackage) {
        String packageName = trim(rawPackage);
        String label = trim(rawLabel).replaceAll("\\s+", " ");
        if (label.length() > 80) {
            label = label.substring(0, 80).trim();
        }
        if (label.isEmpty() || label.equals(packageName)) {
            return packageName;
        }
        return label + " (" + packageName + ")";
    }

    private static String trim(String value) {
        return value == null ? "" : value.trim();
    }
}
