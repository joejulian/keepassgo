package org.julianfamily.keepassgo;

final class AndroidFillingSetupState {
    private final boolean autofillSelected;
    private final boolean accessibilityEnabled;
    private final boolean keyboardEnabled;
    private final boolean keyboardActive;

    AndroidFillingSetupState(
            boolean autofillSelected,
            boolean accessibilityEnabled,
            boolean keyboardEnabled,
            boolean keyboardActive
    ) {
        this.autofillSelected = autofillSelected;
        this.accessibilityEnabled = accessibilityEnabled;
        this.keyboardEnabled = keyboardEnabled;
        this.keyboardActive = keyboardActive;
    }

    String autofillStatus() {
        return autofillSelected ? "Selected" : "Not selected";
    }

    String accessibilityStatus() {
        return accessibilityEnabled ? "Enabled" : "Not enabled";
    }

    String keyboardStatus() {
        if (keyboardActive) {
            return "Active";
        }
        return keyboardEnabled ? "Enabled, not active" : "Not enabled";
    }
}
