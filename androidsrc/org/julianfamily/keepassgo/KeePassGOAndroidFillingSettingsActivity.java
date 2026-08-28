package org.julianfamily.keepassgo;

import android.accessibilityservice.AccessibilityServiceInfo;
import android.app.ActionBar;
import android.app.Activity;
import android.content.ActivityNotFoundException;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.provider.Settings;
import android.util.TypedValue;
import android.view.Gravity;
import android.view.View;
import android.view.WindowInsets;
import android.view.WindowInsetsController;
import android.view.accessibility.AccessibilityManager;
import android.view.autofill.AutofillManager;
import android.view.inputmethod.InputMethodInfo;
import android.view.inputmethod.InputMethodManager;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;

public final class KeePassGOAndroidFillingSettingsActivity extends Activity {
    private TextView autofillStatus;
    private TextView accessibilityStatus;
    private TextView keyboardStatus;

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        configureSystemBars();

        ScrollView scroll = new ScrollView(this);
        LinearLayout content = new LinearLayout(this);
        content.setOrientation(LinearLayout.VERTICAL);
        content.setGravity(Gravity.START);
        int padding = dp(20);
        content.setPadding(padding, padding, padding, padding);
        content.setOnApplyWindowInsetsListener((view, insets) -> {
            int topInset;
            int bottomInset;
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                android.graphics.Insets systemBars = insets.getInsets(WindowInsets.Type.systemBars());
                topInset = systemBars.top;
                bottomInset = systemBars.bottom;
            } else {
                topInset = insets.getSystemWindowInsetTop();
                bottomInset = insets.getSystemWindowInsetBottom();
            }
            view.setPadding(padding, padding + topInset, padding, padding + bottomInset);
            return insets;
        });

        TextView title = text("Android filling setup", 24);
        content.addView(title);

        TextView introduction = text(
                "Start with Autofill. If a specific app does not expose autofill fields, try Accessibility Fill. "
                        + "Use the Fill Keyboard only as a last resort. Android requires you to enable each option yourself.",
                16
        );
        content.addView(introduction, topMargin(12));

        autofillStatus = addSection(
                content,
                "1. Autofill (recommended)",
                "The safest and most automatic option. Select KeePassGO as Android's preferred autofill service.",
                "Select KeePassGO Autofill",
                this::requestAutofill
        );
        accessibilityStatus = addSection(
                content,
                "2. Accessibility Fill (fallback)",
                "Use the accessibility shortcut when an app does not expose usable autofill fields. Android will show a security warning because accessibility services can inspect the current screen.",
                "Open Accessibility settings",
                () -> openSettings(new Intent(Settings.ACTION_ACCESSIBILITY_SETTINGS))
        );
        keyboardStatus = addSection(
                content,
                "3. Fill Keyboard (last resort)",
                "This is not a general typing keyboard. It only inserts the username or password you explicitly choose, and it never reads surrounding text or displays a password.",
                "Enable Fill Keyboard",
                () -> openSettings(new Intent(Settings.ACTION_INPUT_METHOD_SETTINGS))
        );

        Button chooseKeyboard = new Button(this);
        chooseKeyboard.setText("Choose active keyboard");
        chooseKeyboard.setOnClickListener(view -> showKeyboardPicker());
        content.addView(chooseKeyboard, topMargin(8));

        Button done = new Button(this);
        done.setText("Done");
        done.setOnClickListener(view -> finish());
        content.addView(done, topMargin(20));

        scroll.addView(content);
        setContentView(scroll);
    }

    @Override
    protected void onResume() {
        super.onResume();
        refreshStatus();
    }

    @Override
    public void onWindowFocusChanged(boolean hasFocus) {
        super.onWindowFocusChanged(hasFocus);
        if (hasFocus) {
            refreshStatus();
        }
    }

    private void refreshStatus() {
        if (autofillStatus == null) {
            return;
        }
        AndroidFillingSetupState state = readSetupState();
        autofillStatus.setText("Status: " + state.autofillStatus());
        accessibilityStatus.setText("Status: " + state.accessibilityStatus());
        keyboardStatus.setText("Status: " + state.keyboardStatus());
    }

    private void configureSystemBars() {
        ActionBar actionBar = getActionBar();
        if (actionBar != null) {
            actionBar.hide();
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            WindowInsetsController controller = getWindow().getInsetsController();
            if (controller != null) {
                controller.setSystemBarsAppearance(
                        WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS,
                        WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS
                );
            }
        } else {
            getWindow().getDecorView().setSystemUiVisibility(View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR);
        }
    }

    private TextView addSection(
            LinearLayout content,
            String heading,
            String explanation,
            String buttonLabel,
            Runnable action
    ) {
        TextView headingView = text(heading, 19);
        content.addView(headingView, topMargin(24));

        TextView status = text("Status: checking…", 15);
        content.addView(status, topMargin(4));

        TextView explanationView = text(explanation, 15);
        content.addView(explanationView, topMargin(8));

        Button button = new Button(this);
        button.setText(buttonLabel);
        button.setOnClickListener(view -> action.run());
        content.addView(button, topMargin(12));
        return status;
    }

    private void requestAutofill() {
        AutofillManager manager = getSystemService(AutofillManager.class);
        if (manager == null || !manager.isAutofillSupported()) {
            toast("Android Autofill is not supported for this user or device.");
            return;
        }
        if (manager.hasEnabledAutofillServices()) {
            toast("KeePassGO Autofill is already selected.");
            return;
        }
        Intent intent = new Intent(Settings.ACTION_REQUEST_SET_AUTOFILL_SERVICE)
                .setData(Uri.parse("package:" + getPackageName()));
        openSettings(intent);
    }

    private void showKeyboardPicker() {
        if (!getPackageManager().hasSystemFeature(PackageManager.FEATURE_INPUT_METHODS)) {
            toast("This device does not provide Android input methods.");
            return;
        }
        InputMethodManager manager = getSystemService(InputMethodManager.class);
        if (manager == null) {
            toast("Android's keyboard picker is unavailable.");
            return;
        }
        manager.showInputMethodPicker();
    }

    private void openSettings(Intent intent) {
        try {
            startActivity(intent);
        } catch (ActivityNotFoundException | SecurityException err) {
            toast("This Android settings screen is unavailable on this device.");
        }
    }

    private AndroidFillingSetupState readSetupState() {
        AutofillManager autofillManager = getSystemService(AutofillManager.class);
        boolean autofillSelected = autofillManager != null && autofillManager.hasEnabledAutofillServices();

        boolean accessibilityEnabled = false;
        AccessibilityManager accessibilityManager = getSystemService(AccessibilityManager.class);
        if (accessibilityManager != null) {
            for (AccessibilityServiceInfo service : accessibilityManager.getEnabledAccessibilityServiceList(
                    AccessibilityServiceInfo.FEEDBACK_ALL_MASK
            )) {
                if (service.getResolveInfo() != null
                        && service.getResolveInfo().serviceInfo != null
                        && getPackageName().equals(service.getResolveInfo().serviceInfo.packageName)
                        && KeePassGOAccessibilityService.class.getName().equals(
                        service.getResolveInfo().serviceInfo.name
                )) {
                    accessibilityEnabled = true;
                    break;
                }
            }
        }

        boolean keyboardEnabled = false;
        boolean keyboardActive = false;
        InputMethodManager inputManager = getSystemService(InputMethodManager.class);
        if (inputManager != null) {
            for (InputMethodInfo inputMethod : inputManager.getEnabledInputMethodList()) {
                if (isFillKeyboard(inputMethod)) {
                    keyboardEnabled = true;
                    break;
                }
            }
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
                keyboardActive = isFillKeyboard(inputManager.getCurrentInputMethodInfo());
            } else {
                String current = Settings.Secure.getString(
                        getContentResolver(),
                        Settings.Secure.DEFAULT_INPUT_METHOD
                );
                keyboardActive = current != null
                        && current.startsWith(getPackageName() + "/")
                        && current.endsWith(KeePassGOKeyboardService.class.getSimpleName());
            }
        }
        return new AndroidFillingSetupState(
                autofillSelected,
                accessibilityEnabled,
                keyboardEnabled,
                keyboardActive
        );
    }

    private boolean isFillKeyboard(InputMethodInfo inputMethod) {
        return inputMethod != null
                && getPackageName().equals(inputMethod.getPackageName())
                && KeePassGOKeyboardService.class.getName().equals(inputMethod.getServiceName());
    }

    private TextView text(String value, float size) {
        TextView view = new TextView(this);
        view.setText(value);
        view.setTextSize(TypedValue.COMPLEX_UNIT_SP, size);
        return view;
    }

    private LinearLayout.LayoutParams topMargin(int margin) {
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
        );
        params.topMargin = dp(margin);
        return params;
    }

    private void toast(String message) {
        Toast.makeText(this, message, Toast.LENGTH_LONG).show();
    }

    private int dp(int value) {
        return Math.round(value * getResources().getDisplayMetrics().density);
    }
}
