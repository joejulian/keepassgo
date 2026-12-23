package org.julianfamily.keepassgo;

import java.util.function.BooleanSupplier;
import java.util.function.Consumer;
import java.util.function.Predicate;

/** Main-thread fallback for a Go retirement whose cancellation did not reach Java. */
final class DocumentExportPreWriteWatch implements Runnable {
    private final Predicate<Runnable> postCheck;
    private final Consumer<Runnable> removeCheck;
    private final BooleanSupplier requestActive;
    private final Runnable abandon;
    private boolean watching;

    DocumentExportPreWriteWatch(Predicate<Runnable> postCheck, Consumer<Runnable> removeCheck,
                                BooleanSupplier requestActive, Runnable abandon) {
        this.postCheck = postCheck;
        this.removeCheck = removeCheck;
        this.requestActive = requestActive;
        this.abandon = abandon;
    }

    boolean start() {
        watching = true;
        return schedule();
    }

    void stop() {
        watching = false;
        removeCheck.accept(this);
    }

    @Override public void run() {
        if (!watching) {
            return;
        }
        if (!requestActive.getAsBoolean()) {
            watching = false;
            abandon.run();
            return;
        }
        schedule();
    }

    private boolean schedule() {
        if (postCheck.test(this)) {
            return true;
        }
        watching = false;
        abandon.run();
        return false;
    }
}
