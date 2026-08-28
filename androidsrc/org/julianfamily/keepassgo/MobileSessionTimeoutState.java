package org.julianfamily.keepassgo;

final class MobileSessionTimeoutState {
    static final long TIMEOUT_MILLIS = 5L * 60L * 1000L;

    private long deadlineMillis;
    private boolean unlocked;

    void start(long nowMillis) {
        unlocked = true;
        deadlineMillis = nowMillis + TIMEOUT_MILLIS;
    }

    void noteActivity(long nowMillis) {
        if (unlocked) {
            deadlineMillis = nowMillis + TIMEOUT_MILLIS;
        }
    }

    boolean shouldLock(long nowMillis) {
        if (!unlocked || nowMillis < deadlineMillis) {
            return false;
        }
        unlocked = false;
        return true;
    }

    void setLocked(boolean locked, long nowMillis) {
        unlocked = !locked;
        if (unlocked) {
            deadlineMillis = nowMillis + TIMEOUT_MILLIS;
        }
    }

    long remainingMillis(long nowMillis) {
        if (!unlocked) {
            return 0L;
        }
        return Math.max(0L, deadlineMillis - nowMillis);
    }
}
