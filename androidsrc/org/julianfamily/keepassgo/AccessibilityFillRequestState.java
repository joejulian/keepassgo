package org.julianfamily.keepassgo;

import java.util.UUID;

final class AccessibilityFillRequestState {
    private final long pickerTimeoutMillis;
    private final long fillTimeoutMillis;
    private Pending pending;

    AccessibilityFillRequestState(long pickerTimeoutMillis, long fillTimeoutMillis) {
        this.pickerTimeoutMillis = pickerTimeoutMillis;
        this.fillTimeoutMillis = fillTimeoutMillis;
    }

    synchronized Request begin(String target, String packageName, String formSignature, long nowMillis) {
        String token = UUID.randomUUID().toString();
        pending = new Pending(
                token,
                clean(target),
                clean(packageName),
                clean(formSignature),
                "",
                nowMillis + pickerTimeoutMillis
        );
        return new Request(token, pending.target, pending.packageName, pending.formSignature);
    }

    synchronized boolean select(String token, String entryID, long nowMillis) {
        if (!isCurrent(token, nowMillis) || clean(entryID).isEmpty()) {
            return false;
        }
        pending = new Pending(
                pending.token,
                pending.target,
                pending.packageName,
                pending.formSignature,
                clean(entryID),
                nowMillis + fillTimeoutMillis
        );
        return true;
    }

    synchronized Selection consume(String packageName, String target, String formSignature, long nowMillis) {
        expire(nowMillis);
        if (pending == null || pending.entryID.isEmpty()) {
            return null;
        }
        if (!pending.packageName.equals(clean(packageName))
                || !pending.target.equals(clean(target))
                || !pending.formSignature.equals(clean(formSignature))) {
            return null;
        }
        Selection selection = new Selection(
                pending.entryID,
                pending.target,
                pending.packageName,
                pending.formSignature
        );
        pending = null;
        return selection;
    }

    synchronized boolean hasSelection(long nowMillis) {
        expire(nowMillis);
        return pending != null && !pending.entryID.isEmpty();
    }

    synchronized void cancel() {
        pending = null;
    }

    private boolean isCurrent(String token, long nowMillis) {
        expire(nowMillis);
        return pending != null && pending.token.equals(clean(token));
    }

    private void expire(long nowMillis) {
        if (pending != null && nowMillis > pending.expiresAtMillis) {
            pending = null;
        }
    }

    private static String clean(String value) {
        return value == null ? "" : value.trim();
    }

    static final class Request {
        final String token;
        final String target;
        final String packageName;
        final String formSignature;

        Request(String token, String target, String packageName, String formSignature) {
            this.token = token;
            this.target = target;
            this.packageName = packageName;
            this.formSignature = formSignature;
        }
    }

    static final class Selection {
        final String entryID;
        final String target;
        final String packageName;
        final String formSignature;

        Selection(String entryID, String target, String packageName, String formSignature) {
            this.entryID = entryID;
            this.target = target;
            this.packageName = packageName;
            this.formSignature = formSignature;
        }
    }

    private static final class Pending {
        final String token;
        final String target;
        final String packageName;
        final String formSignature;
        final String entryID;
        final long expiresAtMillis;

        Pending(
                String token,
                String target,
                String packageName,
                String formSignature,
                String entryID,
                long expiresAtMillis
        ) {
            this.token = token;
            this.target = target;
            this.packageName = packageName;
            this.formSignature = formSignature;
            this.entryID = entryID;
            this.expiresAtMillis = expiresAtMillis;
        }
    }
}
