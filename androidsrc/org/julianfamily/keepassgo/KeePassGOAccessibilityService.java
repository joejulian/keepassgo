package org.julianfamily.keepassgo;

import android.accessibilityservice.AccessibilityService;
import android.accessibilityservice.AccessibilityButtonController;
import android.content.Intent;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.util.Log;
import android.view.accessibility.AccessibilityEvent;
import android.view.accessibility.AccessibilityNodeInfo;
import android.widget.Toast;

import java.lang.ref.WeakReference;
import java.util.ArrayList;
import java.util.List;

public final class KeePassGOAccessibilityService extends AccessibilityService {
    private static final String TAG = "KeePassGOA11y";
    private static final long PICKER_TIMEOUT_MILLIS = 5 * 60 * 1000L;
    private static final long FILL_TIMEOUT_MILLIS = 15 * 1000L;
    private static WeakReference<KeePassGOAccessibilityService> activeService = new WeakReference<>(null);

    private final AccessibilityFillRequestState requestState = new AccessibilityFillRequestState(
            PICKER_TIMEOUT_MILLIS,
            FILL_TIMEOUT_MILLIS
    );
    private final Handler mainHandler = new Handler(Looper.getMainLooper());
    private final AccessibilityButtonController.AccessibilityButtonCallback buttonCallback =
            new AccessibilityButtonController.AccessibilityButtonCallback() {
                @Override
                public void onClicked(AccessibilityButtonController controller) {
                    Log.i(TAG, "manual fill shortcut invoked");
                    openCredentialPicker();
                }
            };

    @Override
    protected void onServiceConnected() {
        super.onServiceConnected();
        synchronized (KeePassGOAccessibilityService.class) {
            activeService = new WeakReference<>(this);
        }
        getAccessibilityButtonController().registerAccessibilityButtonCallback(buttonCallback, mainHandler);
        Log.i(TAG, "manual accessibility fill connected");
    }

    @Override
    public void onAccessibilityEvent(AccessibilityEvent event) {
        if (!requestState.hasSelection(System.currentTimeMillis())) {
            return;
        }
        tryPendingFill();
    }

    @Override
    public boolean onUnbind(Intent intent) {
        getAccessibilityButtonController().unregisterAccessibilityButtonCallback(buttonCallback);
        requestState.cancel();
        synchronized (KeePassGOAccessibilityService.class) {
            KeePassGOAccessibilityService current = activeService.get();
            if (current == this) {
                activeService = new WeakReference<>(null);
            }
        }
        return super.onUnbind(intent);
    }

    @Override
    public void onInterrupt() {
        requestState.cancel();
        Log.i(TAG, "accessibility service interrupted");
    }

    static boolean submitPickerSelection(String token, String entryID) {
        KeePassGOAccessibilityService service;
        synchronized (KeePassGOAccessibilityService.class) {
            service = activeService.get();
        }
        if (service == null) {
            return false;
        }
        return service.armSelectedEntry(token, entryID);
    }

    private boolean armSelectedEntry(String token, String entryID) {
        boolean selected = requestState.select(token, entryID, System.currentTimeMillis());
        if (selected) {
            mainHandler.postDelayed(this::tryPendingFill, 250L);
        }
        return selected;
    }

