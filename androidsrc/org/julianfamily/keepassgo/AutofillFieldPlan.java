package org.julianfamily.keepassgo;

import java.util.ArrayList;
import java.util.List;

final class AutofillFieldPlan<T> {
    private final T usernameID;
    private final T passwordID;

    private AutofillFieldPlan(T usernameID, T passwordID) {
        this.usernameID = usernameID;
        this.passwordID = passwordID;
    }

    static <T> AutofillFieldPlan<T> of(T usernameID, T passwordID) {
        return new AutofillFieldPlan<>(usernameID, passwordID);
    }

    boolean isEmpty() {
        return usernameID == null && passwordID == null;
    }

    boolean canFill(CharSequence username, CharSequence password) {
        boolean hasUsername = username != null && !username.toString().trim().isEmpty();
        boolean hasPassword = password != null && password.length() > 0;
        return (usernameID != null && hasUsername) || (passwordID != null && hasPassword);
    }

    T usernameID() {
        return usernameID;
    }

    T passwordID() {
        return passwordID;
    }

    List<T> IDs() {
        List<T> ids = new ArrayList<>(2);
        if (usernameID != null) {
            ids.add(usernameID);
        }
        if (passwordID != null) {
            ids.add(passwordID);
        }
        return ids;
    }
}
