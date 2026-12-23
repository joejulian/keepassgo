package org.julianfamily.keepassgo;

/** Main-thread state for one launch and at most one matching result. */
final class DocumentExportPickerState {
    private enum Stage { NEW, LAUNCHED, PAUSED, RESULT }

    private Stage stage = Stage.NEW;

    boolean needsLaunch() {
        return stage == Stage.NEW;
    }

    void launched() {
        stage = Stage.LAUNCHED;
    }

    void paused() {
        if (stage == Stage.LAUNCHED) {
            stage = Stage.PAUSED;
        }
    }

    boolean awaitingReturnResult() {
        return stage == Stage.PAUSED;
    }

    boolean childPending() {
        return stage == Stage.LAUNCHED || stage == Stage.PAUSED;
    }

    boolean receiveResult() {
        if (!childPending()) {
            return false;
        }
        stage = Stage.RESULT;
        return true;
    }
}
