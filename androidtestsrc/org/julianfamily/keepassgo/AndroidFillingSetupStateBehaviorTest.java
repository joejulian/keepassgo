package org.julianfamily.keepassgo;

public final class AndroidFillingSetupStateBehaviorTest {
    public static void main(String[] args) {
        assertState(
                "Rusty's recommended route",
                new AndroidFillingSetupState(true, false, false, false),
                "Selected",
                "Not enabled",
                "Not enabled"
        );
        assertState(
                "Linus enables every fallback",
                new AndroidFillingSetupState(true, true, true, false),
                "Selected",
                "Enabled",
                "Enabled, not active"
        );
        assertState(
                "Danny switches to the fill keyboard",
                new AndroidFillingSetupState(false, true, true, true),
                "Not selected",
                "Enabled",
                "Active"
        );
    }

    private static void assertState(
            String scenario,
            AndroidFillingSetupState state,
            String wantAutofill,
            String wantAccessibility,
            String wantKeyboard
    ) {
        assertEquals(scenario + " autofillStatus()", state.autofillStatus(), wantAutofill);
        assertEquals(scenario + " accessibilityStatus()", state.accessibilityStatus(), wantAccessibility);
        assertEquals(scenario + " keyboardStatus()", state.keyboardStatus(), wantKeyboard);
    }

    private static void assertEquals(String scenario, String got, String want) {
        if (!want.equals(got)) {
            throw new AssertionError(scenario + " = " + got + ", want " + want);
        }
    }
}
