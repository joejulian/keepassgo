package org.julianfamily.keepassgo;

import android.app.ActionBar;
import android.app.Activity;
import android.content.Intent;
import android.os.Bundle;
import android.provider.Settings;
import android.util.TypedValue;
import android.view.Gravity;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.TextView;
import android.view.inputmethod.InputMethodManager;

public final class KeePassGOKeyboardSettingsActivity extends Activity {
    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);

        ActionBar actionBar = getActionBar();
        if (actionBar != null) {
            actionBar.setTitle("KeePassGO Fill Keyboard");
        }

        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setGravity(Gravity.START);
        int padding = dp(20);
        root.setPadding(padding, padding, padding, padding);

        TextView title = new TextView(this);
        title.setText("Opt-in keyboard fallback");
        title.setTextSize(TypedValue.COMPLEX_UNIT_SP, 22);
        root.addView(title);

        TextView explanation = new TextView(this);
        explanation.setText(
                "Use this only when an app exposes neither Android autofill nor KeePassGO's selected-text actions. "
                        + "The Fill Keyboard is not a general typing keyboard: choose a KeePassGO credential, tap Username or Password, then switch back to your normal keyboard.\n\n"
                        + "Android warns whenever you enable a third-party keyboard because input methods are trusted system components. "
                        + "KeePassGO never reads surrounding text, records keystrokes, uses the clipboard, or displays a password."
        );
        explanation.setTextSize(TypedValue.COMPLEX_UNIT_SP, 16);
        LinearLayout.LayoutParams explanationParams = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
        );
        explanationParams.topMargin = dp(12);
        root.addView(explanation, explanationParams);

        Button enableButton = new Button(this);
        enableButton.setText("Open Android keyboard settings");
        enableButton.setOnClickListener(view -> startActivity(new Intent(Settings.ACTION_INPUT_METHOD_SETTINGS)));
        LinearLayout.LayoutParams buttonParams = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
        );
        buttonParams.topMargin = dp(20);
        root.addView(enableButton, buttonParams);

        Button chooseButton = new Button(this);
        chooseButton.setText("Choose active keyboard");
        chooseButton.setOnClickListener(view -> {
            InputMethodManager manager = getSystemService(InputMethodManager.class);
            if (manager != null) {
                manager.showInputMethodPicker();
            }
        });
        LinearLayout.LayoutParams chooseParams = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
        );
        chooseParams.topMargin = dp(8);
        root.addView(chooseButton, chooseParams);

        Button closeButton = new Button(this);
        closeButton.setText("Done");
        closeButton.setOnClickListener(view -> finish());
        LinearLayout.LayoutParams closeParams = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
        );
        closeParams.topMargin = dp(8);
        root.addView(closeButton, closeParams);

        setContentView(root);
    }

    private int dp(int value) {
        return Math.round(value * getResources().getDisplayMetrics().density);
    }
}