    private void openCredentialPicker() {
        try {
            AccessibilityNodeInfo root = getRootInActiveWindow();
            if (root == null) {
                showMessage("Open a login form, then try KeePassGO Fill again.");
                return;
            }
            LoginForm form = inspectWindow(root);
            if (form == null || form.passwordField == null) {
                showMessage("KeePassGO could not find a password field in this screen.");
                return;
            }
            if (getPackageName().equals(form.packageName)) {
                showMessage("Open the other app's login form, then try KeePassGO Fill again.");
                return;
            }
            List<AutofillCacheStore.Entry> candidates = AutofillCacheStore.chooserCandidates(this, form.matchTarget);
            if (candidates.isEmpty()) {
                showMessage("Unlock KeePassGO and make sure the vault contains fillable entries.");
                return;
            }

            AccessibilityFillRequestState.Request request = requestState.begin(
                    form.matchTarget,
                    form.packageName,
                    formSignature(form),
                    System.currentTimeMillis()
            );
            Intent picker = new Intent(this, KeePassGOAutofillPickerActivity.class);
            picker.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_EXCLUDE_FROM_RECENTS);
            picker.putExtra(KeePassGOAutofillPickerActivity.EXTRA_TARGET, request.target);
            picker.putExtra(KeePassGOAutofillPickerActivity.EXTRA_PACKAGE_NAME, request.packageName);
            picker.putExtra(KeePassGOAutofillPickerActivity.EXTRA_ACCESSIBILITY_REQUEST_TOKEN, request.token);
            startActivity(picker);
        } catch (Exception err) {
            requestState.cancel();
            Log.e(TAG, "could not open accessibility fill picker", err);
            showMessage("KeePassGO could not open the credential picker.");
        }
    }

    private void tryPendingFill() {
        try {
            AccessibilityNodeInfo root = getRootInActiveWindow();
            if (root == null) {
                return;
            }
            LoginForm form = inspectWindow(root);
            if (form == null || form.passwordField == null || getPackageName().equals(form.packageName)) {
                return;
            }
            AccessibilityFillRequestState.Selection selection = requestState.consume(
                    form.packageName,
                    form.matchTarget,
                    formSignature(form),
                    System.currentTimeMillis()
            );
            if (selection == null) {
                return;
            }
            AutofillCacheStore.Entry entry = AutofillCacheStore.findByID(this, selection.entryID);
            if (entry == null) {
                showMessage("That KeePassGO entry is no longer available.");
                return;
            }

            boolean usernameExpected = form.usernameField != null
                    && entry.username != null
                    && !entry.username.isEmpty();
            boolean usernameFilled = !usernameExpected || setNodeText(form.usernameField, entry.username);
            boolean passwordFilled = setNodeText(form.passwordField, entry.password);
            if (passwordFilled) {
                MobileSessionBridge.noteActivity(this);
            }
            if (usernameFilled && passwordFilled) {
                Log.i(TAG, "completed explicit accessibility fill for " + form.matchTarget);
            } else if (passwordFilled) {
                showMessage("The password was filled, but this app rejected the username.");
            } else {
                showMessage("This app did not accept the selected credential.");
            }
        } catch (Exception err) {
            Log.e(TAG, "accessibility fill failed", err);
            requestState.cancel();
        }
    }

    private void showMessage(String message) {
        Toast.makeText(this, message, Toast.LENGTH_LONG).show();
    }

    private static LoginForm inspectWindow(AccessibilityNodeInfo root) {
        List<AccessibilityNodeInfo> editables = new ArrayList<>();
        LoginForm form = new LoginForm();
        walk(root, editables, form);
        if (form.matchTarget.isEmpty()) {
            return null;
        }
        if (form.passwordField == null) {
            for (AccessibilityNodeInfo node : editables) {
                if (isPasswordNode(node)) {
                    form.passwordField = node;
                    break;
                }
            }
        }
        if (form.usernameField == null && form.passwordField != null) {
            for (AccessibilityNodeInfo node : editables) {
                if (node.equals(form.passwordField)) {
                    continue;
                }
                if (isUsernameNode(node)) {
                    form.usernameField = node;
                    break;
                }
            }
            if (form.usernameField == null) {
                for (AccessibilityNodeInfo node : editables) {
                    if (node.equals(form.passwordField)) {
                        continue;
                    }
                    form.usernameField = node;
                    break;
                }
            }
        }
        return form;
    }

    private static void walk(
            AccessibilityNodeInfo node,
            List<AccessibilityNodeInfo> editables,
            LoginForm form
    ) {
        if (node == null) {
            return;
        }
        CharSequence viewID = node.getViewIdResourceName();
        if (viewID != null && viewID.toString().endsWith(":id/url_bar")) {
            CharSequence text = node.getText();
            if (text != null) {
                form.webDomain = text.toString().trim();
            }
        }
        if (form.packageName.isEmpty()) {
            CharSequence packageName = node.getPackageName();
            if (packageName != null) {
                form.packageName = packageName.toString().trim();
            }
        }
        if (node.isEditable()) {
            editables.add(node);
            if (form.passwordField == null && isPasswordNode(node)) {
                form.passwordField = node;
            } else if (form.usernameField == null && isUsernameNode(node)) {
                form.usernameField = node;
            }
        }
        for (int i = 0; i < node.getChildCount(); i++) {
            AccessibilityNodeInfo child = node.getChild(i);
            if (child != null) {
                walk(child, editables, form);
            }
        }
        form.matchTarget = AutofillFallbackTarget.resolve(form.packageName, form.webDomain);
    }

    private static boolean isPasswordNode(AccessibilityNodeInfo node) {
        if (node.isPassword()) {
            return true;
        }
        return nodeMatches(node, "password");
    }

    private static boolean isUsernameNode(AccessibilityNodeInfo node) {
        if (isPasswordNode(node)) {
            return false;
        }
        return nodeMatches(node, "username")
                || nodeMatches(node, "email")
                || nodeMatches(node, "login")
                || nodeMatches(node, "user");
    }

    private static boolean nodeMatches(AccessibilityNodeInfo node, String term) {
        String lowerTerm = term.toLowerCase();
        return containsLower(node.getHintText(), lowerTerm)
                || containsLower(node.getText(), lowerTerm)
                || containsLower(node.getContentDescription(), lowerTerm)
                || containsLower(node.getViewIdResourceName(), lowerTerm)
                || containsLower(node.getPaneTitle(), lowerTerm);
    }

    private static boolean containsLower(CharSequence value, String term) {
        return value != null && value.toString().toLowerCase().contains(term);
    }

    private static boolean setNodeText(AccessibilityNodeInfo node, String value) {
        if (node == null || !node.isEditable() || value == null) {
            return false;
        }
        Bundle args = new Bundle();
        args.putCharSequence(
                AccessibilityNodeInfo.ACTION_ARGUMENT_SET_TEXT_CHARSEQUENCE,
                value
        );
        return node.performAction(AccessibilityNodeInfo.ACTION_SET_TEXT, args);
    }

    private static String formSignature(LoginForm form) {
        return nodeSignature(form.usernameField) + "|" + nodeSignature(form.passwordField);
    }

    private static String nodeSignature(AccessibilityNodeInfo node) {
        if (node == null) {
            return "";
        }
        CharSequence viewID = node.getViewIdResourceName();
        if (viewID != null && viewID.length() > 0) {
            return "id:" + viewID;
        }
        CharSequence hint = node.getHintText();
        if (hint != null && hint.length() > 0) {
            return "hint:" + hint;
        }
        CharSequence description = node.getContentDescription();
        if (description != null && description.length() > 0) {
            return "description:" + description;
        }
        return "input:" + node.getInputType() + ":class:" + node.getClassName();
    }

    private static final class LoginForm {
        String packageName = "";
        String webDomain = "";
        String matchTarget = "";
        AccessibilityNodeInfo usernameField;
        AccessibilityNodeInfo passwordField;
    }
}
