package org.julianfamily.keepassgo;

import android.text.InputType;
import android.view.View;

import java.util.Collections;
import java.util.List;
import java.util.Locale;
import java.util.regex.Pattern;

final class AutofillFieldClassifier {
    enum Role {
        NONE,
        USERNAME,
        PASSWORD
    }

    private static final Pattern CAMEL_CASE_BOUNDARY = Pattern.compile("([a-z0-9])([A-Z])");
    private static final Pattern NON_ALPHANUMERIC = Pattern.compile("[^a-z0-9]+");

    private AutofillFieldClassifier() {
    }

    static Role classify(Signals signals) {
        if (signals == null) {
            return Role.NONE;
        }

        String metadata = normalize(String.join(" ", signals.metadata));
        if (containsAny(
                metadata,
                "one time code",
                "one time password",
                "otp",
                "verification code",
                "security code",
                "two factor",
                "2fa",
                "mfa"
        )) {
            return Role.NONE;
        }

        if (isPasswordInputType(signals.inputType)) {
            return Role.PASSWORD;
        }

        if (!isTextCandidate(signals, metadata)) {
            return Role.NONE;
        }
        if (containsAny(metadata, "password", "passphrase", "passwd", "pwd")) {
            return Role.PASSWORD;
        }
        if (containsAny(
                metadata,
                "username",
                "user name",
                "user",
                "login",
                "email",
                "email address",
                "account",
                "identifier"
        )) {
            return Role.USERNAME;
        }
        return Role.NONE;
    }

    private static boolean isPasswordInputType(int inputType) {
        int inputClass = inputType & InputType.TYPE_MASK_CLASS;
        int variation = inputType & InputType.TYPE_MASK_VARIATION;
        if (inputClass == InputType.TYPE_CLASS_TEXT) {
            return variation == InputType.TYPE_TEXT_VARIATION_PASSWORD
                    || variation == InputType.TYPE_TEXT_VARIATION_VISIBLE_PASSWORD
                    || variation == InputType.TYPE_TEXT_VARIATION_WEB_PASSWORD;
        }
        return inputClass == InputType.TYPE_CLASS_NUMBER
                && variation == InputType.TYPE_NUMBER_VARIATION_PASSWORD;
    }

    private static boolean isTextCandidate(Signals signals, String metadata) {
        String htmlTag = normalize(signals.htmlTag);
        if ("input".equals(htmlTag)
                && containsAny(
                metadata,
                "button",
                "checkbox",
                "hidden",
                "radio",
                "reset",
                "submit"
        )) {
            return false;
        }
        if (signals.autofillType == View.AUTOFILL_TYPE_TEXT) {
            return true;
        }

        int inputClass = signals.inputType & InputType.TYPE_MASK_CLASS;
        if (inputClass == InputType.TYPE_CLASS_TEXT || inputClass == InputType.TYPE_CLASS_NUMBER) {
            return true;
        }

        String className = normalize(signals.className);
        if (containsAny(className, "edit text")) {
            return true;
        }

        if ("textarea".equals(htmlTag)) {
            return true;
        }
        if (!"input".equals(htmlTag)) {
            return false;
        }
        return true;
    }

    private static boolean containsAny(String normalizedValue, String... phrases) {
        String paddedValue = " " + normalizedValue + " ";
        for (String phrase : phrases) {
            if (paddedValue.contains(" " + phrase + " ")) {
                return true;
            }
        }
        return false;
    }

    private static String normalize(String value) {
        if (value == null || value.isEmpty()) {
            return "";
        }
        String separated = CAMEL_CASE_BOUNDARY.matcher(value).replaceAll("$1 $2");
        return NON_ALPHANUMERIC.matcher(separated.toLowerCase(Locale.ROOT)).replaceAll(" ").trim();
    }

    static final class Signals {
        final int autofillType;
        final int inputType;
        final String className;
        final String htmlTag;
        final List<String> metadata;

        Signals(
                int autofillType,
                int inputType,
                String className,
                String htmlTag,
                List<String> metadata
        ) {
            this.autofillType = autofillType;
            this.inputType = inputType;
            this.className = className == null ? "" : className;
            this.htmlTag = htmlTag == null ? "" : htmlTag;
            this.metadata = metadata == null ? Collections.emptyList() : metadata;
        }
    }
}
