package org.julianfamily.keepassgo;

public final class MobileSessionTimeoutStateBehaviorTest {
    public static void main(String[] args) {
        MobileSessionTimeoutState state = new MobileSessionTimeoutState();
        state.start(1_000L);
        if (state.shouldLock(1_000L + MobileSessionTimeoutState.TIMEOUT_MILLIS - 1L)) {
            throw new AssertionError("session locked before five minutes");
        }
        if (!state.shouldLock(1_000L + MobileSessionTimeoutState.TIMEOUT_MILLIS)) {
            throw new AssertionError("session did not lock at five minutes");
        }
        if (state.shouldLock(1_000L + MobileSessionTimeoutState.TIMEOUT_MILLIS + 1L)) {
            throw new AssertionError("session emitted a second lock request");
        }

        state.start(10_000L);
        state.noteActivity(20_000L);
        if (state.shouldLock(10_000L + MobileSessionTimeoutState.TIMEOUT_MILLIS)) {
            throw new AssertionError("activity did not extend the deadline");
        }
        if (!state.shouldLock(20_000L + MobileSessionTimeoutState.TIMEOUT_MILLIS)) {
            throw new AssertionError("extended deadline did not lock");
        }
    }
}
