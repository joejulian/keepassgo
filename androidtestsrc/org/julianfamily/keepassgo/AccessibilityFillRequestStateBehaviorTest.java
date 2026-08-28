package org.julianfamily.keepassgo;

public final class AccessibilityFillRequestStateBehaviorTest {
    private AccessibilityFillRequestStateBehaviorTest() {
    }

    public static void main(String[] args) {
        selectionIsExplicitBoundAndOneShot();
        staleAndReplacedRequestsAreRejected();
    }

    private static void selectionIsExplicitBoundAndOneShot() {
        AccessibilityFillRequestState state = new AccessibilityFillRequestState(1_000L, 100L);
        AccessibilityFillRequestState.Request request = state.begin(
                "androidapp://example.invalid.login",
                "example.invalid.login",
                "id:username|id:password",
                10L
        );

        require(!state.hasSelection(10L), "opening the picker must not arm a fill");
        require(!state.select("wrong-token", "entry-1", 20L), "wrong token must be rejected");
        require(state.select(request.token, "entry-1", 20L), "picker selection must arm the fill");
        require(
                state.consume("example.invalid.other", request.target, request.formSignature, 30L) == null,
                "selection must be bound to the package that opened the picker"
        );
        require(
                state.consume(
                        request.packageName,
                        "androidapp://example.invalid.other",
                        request.formSignature,
                        30L
                ) == null,
                "selection must be bound to the target that opened the picker"
        );
        require(
                state.consume(request.packageName, request.target, "other-form", 30L) == null,
                "selection must be bound to the form that opened the picker"
        );

        AccessibilityFillRequestState.Selection selection = state.consume(
                request.packageName,
                request.target,
                request.formSignature,
                30L
        );
        require(selection != null && "entry-1".equals(selection.entryID), "matching fill must consume selection");
        require(
                state.consume(request.packageName, request.target, request.formSignature, 31L) == null,
                "selection must be one-shot"
        );
    }

    private static void staleAndReplacedRequestsAreRejected() {
        AccessibilityFillRequestState state = new AccessibilityFillRequestState(100L, 50L);
        AccessibilityFillRequestState.Request first = state.begin("one", "pkg.one", "form.one", 0L);
        AccessibilityFillRequestState.Request second = state.begin("two", "pkg.two", "form.two", 10L);

        require(!state.select(first.token, "entry-1", 20L), "replaced picker must be rejected");
        require(state.select(second.token, "entry-2", 20L), "current picker must be accepted");
        require(!state.hasSelection(71L), "armed fill must expire quickly");

        AccessibilityFillRequestState.Request stale = state.begin("three", "pkg.three", "form.three", 100L);
        require(!state.select(stale.token, "entry-3", 201L), "stale picker must be rejected");
    }

    private static void require(boolean condition, String message) {
        if (!condition) {
            throw new AssertionError(message);
        }
    }
}
