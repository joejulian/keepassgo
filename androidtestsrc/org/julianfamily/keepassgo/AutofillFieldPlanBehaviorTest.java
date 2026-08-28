package org.julianfamily.keepassgo;

import java.util.Arrays;
import java.util.Collections;

public final class AutofillFieldPlanBehaviorTest {
    public static void main(String[] args) {
        assertPlan("Rusty email step", "email", null, false, true, Arrays.asList("email"));
        assertPlan("Linus password step", null, "password", false, true, Arrays.asList("password"));
        assertPlan("Ocean combined login", "username", "password", false, true, Arrays.asList("username", "password"));
        assertPlan("email step without a username", "email", null, false, false, Arrays.asList("email"));
        assertPlan("empty casino form", null, null, true, false, Collections.emptyList());

        AutofillFieldPlan<String> combined = AutofillFieldPlan.of("username", "password");
        assertCanFill("combined form with only Danny's username", combined, "danny", "", true);
        assertCanFill("combined form with only Basher's password", combined, "", "Bellagio-vault-phrase", true);

        AutofillFieldPlan<String> usernameOnly = AutofillFieldPlan.of("username", null);
        assertCanFill("username step cannot use only a password", usernameOnly, "", "Bellagio-vault-phrase", false);
    }

    private static void assertCanFill(
            String scenario,
            AutofillFieldPlan<String> plan,
            String username,
            String password,
            boolean want
    ) {
        boolean got = plan.canFill(username, password);
        if (got != want) {
            throw new AssertionError(scenario + ": canFill() = " + got + ", want " + want);
        }
    }

    private static void assertPlan(
            String scenario,
            String usernameID,
            String passwordID,
            boolean wantEmpty,
            boolean wantFillable,
            java.util.List<String> wantIDs
    ) {
        AutofillFieldPlan<String> plan = AutofillFieldPlan.of(usernameID, passwordID);
        if (plan.isEmpty() != wantEmpty) {
            throw new AssertionError(scenario + ": isEmpty() = " + plan.isEmpty() + ", want " + wantEmpty);
        }
        String username = wantFillable && usernameID != null ? "rusty@example.invalid" : "";
        String password = wantFillable && passwordID != null ? "Bellagio-vault-phrase" : "";
        if (plan.canFill(username, password) != wantFillable) {
            throw new AssertionError(
                    scenario + ": canFill() = " + plan.canFill(username, password) + ", want " + wantFillable
            );
        }
        if (!wantIDs.equals(plan.IDs())) {
            throw new AssertionError(scenario + ": IDs() = " + plan.IDs() + ", want " + wantIDs);
        }
        if (!equals(usernameID, plan.usernameID())) {
            throw new AssertionError(scenario + ": usernameID() = " + plan.usernameID() + ", want " + usernameID);
        }
        if (!equals(passwordID, plan.passwordID())) {
            throw new AssertionError(scenario + ": passwordID() = " + plan.passwordID() + ", want " + passwordID);
        }
    }

    private static boolean equals(Object left, Object right) {
        return left == null ? right == null : left.equals(right);
    }
}
