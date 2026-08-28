package org.julianfamily.keepassgo;

public final class ProcessTextFillRequestBehaviorTest {
    private ProcessTextFillRequestBehaviorTest() {
    }

    public static void main(String[] args) {
        onlyWritableProcessTextCallsFromAnotherPackageAreAccepted();
        requestIsBoundToTheCallingPackage();
        exactlyOneRequestedFieldIsReturned();
        callerDescriptionIsReadableAndUnambiguous();
    }

    private static void onlyWritableProcessTextCallsFromAnotherPackageAreAccepted() {
        require(
                ProcessTextFillRequest.isValid(
                        ProcessTextFillRequest.ACTION,
                        ProcessTextFillRequest.MIME_TYPE,
                        true,
                        false,
                        "example.invalid.login",
                        "org.julianfamily.keepassgo"
                ),
                "a writable process-text request from another app must be accepted"
        );
        require(!validWith("other.action", ProcessTextFillRequest.MIME_TYPE, true, false, "example.invalid.login"), "other actions must be rejected");
        require(!validWith(ProcessTextFillRequest.ACTION, "text/html", true, false, "example.invalid.login"), "other MIME types must be rejected");
        require(!validWith(ProcessTextFillRequest.ACTION, ProcessTextFillRequest.MIME_TYPE, false, false, "example.invalid.login"), "a request without selected text must be rejected");
        require(!validWith(ProcessTextFillRequest.ACTION, ProcessTextFillRequest.MIME_TYPE, true, true, "example.invalid.login"), "read-only text must be rejected");
        require(!validWith(ProcessTextFillRequest.ACTION, ProcessTextFillRequest.MIME_TYPE, true, false, ""), "an unknown caller must be rejected");
        require(!validWith(ProcessTextFillRequest.ACTION, ProcessTextFillRequest.MIME_TYPE, true, false, "org.julianfamily.keepassgo"), "KeePassGO must not recursively call itself");
    }

    private static void requestIsBoundToTheCallingPackage() {
        require(
                "androidapp://example.invalid.login".equals(
                        ProcessTextFillRequest.targetForPackage(" example.invalid.login ")
                ),
                "the chooser target must come from the verified calling package"
        );
    }

    private static void exactlyOneRequestedFieldIsReturned() {
        require(
                " alice@example.invalid ".equals(
                        ProcessTextFillRequest.valueFor(
                                ProcessTextFillRequest.Field.USERNAME,
                                " alice@example.invalid ",
                                "correct horse battery staple"
                        )
                ),
                "username mode must return only the exact username"
        );
        require(
                " correct horse battery staple ".equals(
                        ProcessTextFillRequest.valueFor(
                                ProcessTextFillRequest.Field.PASSWORD,
                                "alice@example.invalid",
                                " correct horse battery staple "
                        )
                ),
                "password mode must preserve the password exactly"
        );
        require(
                ProcessTextFillRequest.valueFor(ProcessTextFillRequest.Field.USERNAME, "", "secret").isEmpty(),
                "a missing username must not fall back to the password"
        );
        require(
                ProcessTextFillRequest.valueFor(ProcessTextFillRequest.Field.PASSWORD, "alice", null).isEmpty(),
                "a missing password must not fall back to the username"
        );
    }

    private static void callerDescriptionIsReadableAndUnambiguous() {
        require(
                "Example Login (example.invalid.login)".equals(
                        ProcessTextFillRequest.callerDescription(
                                "  Example\nLogin  ",
                                "example.invalid.login"
                        )
                ),
                "the chooser must show both a readable app label and its package identity"
        );
        require(
                "example.invalid.login".equals(
                        ProcessTextFillRequest.callerDescription("", "example.invalid.login")
                ),
                "the package must remain usable when no app label is available"
        );
    }

    private static boolean validWith(
            String action,
            String mimeType,
            boolean hasSelectedText,
            boolean readOnly,
            String callingPackage
    ) {
        return ProcessTextFillRequest.isValid(
                action,
                mimeType,
                hasSelectedText,
                readOnly,
                callingPackage,
                "org.julianfamily.keepassgo"
        );
    }

    private static void require(boolean condition, String message) {
        if (!condition) {
            throw new AssertionError(message);
        }
    }
}
