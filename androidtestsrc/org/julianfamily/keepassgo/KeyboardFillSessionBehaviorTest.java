package org.julianfamily.keepassgo;

import java.util.Arrays;

public final class KeyboardFillSessionBehaviorTest {
    public static void main(String[] args) {
        selectionRequiresAnExternalTarget();
        selectionStaysScopedToOnePackage();
        samePackageInputRestartKeepsSelection();
        unavailableEntriesClearSelection();
        fillRequiresTheLiveSelectedEntryAndValue();
        fieldsReturnOnlyTheRequestedValue();
        reportedPackagesMustBelongToTheInputClientUID();
        candidateLabelsAreBoundedAndSingleLine();
    }

    private static void selectionRequiresAnExternalTarget() {
        KeyboardFillSession session = new KeyboardFillSession();
        assertFalse(session.select("crew-entry"), "selection without a target");

        session.startInput(KeyboardFillSession.OWN_PACKAGE);
        assertFalse(session.select("crew-entry"), "KeePassGO must not fill itself");
        assertEquals("", KeyboardFillSession.matchTarget(KeyboardFillSession.OWN_PACKAGE), "own package match target");

        session.startInput(" invalid.example.casino ");
        assertTrue(session.select("crew-entry"), "external target selection");
        assertEquals("androidapp://invalid.example.casino", KeyboardFillSession.matchTarget(" invalid.example.casino "), "app match target");
    }

    private static void selectionStaysScopedToOnePackage() {
        KeyboardFillSession session = new KeyboardFillSession();
        session.startInput("invalid.example.casino");
        session.select("crew-entry");

        assertEquals("crew-entry", session.selectedEntryIDFor("invalid.example.casino"), "same-package selection");
        assertEquals("", session.selectedEntryIDFor("invalid.example.getaway"), "cross-package selection");

        session.startInput("invalid.example.getaway");
        assertEquals("", session.selectedEntryIDFor("invalid.example.getaway"), "package change clears selection");
    }

    private static void samePackageInputRestartKeepsSelection() {
        KeyboardFillSession session = new KeyboardFillSession();
        session.startInput("invalid.example.casino");
        session.select("crew-entry");
        session.startInput("invalid.example.casino");

        assertEquals("crew-entry", session.selectedEntryIDFor("invalid.example.casino"), "same-package restart selection");
    }

    private static void unavailableEntriesClearSelection() {
        KeyboardFillSession session = new KeyboardFillSession();
        session.startInput("invalid.example.casino");
        session.select("crew-entry");
        session.entryUnavailable("other-entry");
        assertEquals("crew-entry", session.selectedEntryIDFor("invalid.example.casino"), "unrelated unavailable entry");

        session.entryUnavailable("crew-entry");
        assertEquals("", session.selectedEntryIDFor("invalid.example.casino"), "selected unavailable entry");
    }

    private static void fillRequiresTheLiveSelectedEntryAndValue() {
        KeyboardFillSession session = new KeyboardFillSession();
        session.startInput("invalid.example.casino");
        session.select("crew-entry");

        assertTrue(session.canFill("invalid.example.casino", "crew-entry", "Danny"), "live selected username");
        assertFalse(session.canFill("invalid.example.getaway", "crew-entry", "Danny"), "wrong package");
        assertFalse(session.canFill("invalid.example.casino", "other-entry", "Danny"), "wrong entry");
        assertFalse(session.canFill("invalid.example.casino", "crew-entry", ""), "empty value");
        assertFalse(session.canFill("invalid.example.casino", "crew-entry", null), "missing value");
    }

    private static void fieldsReturnOnlyTheRequestedValue() {
        assertEquals("Danny", KeyboardFillSession.valueFor(KeyboardFillSession.Field.USERNAME, "Danny", "Bellagio"), "username value");
        assertEquals("", KeyboardFillSession.valueFor(KeyboardFillSession.Field.USERNAME, "   ", "Bellagio"), "blank username");
        assertEquals("Bellagio", KeyboardFillSession.valueFor(KeyboardFillSession.Field.PASSWORD, "Danny", "Bellagio"), "password value");
        assertEquals("", KeyboardFillSession.valueFor(KeyboardFillSession.Field.PASSWORD, "Danny", null), "missing password");
        assertEquals("Username", KeyboardFillSession.fieldLabel(KeyboardFillSession.Field.USERNAME), "username label");
        assertEquals("Password", KeyboardFillSession.fieldLabel(KeyboardFillSession.Field.PASSWORD), "password label");
    }

    private static void reportedPackagesMustBelongToTheInputClientUID() {
        String[] sharedUIDPackages = {"invalid.example.casino", "invalid.example.getaway"};
        assertEquals(
                "invalid.example.casino",
                KeyboardFillSession.verifiedPackage(" invalid.example.casino ", sharedUIDPackages),
                "verified editor package"
        );
        assertEquals(
                "",
                KeyboardFillSession.verifiedPackage("invalid.example.vault", sharedUIDPackages),
                "spoofed editor package"
        );
        assertEquals("", KeyboardFillSession.verifiedPackage("invalid.example.casino", null), "missing UID packages");
    }

    private static void candidateLabelsAreBoundedAndSingleLine() {
        String label = KeyboardFillSession.entryLabel(
                "  Ocean's\nEleven  ",
                " Danny\tOcean ",
                Arrays.asList("Bellagio", "Night crew")
        );
        assertEquals("Ocean's Eleven (Danny Ocean) • Bellagio / Night crew", label, "normalized candidate label");

        String longPart = "x".repeat(300);
        String bounded = KeyboardFillSession.entryLabel(longPart, longPart, Arrays.asList(longPart));
        if (bounded.length() > 180) {
            throw new AssertionError("bounded candidate label: length " + bounded.length() + ", want at most 180");
        }
        assertFalse(bounded.contains("\n"), "candidate label newline");
        assertEquals("Untitled entry", KeyboardFillSession.entryLabel(" ", "", null), "untitled candidate label");
    }

    private static void assertTrue(boolean condition, String label) {
        if (!condition) {
            throw new AssertionError(label + ": expected true");
        }
    }

    private static void assertFalse(boolean condition, String label) {
        if (condition) {
            throw new AssertionError(label + ": expected false");
        }
    }

    private static void assertEquals(String expected, String actual, String label) {
        if (!expected.equals(actual)) {
            throw new AssertionError(label + ": got " + actual + ", want " + expected);
        }
    }
}
