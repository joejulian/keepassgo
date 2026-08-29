package org.julianfamily.keepassgo;

import java.util.Arrays;
import java.util.Collections;

public final class AndroidAppAssociationRequestBehaviorTest {
    public static void main(String[] args) {
        assertTrue(
                "Rusty can associate a URL-only login",
                AndroidAppAssociationRequest.shouldOffer(
                        "androidapp://com.benedict.bellagio",
                        Collections.singletonList("https://bellagio.example.invalid/login")
                )
        );
        assertTrue(
                "Basher can associate a second app",
                AndroidAppAssociationRequest.shouldOffer(
                        "androidapp://com.tarr.demolition",
                        Arrays.asList(
                                "https://casino.example.invalid/login",
                                "androidapp://com.malloy.acrobatics"
                        )
                )
        );
        assertFalse(
                "Livingston is not prompted for an existing association",
                AndroidAppAssociationRequest.shouldOffer(
                        "androidapp://com.livingston.vault",
                        Arrays.asList(
                                "https://vault.example.invalid/login",
                                "androidapp://com.livingston.vault"
                        )
                )
        );
        assertFalse(
                "Saul rejects an unverified web target",
                AndroidAppAssociationRequest.shouldOffer(
                        "https://decoy.example.invalid",
                        Collections.emptyList()
                )
        );
        assertFalse(
                "Saul cannot persist a web target as an app binding",
                AndroidAppAssociationRequest.isValidTarget("https://decoy.example.invalid")
        );

        String payload = AndroidAppAssociationRequest.encode(
                "linus-caldwell-login",
                "androidapp://com.caldwell.devices"
        );
        assertEquals(
                "Linus queues the selected vault entry",
                payload,
                "linus-caldwell-login\nandroidapp://com.caldwell.devices"
        );
        assertThrows(
                "Yen rejects an empty entry ID",
                () -> AndroidAppAssociationRequest.encode("", "androidapp://com.yen.driver")
        );
        assertThrows(
                "Danny rejects a malformed package target",
                () -> AndroidAppAssociationRequest.encode("danny-ocean", "androidapp://not a package")
        );
    }

    private static void assertTrue(String scenario, boolean value) {
        if (!value) {
            throw new AssertionError(scenario + " = false, want true");
        }
    }

    private static void assertFalse(String scenario, boolean value) {
        if (value) {
            throw new AssertionError(scenario + " = true, want false");
        }
    }

    private static void assertEquals(String scenario, String got, String want) {
        if (!want.equals(got)) {
            throw new AssertionError(scenario + " = " + got + ", want " + want);
        }
    }

    private static void assertThrows(String scenario, Runnable runnable) {
        try {
            runnable.run();
        } catch (IllegalArgumentException expected) {
            return;
        }
        throw new AssertionError(scenario + " did not throw IllegalArgumentException");
    }
}
