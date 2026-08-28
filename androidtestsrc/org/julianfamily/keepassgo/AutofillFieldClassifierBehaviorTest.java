package org.julianfamily.keepassgo;

import android.text.InputType;
import android.view.View;

import java.util.Arrays;

public final class AutofillFieldClassifierBehaviorTest {
    public static void main(String[] args) {
        testRecognizesAndroidPasswordInputTypes();
        testRecognizesAndroidAutofillHints();
        testRecognizesWebFieldMetadata();
        testRejectsOneTimeCodesAndUnrelatedFields();
    }

    private static void testRecognizesAndroidPasswordInputTypes() {
        assertRole(
                "masked vault phrase",
                AutofillFieldClassifier.Role.PASSWORD,
                signals(
                        View.AUTOFILL_TYPE_TEXT,
                        InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_PASSWORD,
                        "android.widget.EditText",
                        ""
                )
        );
        assertRole(
                "visible vault phrase",
                AutofillFieldClassifier.Role.PASSWORD,
                signals(
                        View.AUTOFILL_TYPE_TEXT,
                        InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_VISIBLE_PASSWORD,
                        "android.widget.EditText",
                        ""
                )
        );
        assertRole(
                "web vault phrase",
                AutofillFieldClassifier.Role.PASSWORD,
                signals(
                        View.AUTOFILL_TYPE_TEXT,
                        InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_WEB_PASSWORD,
                        "android.widget.EditText",
                        "input"
                )
        );
        assertRole(
                "numeric vault phrase",
                AutofillFieldClassifier.Role.PASSWORD,
                signals(
                        View.AUTOFILL_TYPE_TEXT,
                        InputType.TYPE_CLASS_NUMBER | InputType.TYPE_NUMBER_VARIATION_PASSWORD,
                        "android.widget.EditText",
                        ""
                )
        );
    }

    private static void testRecognizesAndroidAutofillHints() {
        assertRole(
                "Ocean username hint",
                AutofillFieldClassifier.Role.USERNAME,
                signals(
                        View.AUTOFILL_TYPE_TEXT,
                        InputType.TYPE_CLASS_TEXT,
                        "android.widget.EditText",
                        "",
                        "username"
                )
        );
        assertRole(
                "Rusty email hint",
                AutofillFieldClassifier.Role.USERNAME,
                signals(
                        View.AUTOFILL_TYPE_TEXT,
                        InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_EMAIL_ADDRESS,
                        "android.widget.EditText",
                        "",
                        "emailAddress"
                )
        );
        assertRole(
                "Linus current-password hint",
                AutofillFieldClassifier.Role.PASSWORD,
                signals(
                        View.AUTOFILL_TYPE_TEXT,
                        InputType.TYPE_CLASS_TEXT,
                        "android.widget.EditText",
                        "",
                        "current-password"
                )
        );
        assertRole(
                "Basher new-password hint",
                AutofillFieldClassifier.Role.PASSWORD,
                signals(
                        View.AUTOFILL_TYPE_TEXT,
                        InputType.TYPE_CLASS_TEXT,
                        "android.widget.EditText",
                        "",
                        "newPassword"
                )
        );
    }

    private static void testRecognizesWebFieldMetadata() {
        assertRole(
                "nonstandard web username",
                AutofillFieldClassifier.Role.USERNAME,
                signals(
                        View.AUTOFILL_TYPE_NONE,
                        InputType.TYPE_NULL,
                        "android.webkit.WebView",
                        "input",
                        "name",
                        "crew_login",
                        "aria-label",
                        "Email address"
                )
        );
        assertRole(
                "nonstandard web password",
                AutofillFieldClassifier.Role.PASSWORD,
                signals(
                        View.AUTOFILL_TYPE_NONE,
                        InputType.TYPE_NULL,
                        "android.webkit.WebView",
                        "input",
                        "type",
                        "password",
                        "placeholder",
                        "Vault phrase"
                )
        );
    }

    private static void testRejectsOneTimeCodesAndUnrelatedFields() {
        assertRole(
                "Yen one-time code",
                AutofillFieldClassifier.Role.NONE,
                signals(
                        View.AUTOFILL_TYPE_TEXT,
                        InputType.TYPE_CLASS_NUMBER,
                        "android.widget.EditText",
                        "input",
                        "autocomplete",
                        "one-time-code",
                        "aria-label",
                        "Verification code"
                )
        );
        assertRole(
                "customer reference",
                AutofillFieldClassifier.Role.NONE,
                signals(
                        View.AUTOFILL_TYPE_TEXT,
                        InputType.TYPE_CLASS_TEXT,
                        "android.widget.EditText",
                        "",
                        "customerReference"
                )
        );
        assertRole(
                "username label on a button",
                AutofillFieldClassifier.Role.NONE,
                signals(
                        View.AUTOFILL_TYPE_NONE,
                        InputType.TYPE_NULL,
                        "android.widget.Button",
                        "button",
                        "username"
                )
        );
        assertRole(
                "password label on a button",
                AutofillFieldClassifier.Role.NONE,
                signals(
                        View.AUTOFILL_TYPE_NONE,
                        InputType.TYPE_NULL,
                        "android.widget.Button",
                        "button",
                        "password"
                )
        );
        assertRole(
                "login submit input",
                AutofillFieldClassifier.Role.NONE,
                signals(
                        View.AUTOFILL_TYPE_TEXT,
                        InputType.TYPE_NULL,
                        "android.webkit.WebView",
                        "input",
                        "type",
                        "submit",
                        "value",
                        "Login"
                )
        );
        assertRole(
                "one-time password in a masked field",
                AutofillFieldClassifier.Role.NONE,
                signals(
                        View.AUTOFILL_TYPE_TEXT,
                        InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_PASSWORD,
                        "android.widget.EditText",
                        "input",
                        "autocomplete",
                        "one-time-password"
                )
        );
    }

    private static AutofillFieldClassifier.Signals signals(
            int autofillType,
            int inputType,
            String className,
            String htmlTag,
            String... metadata
    ) {
        return new AutofillFieldClassifier.Signals(
                autofillType,
                inputType,
                className,
                htmlTag,
                Arrays.asList(metadata)
        );
    }

    private static void assertRole(
            String scenario,
            AutofillFieldClassifier.Role want,
            AutofillFieldClassifier.Signals signals
    ) {
        AutofillFieldClassifier.Role got = AutofillFieldClassifier.classify(signals);
        if (got != want) {
            throw new AssertionError(scenario + ": got " + got + ", want " + want);
        }
    }
}
